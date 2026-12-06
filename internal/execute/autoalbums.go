package execute

import (
	"context"
	"errors"
	"fmt"

	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

// AutoAlbumTitles sono gli album riempiti dall'app mobile Flickr che
// flickr-sync svuota (decisione utente 2026-12-06). Elenco fisso: NON segue
// FLICKRSYNC_AUTO_ALBUMS (quello decide solo cosa non si copia sulla foto
// tenuta) e non comprende mai "Cestino flickr-sync".
var AutoAlbumTitles = []string{"Auto caricamento", "Auto Upload"}

// autoAlbumsCaseID: CaseID delle azioni di svuotamento (non e' un caso).
const autoAlbumsCaseID = "auto-albums"

// AutoAlbumRemoval e' una foto da togliere da un album automatico.
type AutoAlbumRemoval struct {
	PhotoID string
	Album   flickr.Album
}

// AutoAlbumsResult: rimozioni trovate (o tentate), foto rimaste oltre il
// limite e azione registrata (ID vuoto se nessuna).
type AutoAlbumsResult struct {
	Removals  []AutoAlbumRemoval
	Remaining int
	Action    store.Action
}

// EmptyAutoAlbums toglie dagli album AutoAlbumTitles le foto che contengono.
// La foto non cambia (privacy, statistiche e altri album restano). limit > 0:
// al massimo limit rimozioni, le altre al prossimo giro. confirm=false: solo
// elenco, nessuna scrittura. confirm=true: UNA azione (Kind auto-albums,
// passi remove_from_album) annullabile con undo; si ferma al primo errore
// (stato "partial", il resto al prossimo giro). Quando l'album si svuota
// Flickr lo cancella: l'undo delle foto di un album cancellato fallisce.
func (e *Executor) EmptyAutoAlbums(ctx context.Context, confirm bool, limit int) (AutoAlbumsResult, error) {
	var res AutoAlbumsResult
	seen := map[string]bool{}
	for _, title := range AutoAlbumTitles {
		ids, err := e.F.AlbumIDsByTitle(ctx, title)
		if err != nil {
			return res, fmt.Errorf("album %q: %w", title, err)
		}
		for _, albumID := range ids {
			if seen[albumID] {
				continue
			}
			seen[albumID] = true
			photos, err := e.F.AlbumPhotoIDs(ctx, albumID)
			if err != nil {
				return res, fmt.Errorf("foto dell'album %q (%s): %w", title, albumID, err)
			}
			for _, p := range photos {
				if limit > 0 && len(res.Removals) >= limit {
					res.Remaining++
					continue
				}
				res.Removals = append(res.Removals, AutoAlbumRemoval{PhotoID: p, Album: flickr.Album{ID: albumID, Title: title}})
			}
		}
	}
	if !confirm || len(res.Removals) == 0 {
		return res, nil
	}

	id, err := e.S.NextActionID()
	if err != nil {
		return res, err
	}
	r := &run{e: e, ctx: ctx, a: store.Action{ID: id, CaseID: autoAlbumsCaseID, Kind: store.KindAutoAlbums,
		Status: "running", At: e.Now()}}
	for _, x := range res.Removals {
		x := x
		err = r.step("remove_from_album", x.PhotoID, albumVal{AlbumID: x.Album.ID, Title: x.Album.Title}, nil,
			func() error { return e.F.RemoveFromAlbum(ctx, x.Album.ID, x.PhotoID) })
		if err != nil {
			break
		}
	}
	if !r.appended {
		return res, err
	}
	r.a.Status = "done"
	if err != nil {
		r.a.Status = "partial"
	}
	if aerr := e.S.AppendAction(r.a); aerr != nil {
		err = errors.Join(err, fmt.Errorf("log azioni: %w", aerr))
	}
	res.Action = r.a
	if e.R != nil {
		e.R.Done(r.a, store.CaseRec{ID: autoAlbumsCaseID, Base: autoAlbumsCaseID})
	}
	return res, err
}
