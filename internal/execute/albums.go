package execute

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

// removalsIn: gli album non automatici di trashed in cui la foto che resta
// e' presente (member). Sono gli unici da cui trashed si puo' togliere.
func removalsIn(trashed flickr.Snapshot, member map[string]bool, isAuto func(string) bool) []flickr.Album {
	isAuto = autoOrTrash(isAuto)
	var out []flickr.Album
	for _, a := range trashed.Albums {
		if member[a.ID] && !isAuto(a.Title) {
			out = append(out, a)
		}
	}
	return out
}

// albumRemovals applica la regola di removalsIn con kept letto da Flickr.
func albumRemovals(trashed, kept flickr.Snapshot, isAuto func(string) bool) []flickr.Album {
	member := map[string]bool{}
	for _, a := range kept.Albums {
		member[a.ID] = true
	}
	return removalsIn(trashed, member, isAuto)
}

// caseOf: il caso id (found=false se assente: CaseRec minimo).
func (e *Executor) caseOf(id string) (store.CaseRec, bool, error) {
	cs, err := e.S.Cases()
	if err != nil {
		return store.CaseRec{}, false, err
	}
	for _, c := range cs {
		if c.ID == id {
			return c, true, nil
		}
	}
	return store.CaseRec{ID: id, Base: id}, false, nil
}

// keptPhoto: la foto che la decisione tiene su Flickr ("" se la decisione
// non cestina nulla a favore di un'altra foto).
func keptPhoto(d decide.Decision) string {
	switch d.Kind {
	case decide.KeepCopyTrashOriginal:
		if len(d.Keep) == 1 {
			return d.Keep[0]
		}
	case decide.ReplaceOriginalTrashCopy:
		return d.ReplaceTarget
	}
	return ""
}

// CleanupRemoval e' una foto cestinata da togliere da un album.
type CleanupRemoval struct {
	ActionID, CaseID string // azione che l'ha cestinata e suo caso
	PhotoID, KeptID  string // foto cestinata, foto che resta
	Album            flickr.Album
}

// CleanupResult: rimozioni trovate (o eseguite) e azioni registrate.
type CleanupResult struct {
	Removals  []CleanupRemoval
	TrashAdds []CleanupRemoval // foto cestinate da mettere nell'album cestino
	Actions   []store.Action
}

func isNotFound(err error) bool {
	var ae *flickr.APIError
	return errors.As(err, &ae) && ae.Code == flickrPhotoNotFound
}

// AlbumsCleanup recupera le azioni eseguite prima di remove_from_album: per
// ogni azione "done" (non purge, non albums-cleanup) del log, ogni foto
// cestinata (passi trash Done) viene tolta dagli album non automatici in cui
// e' presente la foto che il caso tiene (Decision.Keep / ReplaceTarget),
// letti ora da Flickr; ogni foto ancora nel cestino entra anche nell'album
// "Cestino flickr-sync" (passo add_to_trash_album). confirm=false: solo elenco, nessuna scrittura.
// confirm=true: le rimozioni di ogni caso sono UNA nuova azione (Kind
// albums-cleanup, passi remove_from_album) annullabile con undo; il caso resta
// "done" con lo stesso ActionID. Si ferma al primo errore.
func (e *Executor) AlbumsCleanup(ctx context.Context, confirm bool) (CleanupResult, error) {
	var res CleanupResult
	acts, err := e.S.Actions()
	if err != nil {
		return res, err
	}
	cs, err := e.S.Cases()
	if err != nil {
		return res, err
	}
	cases := map[string]store.CaseRec{}
	for _, c := range cs {
		cases[c.ID] = c
	}

	type item struct {
		actionID, photoID string
	}
	byCase := map[string][]item{}
	var order []string
	for _, a := range acts {
		if a.Status != "done" || a.CaseID == purgeCaseID || a.Kind == store.KindAlbumsCleanup {
			continue
		}
		for _, st := range a.Steps {
			if st.Op != "trash" || !st.Done {
				continue
			}
			if _, ok := byCase[a.CaseID]; !ok {
				order = append(order, a.CaseID)
			}
			byCase[a.CaseID] = append(byCase[a.CaseID], item{a.ID, st.PhotoID})
		}
	}
	sort.Strings(order)

	for _, caseID := range order {
		c, ok := cases[caseID]
		if !ok {
			continue
		}
		// foto che resta: serve solo per le rimozioni dagli album; il
		// cestino si riempie comunque
		var kept *flickr.Snapshot
		if keptID := keptPhoto(c.Decision); keptID != "" {
			k, err := e.F.Snapshot(ctx, keptID)
			switch {
			case isNotFound(err):
			case err != nil:
				return res, fmt.Errorf("caso %s: lettura %s: %w", caseID, keptID, err)
			case !isTrashed(k): // se ora e' nel cestino non si toglie nulla
				kept = &k
			}
		}
		var found, adds []CleanupRemoval
		seen := map[string]bool{}
		snaps := map[string]flickr.Snapshot{}
		for _, it := range byCase[caseID] {
			if (kept != nil && it.photoID == kept.ID) || seen[it.photoID] {
				continue
			}
			seen[it.photoID] = true
			s, err := e.F.Snapshot(ctx, it.photoID)
			if isNotFound(err) {
				continue // gia' cancellata
			}
			if err != nil {
				return res, fmt.Errorf("caso %s: lettura %s: %w", caseID, it.photoID, err)
			}
			snaps[s.ID] = s
			if kept != nil {
				for _, al := range albumRemovals(s, *kept, e.F.IsAutoAlbum) {
					found = append(found, CleanupRemoval{ActionID: it.actionID, CaseID: caseID,
						PhotoID: s.ID, KeptID: kept.ID, Album: al})
				}
			}
			if isTrashed(s) && !inTrashAlbum(s, e.S.TrashAlbum()) {
				r := CleanupRemoval{ActionID: it.actionID, CaseID: caseID, PhotoID: s.ID,
					Album: flickr.Album{Title: flickr.TrashAlbumTitle}}
				if kept != nil {
					r.KeptID = kept.ID
				}
				adds = append(adds, r)
			}
		}
		res.Removals = append(res.Removals, found...)
		res.TrashAdds = append(res.TrashAdds, adds...)
		if !confirm || len(found)+len(adds) == 0 {
			continue
		}
		a, err := e.recordCleanup(ctx, c, found, adds, snaps)
		if a.ID != "" {
			res.Actions = append(res.Actions, a)
		}
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

// recordCleanup esegue le rimozioni di un caso come una nuova azione.
func (e *Executor) recordCleanup(ctx context.Context, c store.CaseRec, rs, adds []CleanupRemoval, snaps map[string]flickr.Snapshot) (store.Action, error) {
	id, err := e.S.NextActionID()
	if err != nil {
		return store.Action{}, err
	}
	r := &run{e: e, ctx: ctx, a: store.Action{ID: id, CaseID: c.ID, Kind: store.KindAlbumsCleanup,
		Status: "running", At: e.Now()}}
	for _, x := range rs {
		x := x
		err = r.step("remove_from_album", x.PhotoID, albumVal{AlbumID: x.Album.ID, Title: x.Album.Title}, nil,
			func() error { return e.F.RemoveFromAlbum(ctx, x.Album.ID, x.PhotoID) })
		if err != nil {
			break
		}
	}
	for _, x := range adds {
		if err != nil {
			break
		}
		err = r.toTrashAlbum(snaps[x.PhotoID])
	}
	if !r.appended {
		return store.Action{}, err
	}
	r.a.Status = "done"
	if err != nil {
		r.a.Status = "partial"
	}
	if aerr := e.S.AppendAction(r.a); aerr != nil {
		err = errors.Join(err, fmt.Errorf("log azioni: %w", aerr))
	}
	if e.R != nil {
		e.R.Done(r.a, c)
	}
	return r.a, err
}
