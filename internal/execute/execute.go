// Package execute applica su Flickr le decisioni di decide: ri-decide con dati
// vivi, registra ogni passo nel log azioni prima e dopo (per l'undo), fa il
// backup dell'originale prima di ogni replace e non cancella mai nulla
// (il cestino e' privacy + tag; la cancellazione e' solo Purge manuale).
// Il lock dello store lo tiene il CLI per tutto il comando.
package execute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

// Flickr e' il sottoinsieme del client usato dall'esecutore.
type Flickr interface {
	Snapshot(ctx context.Context, id string) (flickr.Snapshot, error)
	DownloadOriginal(ctx context.Context, s flickr.Snapshot) ([]byte, error)
	CheckPerms(ctx context.Context) (string, error)
	Replace(ctx context.Context, id string, jpeg []byte) error
	SetPerms(ctx context.Context, id string, p flickr.Privacy, permComment, permAddMeta int) error
	FindByBase(ctx context.Context, base string, taken time.Time) ([]flickr.Photo, map[int][]flickr.Photo, error)
	SetMeta(ctx context.Context, id, title, desc string) error
	AddTags(ctx context.Context, id string, raw []string) error
	RemoveTag(ctx context.Context, tagID string) error
	SetDates(ctx context.Context, id string, taken time.Time, granularity string) error
	SetGeo(ctx context.Context, id string, g flickr.Geo) error
	RemoveGeo(ctx context.Context, id string) error
	AddPerson(ctx context.Context, id, nsid string) error
	RemovePerson(ctx context.Context, id, nsid string) error
	IsAutoAlbum(title string) bool
	AddToAlbum(ctx context.Context, albumID, photoID string) error
	RemoveFromAlbum(ctx context.Context, albumID, photoID string) error
	FindAlbumByTitle(ctx context.Context, title string) (string, error)
	AlbumIDsByTitle(ctx context.Context, title string) ([]string, error)
	AlbumPhotoIDs(ctx context.Context, albumID string) ([]string, error)
	AlbumExists(ctx context.Context, id string) (bool, error)
	CreateAlbum(ctx context.Context, title, primaryID string) (string, error)
	Delete(ctx context.Context, id string) error
}

var _ Flickr = (*flickr.Client)(nil)

// albumVal e' il valore Before/After del passo add_to_album.
type albumVal struct {
	AlbumID string `json:"album_id"`
	Title   string `json:"title"`
}

// Reporter riceve le azioni concluse (done, partial, undone, undo_partial).
type Reporter interface {
	Done(a store.Action, c store.CaseRec)
}

type Executor struct {
	F   Flickr
	S   *store.Store
	R   Reporter
	Now func() time.Time

	trashAlbum string // id dell'album cestino verificato in questo processo
}

// ErrNeedsDecision: i dati vivi non permettono di procedere senza l'utente;
// il caso e' stato messo in "ask".
var ErrNeedsDecision = errors.New("serve una decisione")

const (
	ReasonChanged = "decisione cambiata con dati aggiornati"
	errNoDelete   = "serve token con permesso delete: rilanciare authorize con perms=delete"
	trashPrefix   = "flickrsync:trash="
	purgeCaseID   = "purge"
)

// Valori salvati in Step.Before/After.
type metaVal struct{ Title, Description string }

type datesVal struct {
	Taken       time.Time
	Granularity string
}

type replaceBefore struct {
	Backup, Meta string // path assoluti in BackupDir
	Taken        time.Time
	Granularity  string
	Geo          *flickr.Geo
}

type replaceAfter struct{ Source string }

// permsVal e' il Before di set_perms e trash: privacy e permessi di
// commento/metadati della foto (-1 = sconosciuti: log scritti prima che
// venissero salvati, o risposta Flickr senza "permissions").
type permsVal struct {
	flickr.Privacy
	PermComment, PermAddMeta int
}

func permsOf(s flickr.Snapshot) permsVal {
	return permsVal{s.Privacy, s.PermComment, s.PermAddMeta}
}

func decodePerms(raw json.RawMessage) (permsVal, error) {
	v := permsVal{PermComment: -1, PermAddMeta: -1}
	err := json.Unmarshal(raw, &v)
	return v, err
}

// askErr interrompe l'esecuzione mettendo il caso in "ask".
type askErr struct{ reason string }

func (e *askErr) Error() string { return ErrNeedsDecision.Error() + ": " + e.reason }
func (e *askErr) Unwrap() error { return ErrNeedsDecision }

// run e' lo stato di un'esecuzione.
type run struct {
	e        *Executor
	ctx      context.Context
	a        store.Action
	appended bool
	snaps    map[string]flickr.Snapshot
	fresh    *decide.Case // dati vivi su cui si e' deciso (diventa c.Live)
	force    bool         // decisione esplicita dell'utente (ExecuteDecision)
}

// Execute esegue la decisione di c dopo averla ri-verificata con Snapshot
// freschi di tutte le foto di live (live puo' essere vecchio).
func (e *Executor) Execute(ctx context.Context, c store.CaseRec, live decide.Case) (store.Action, error) {
	if !executable(c.Decision.Kind) {
		return store.Action{}, fmt.Errorf("caso %s: decisione non eseguibile (kind %d)", c.ID, c.Decision.Kind)
	}
	fresh, snaps, err := e.refresh(ctx, c.Base, live)
	if err != nil {
		return store.Action{}, fmt.Errorf("caso %s: rilettura foto: %w", c.ID, err)
	}
	d := decide.Decide(fresh)
	if !sameDecision(d, c.Decision) {
		d.Reason = ReasonChanged
		c.Decision = d
		c.Live = &fresh
		return store.Action{}, e.putCase(c, "ask", &askErr{ReasonChanged})
	}
	return e.apply(ctx, c, fresh, snaps, d, false)
}

// ExecuteDecision esegue una decisione presa esplicitamente dall'utente
// (comando decide). Rilegge le foto ma, a differenza di Execute, non
// confronta d con la tabella e non si ferma se una foto da cestinare ha
// statistiche (il cestino e' reversibile e Purge non cancella mai foto con
// statistiche). Restano: mai allargare la visibilita' di una foto con tag
// guard, backup prima di ogni replace, ogni passo nel log azioni.
func (e *Executor) ExecuteDecision(ctx context.Context, c store.CaseRec, live decide.Case, d decide.Decision) (store.Action, error) {
	if !executable(d.Kind) {
		return store.Action{}, fmt.Errorf("caso %s: decisione non eseguibile (kind %d)", c.ID, d.Kind)
	}
	fresh, snaps, err := e.refresh(ctx, c.Base, live)
	if err != nil {
		return store.Action{}, fmt.Errorf("caso %s: rilettura foto: %w", c.ID, err)
	}
	ids := append(append([]string{d.ReplaceTarget, d.CopyMetaFrom}, d.Keep...), d.Trash...)
	for _, id := range ids {
		if _, ok := snaps[id]; id != "" && !ok {
			return store.Action{}, fmt.Errorf("caso %s: la foto %s della decisione non fa parte del caso", c.ID, id)
		}
	}
	c.Decision = d
	return e.apply(ctx, c, fresh, snaps, d, true)
}

func executable(k decide.Kind) bool {
	switch k {
	case decide.ReplaceOriginal, decide.KeepCopyTrashOriginal, decide.ReplaceOriginalTrashCopy:
		return true
	}
	return false
}

// apply esegue d (gia' verificata) e registra l'esito.
func (e *Executor) apply(ctx context.Context, c store.CaseRec, fresh decide.Case, snaps map[string]flickr.Snapshot, d decide.Decision, force bool) (store.Action, error) {
	id, err := e.S.NextActionID()
	if err != nil {
		return store.Action{}, err
	}
	r := &run{e: e, ctx: ctx, snaps: snaps, force: force, fresh: &fresh,
		a: store.Action{ID: id, CaseID: c.ID, Status: "running", At: e.Now()}}

	switch d.Kind {
	case decide.KeepCopyTrashOriginal:
		err = r.keepCopy(c.Base, d)
	case decide.ReplaceOriginal:
		err = r.replace(d.ReplaceTarget, fresh.Event.File.Path)
	case decide.ReplaceOriginalTrashCopy:
		err = r.replaceTrashCopy(c.Base, fresh, d)
	}
	return r.finish(c, err)
}

// ManualDecision traduce la scelta dell'utente su un caso (keep-copy |
// replace-original) in una Decision, sui dati live (foto cestinate escluse).
// keep-copy: tiene la copia ~N piu' alta su Flickr, cestina originale e copie
// inferiori. replace-original: sostituisce il file dell'originale col file
// locale del caso e cestina tutte le copie su Flickr (se ce ne sono).
// Titoli ambigui (2+ foto con lo stesso titolo) sono rifiutati.
func ManualDecision(live decide.Case, choice string) (decide.Decision, error) {
	row := decide.Decide(live).Row
	var origs []flickr.Snapshot
	for _, s := range live.Originals {
		if !isTrashed(s) {
			origs = append(origs, s)
		}
	}
	copies := map[int]flickr.Snapshot{}
	var nums []int
	for n, ss := range live.Copies {
		var keep []flickr.Snapshot
		for _, s := range ss {
			if !isTrashed(s) {
				keep = append(keep, s)
			}
		}
		switch len(keep) {
		case 0:
			continue
		case 1:
		default:
			return decide.Decision{}, fmt.Errorf("titolo ambiguo: %d foto con titolo ~%d, risolvere a mano su Flickr", len(keep), n)
		}
		copies[n] = keep[0]
		nums = append(nums, n)
	}
	sort.Ints(nums)
	var copyIDs []string // dalla piu' alta
	for i := len(nums) - 1; i >= 0; i-- {
		copyIDs = append(copyIDs, copies[nums[i]].ID)
	}
	copyLabel := ""
	if len(nums) > 0 {
		copyLabel = fmt.Sprintf("~%d", nums[len(nums)-1])
	}
	if o, cp, ok := decide.SplitDup(live); ok {
		// stesso titolo risolto via md5: la foto uguale al file locale e' la copia
		origs, copyIDs, copyLabel = []flickr.Snapshot{o}, []string{cp.ID}, "con lo stesso titolo "+cp.ID
	}
	switch len(origs) {
	case 0:
		return decide.Decision{}, errors.New("nessun originale su Flickr: niente da decidere")
	case 1:
	default:
		return decide.Decision{}, fmt.Errorf("titolo ambiguo: %d originali con lo stesso titolo, risolvere a mano su Flickr", len(origs))
	}
	orig := origs[0]

	switch choice {
	case "keep-copy":
		if len(copyIDs) == 0 {
			return decide.Decision{}, errors.New("nessuna copia su Flickr da tenere")
		}
		return decide.Decision{Kind: decide.KeepCopyTrashOriginal, Row: row,
			Reason: "decisione manuale: si tiene la copia " + copyLabel,
			Keep:   copyIDs[:1], Trash: append([]string{orig.ID}, copyIDs[1:]...), CopyMetaFrom: orig.ID}, nil
	case "replace-original":
		if live.Event.File.Path == "" {
			return decide.Decision{}, errors.New("caso senza file locale")
		}
		if len(copyIDs) == 0 {
			return decide.Decision{Kind: decide.ReplaceOriginal, Row: row, ReplaceTarget: orig.ID,
				Reason: "decisione manuale: sostituzione del file dell'originale"}, nil
		}
		return decide.Decision{Kind: decide.ReplaceOriginalTrashCopy, Row: row, ReplaceTarget: orig.ID,
			Reason: "decisione manuale: sostituzione del file dell'originale, copie nel cestino",
			Keep:   []string{orig.ID}, Trash: copyIDs}, nil
	}
	return decide.Decision{}, fmt.Errorf("scelta %q sconosciuta (keep-copy|replace-original|skip)", choice)
}

// isTrashed: tag cestino aggiunto dal proprietario (come decide).
func isTrashed(s flickr.Snapshot) bool {
	for _, t := range s.Tags {
		if strings.HasPrefix(strings.ToLower(t.Raw), trashPrefix) && t.Author != "" && t.Author == s.Owner {
			return true
		}
	}
	return false
}

func (r *run) finish(c store.CaseRec, err error) (store.Action, error) {
	e := r.e
	var ask *askErr
	caseStatus := "done"
	switch {
	case errors.As(err, &ask):
		caseStatus = "ask"
		c.Decision.Reason = ask.reason
		if r.appended {
			c.Decision.Reason += fmt.Sprintf(" — azione %s interrotta a metà: annullarla con `flickr-sync undo %s`, poi `flickr-sync retry %s`",
				r.a.ID, r.a.ID, c.ID)
		}
	case err != nil:
		caseStatus = "partial"
	}
	if r.fresh != nil {
		c.Live = r.fresh
	}
	if !r.appended {
		// nessuna scrittura tentata
		if ask != nil {
			return store.Action{}, e.putCase(c, caseStatus, err)
		}
		return store.Action{}, err // caso invariato
	}
	r.a.Status = "done"
	if err != nil {
		r.a.Status = "partial"
	}
	if aerr := e.S.AppendAction(r.a); aerr != nil {
		err = errors.Join(err, fmt.Errorf("log azioni: %w", aerr))
	}
	c.ActionID = r.a.ID
	err = e.putCase(c, caseStatus, err)
	if e.R != nil {
		e.R.Done(r.a, c)
	}
	return r.a, err
}

func (e *Executor) putCase(c store.CaseRec, status string, err error) error {
	c.Status, c.Updated = status, e.Now()
	if perr := e.S.PutCase(c); perr != nil {
		return errors.Join(err, fmt.Errorf("salvataggio caso: %w", perr))
	}
	return err
}

// step registra il passo (Done=false), lo esegue, poi lo segna Done.
func (r *run) step(op, photoID string, before, after any, fn func() error) error {
	b, err := json.Marshal(before)
	if err != nil {
		return err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	r.a.Steps = append(r.a.Steps, store.Step{Op: op, PhotoID: photoID, Before: b, After: a})
	if err := r.e.S.AppendAction(r.a); err != nil {
		r.a.Steps = r.a.Steps[:len(r.a.Steps)-1]
		return fmt.Errorf("log azioni prima di %s: %w", op, err)
	}
	r.appended = true
	if err := fn(); err != nil {
		return fmt.Errorf("%s su %s: %w", op, photoID, err)
	}
	r.a.Steps[len(r.a.Steps)-1].Done = true
	if err := r.e.S.AppendAction(r.a); err != nil {
		return fmt.Errorf("log azioni dopo %s (passo eseguito su Flickr): %w", op, err)
	}
	return nil
}

// refresh rilegge tutte le foto del caso: rifa' la ricerca per base (foto
// caricate dopo lo scan entrano nel caso) e prende uno Snapshot fresco di
// ognuna.
func (e *Executor) refresh(ctx context.Context, caseBase string, live decide.Case) (decide.Case, map[string]flickr.Snapshot, error) {
	live, err := e.mergeSearch(ctx, caseBase, live)
	if err != nil {
		return live, nil, err
	}
	snaps := map[string]flickr.Snapshot{}
	get := func(old flickr.Snapshot) (flickr.Snapshot, error) {
		s, err := e.F.Snapshot(ctx, old.ID)
		if err != nil {
			return s, err
		}
		snaps[s.ID] = s
		return s, nil
	}
	out := live
	out.Now = e.Now()
	out.Originals = nil
	for _, o := range live.Originals {
		s, err := get(o)
		if err != nil {
			return out, nil, err
		}
		out.Originals = append(out.Originals, s)
	}
	out.Copies = map[int][]flickr.Snapshot{}
	for n, ss := range live.Copies {
		for _, o := range ss {
			s, err := get(o)
			if err != nil {
				return out, nil, err
			}
			out.Copies[n] = append(out.Copies[n], s)
		}
	}
	return out, snaps, nil
}

// mergeSearch aggiunge a live le foto trovate da FindByBase che non ne fanno
// ancora parte (solo l'id: lo Snapshot lo prende refresh).
func (e *Executor) mergeSearch(ctx context.Context, caseBase string, live decide.Case) (decide.Case, error) {
	if caseBase == "" {
		caseBase = live.Event.File.Name.Base
	}
	if caseBase == "" {
		return live, nil
	}
	origs, copies, err := e.F.FindByBase(ctx, caseBase, live.Event.File.Name.Taken)
	if err != nil {
		return live, fmt.Errorf("ricerca su Flickr: %w", err)
	}
	known := map[string]bool{}
	for _, s := range live.Originals {
		known[s.ID] = true
	}
	for _, ss := range live.Copies {
		for _, s := range ss {
			known[s.ID] = true
		}
	}
	out := live
	out.Originals = append([]flickr.Snapshot(nil), live.Originals...)
	out.Copies = map[int][]flickr.Snapshot{}
	for n, ss := range live.Copies {
		out.Copies[n] = append([]flickr.Snapshot(nil), ss...)
	}
	for _, p := range origs {
		if !known[p.ID] {
			known[p.ID] = true
			out.Originals = append(out.Originals, flickr.Snapshot{ID: p.ID, Title: p.Title})
		}
	}
	nums := make([]int, 0, len(copies))
	for n := range copies {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	for _, n := range nums {
		for _, p := range copies[n] {
			if !known[p.ID] {
				known[p.ID] = true
				out.Copies[n] = append(out.Copies[n], flickr.Snapshot{ID: p.ID, Title: p.Title})
			}
		}
	}
	return out, nil
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

func sameDecision(a, b decide.Decision) bool {
	return a.Kind == b.Kind && a.ReplaceTarget == b.ReplaceTarget && a.CopyMetaFrom == b.CopyMetaFrom &&
		sameSet(a.Keep, b.Keep) && sameSet(a.Trash, b.Trash)
}

func hasGuardTag(s flickr.Snapshot) bool {
	for _, t := range s.Tags {
		if strings.HasPrefix(strings.ToLower(t.Raw), "guard:") {
			return true
		}
	}
	return false
}

func isHidden(s flickr.Snapshot) bool {
	for _, t := range s.Tags {
		if strings.EqualFold(t.Raw, "guard:hidden") || strings.EqualFold(t.Raw, "guard:review") {
			return true
		}
	}
	return false
}

// widens: p rende visibile la foto a qualcuno che con cur non la vede.
func widens(p, cur flickr.Privacy) bool {
	return (p.Public && !cur.Public) || (p.Friend && !cur.Friend) || (p.Family && !cur.Family)
}

func excludedTag(raw string) bool {
	l := strings.ToLower(raw)
	return strings.HasPrefix(l, "flickrsync:") || strings.HasPrefix(l, "guard:")
}

func geoEq(a, b *flickr.Geo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// keepCopy: metadati dall'originale alla copia (privacy per ultima), poi cestino.
func (r *run) keepCopy(caseBase string, d decide.Decision) error {
	if len(d.Keep) != 1 {
		return &askErr{"decisione senza un'unica copia da tenere"}
	}
	orig, ok1 := r.snaps[d.CopyMetaFrom]
	cp, ok2 := r.snaps[d.Keep[0]]
	if !ok1 || !ok2 {
		return &askErr{"foto della decisione non trovate nei dati aggiornati"}
	}
	if cp.Privacy != orig.Privacy && isHidden(cp) && widens(orig.Privacy, cp.Privacy) {
		return &askErr{"copia nascosta da flickr-guard: non la si rende piu' visibile"}
	}
	ctx, F := r.ctx, r.e.F

	title, desc := cp.Title, cp.Description
	if orig.Title != "" && orig.Title != caseBase {
		title = orig.Title
	}
	if orig.Description != "" {
		desc = orig.Description
	}
	if title != cp.Title || desc != cp.Description {
		if err := r.step("set_meta", cp.ID, metaVal{cp.Title, cp.Description}, metaVal{title, desc},
			func() error { return F.SetMeta(ctx, cp.ID, title, desc) }); err != nil {
			return err
		}
	}

	present := map[string]bool{}
	for _, t := range cp.Tags {
		present[strings.ToLower(t.Raw)] = true
	}
	var missing []string
	for _, t := range orig.Tags {
		l := strings.ToLower(t.Raw)
		if t.Raw == "" || excludedTag(t.Raw) || present[l] {
			continue
		}
		present[l] = true
		missing = append(missing, t.Raw)
	}
	if len(missing) > 0 {
		if err := r.step("add_tags", cp.ID, []string{}, missing,
			func() error { return F.AddTags(ctx, cp.ID, missing) }); err != nil {
			return err
		}
	}

	if orig.Geo != nil && !geoEq(orig.Geo, cp.Geo) {
		g := *orig.Geo
		if err := r.step("set_geo", cp.ID, cp.Geo, orig.Geo,
			func() error { return F.SetGeo(ctx, cp.ID, g) }); err != nil {
			return err
		}
	}

	onCopy := map[string]bool{}
	for _, p := range cp.People {
		onCopy[p] = true
	}
	for _, p := range orig.People {
		if onCopy[p] {
			continue
		}
		p := p
		if err := r.step("add_person", cp.ID, nil, p,
			func() error { return F.AddPerson(ctx, cp.ID, p) }); err != nil {
			return err
		}
	}

	// Album non automatici dell'originale e delle copie inferiori da cestinare
	// (decisione utente 2026-10-29): quelli automatici li riempie gia' l'app.
	member, err := r.copyAlbums(cp, d.Trash)
	if err != nil {
		return err
	}

	if cp.Privacy != orig.Privacy {
		if err := r.step("set_perms", cp.ID, permsOf(cp), orig.Privacy,
			func() error { return F.SetPerms(ctx, cp.ID, orig.Privacy, cp.PermComment, cp.PermAddMeta) }); err != nil {
			return err
		}
	}

	return r.leaveAndTrash(d.Trash, member)
}

// leaveAndTrash: per ogni foto da cestinare, prima la toglie dagli album non
// automatici in cui la foto che resta e' ora presente (member), poi la
// cestina (decisione utente 2026-10-29: nell'album resta una sola foto).
func (r *run) leaveAndTrash(ids []string, member map[string]bool) error {
	for _, id := range ids {
		if err := r.leaveAlbums(id, member); err != nil {
			return err
		}
		if err := r.trash(id); err != nil {
			return err
		}
	}
	return nil
}

// leaveAlbums toglie id dagli album non automatici in cui e' presente anche
// la foto che resta (member). Mai da un album dove la foto che resta non c'e'
// (l'immagine sparirebbe dall'album); gli album automatici non si toccano.
func (r *run) leaveAlbums(id string, member map[string]bool) error {
	ctx, F := r.ctx, r.e.F
	for _, a := range removalsIn(r.snaps[id], member, F.IsAutoAlbum) {
		a := a
		if err := r.step("remove_from_album", id, albumVal{AlbumID: a.ID, Title: a.Title}, nil,
			func() error { return F.RemoveFromAlbum(ctx, a.ID, id) }); err != nil {
			return err
		}
	}
	return nil
}

// copyAlbums aggiunge a keep gli album non automatici delle foto fromIDs
// (quelle da cestinare): gli album non sono statistiche, si copiano sulla
// foto che resta. Snapshot da r.snaps (letti da refresh). Ritorna gli album
// in cui keep e' ora presente (gia' prima o aggiunta qui).
func (r *run) copyAlbums(keep flickr.Snapshot, fromIDs []string) (map[string]bool, error) {
	ctx, F := r.ctx, r.e.F
	skip := autoOrTrash(F.IsAutoAlbum)
	inAlbum := map[string]bool{}
	for _, a := range keep.Albums {
		inAlbum[a.ID] = true
	}
	for _, id := range fromIDs {
		for _, a := range r.snaps[id].Albums {
			if inAlbum[a.ID] || skip(a.Title) {
				continue
			}
			inAlbum[a.ID] = true
			a := a
			if err := r.step("add_to_album", keep.ID, nil, albumVal{AlbumID: a.ID, Title: a.Title},
				func() error { return F.AddToAlbum(ctx, a.ID, keep.ID) }); err != nil {
				return nil, err
			}
		}
	}
	return inAlbum, nil
}

// trash: statistiche rilette subito prima; privata + tag. Se il tag fallisce
// dopo aver cambiato la privacy, si prova a rimetterla com'era.
func (r *run) trash(id string) error {
	ctx, F := r.ctx, r.e.F
	s, err := F.Snapshot(ctx, id)
	if err != nil {
		return fmt.Errorf("rilettura %s prima del cestino: %w", id, err)
	}
	if s.Stats.Any() && !r.force {
		return &askErr{fmt.Sprintf("la foto %s da cestinare ha ora statistiche", id)}
	}
	tag := trashPrefix + r.e.Now().Format("2006-01-02")
	if err := r.step("trash", id, permsOf(s), tag, func() error {
		changed := s.Privacy != (flickr.Privacy{})
		if changed {
			if err := F.SetPerms(ctx, id, flickr.Privacy{}, s.PermComment, s.PermAddMeta); err != nil {
				return err
			}
		}
		if err := F.AddTags(ctx, id, []string{tag}); err != nil {
			if changed {
				if rb := F.SetPerms(ctx, id, s.Privacy, s.PermComment, s.PermAddMeta); rb != nil {
					return fmt.Errorf("%w; ripristino privacy fallito: %v", err, rb)
				}
			}
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	return r.toTrashAlbum(s)
}

func (r *run) replaceTrashCopy(caseBase string, live decide.Case, d decide.Decision) error {
	if len(d.Trash) == 0 {
		return &askErr{"decisione senza copia da cestinare"}
	}
	// Decisione manuale: il file locale del caso (anche una ~N piu' recente
	// di quelle su Flickr) sostituisce l'originale, purche' sia della stessa foto.
	if r.force && live.Event.File.Name.Base != caseBase {
		return &askErr{fmt.Sprintf("il file locale %s non appartiene al caso %s", live.Event.File.Name.Title, caseBase)}
	}
	if top := r.snaps[d.Trash[0]]; !r.force && top.Title != live.Event.File.Name.Title {
		return &askErr{fmt.Sprintf("il file locale %s non corrisponde alla copia su Flickr %q", live.Event.File.Name.Title, top.Title)}
	}
	if err := r.replace(d.ReplaceTarget, live.Event.File.Path); err != nil {
		return err
	}
	keep, err := r.e.F.Snapshot(r.ctx, d.ReplaceTarget)
	if err != nil {
		return fmt.Errorf("rilettura %s prima degli album: %w", d.ReplaceTarget, err)
	}
	member, err := r.copyAlbums(keep, d.Trash)
	if err != nil {
		return err
	}
	return r.leaveAndTrash(d.Trash, member)
}

// replace: backup (file + meta.json) poi Replace col file locale, poi
// ripristino di data di scatto e geo se Flickr li ha cambiati.
func (r *run) replace(target, src string) error {
	ctx, F := r.ctx, r.e.F
	if target == "" || src == "" {
		return &askErr{"replace senza foto o file locale"}
	}
	jpeg, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("lettura file locale: %w", err)
	}
	if len(jpeg) == 0 {
		return fmt.Errorf("file locale %s vuoto: nessun replace", src)
	}
	s, err := F.Snapshot(ctx, target)
	if err != nil {
		return fmt.Errorf("rilettura %s prima del replace: %w", target, err)
	}
	rb, err := r.backup(s)
	if err != nil {
		return fmt.Errorf("backup di %s fallito, nessun replace: %w", target, err)
	}
	if err := r.step("replace", target, rb, replaceAfter{src},
		func() error { return F.Replace(ctx, target, jpeg) }); err != nil {
		return err
	}
	if isMotionPhoto(s) {
		r.a.MotionNote = true
	}
	ns, err := F.Snapshot(ctx, target)
	if err != nil {
		return fmt.Errorf("rilettura %s dopo il replace: %w", target, err)
	}
	return r.restoreDatesGeo(target, s.Taken, s.TakenGranularity, s.Geo, ns)
}

// isMotionPhoto: foto toccata da flickr-motion-scanner (tag del proprietario
// "flickrmp:status=...", o descrizione col testo del motion-scanner, o un
// link "flickrmp" nella descrizione).
func isMotionPhoto(s flickr.Snapshot) bool {
	if len(ownerTagIDs(s, func(raw string) bool {
		return strings.HasPrefix(strings.ToLower(raw), "flickrmp:status=")
	})) > 0 {
		return true
	}
	d := strings.ToLower(s.Description)
	return strings.Contains(d, "this is a motion photo") || strings.Contains(d, "flickrmp")
}

// restoreDatesGeo rimette taken/geo se ns (stato attuale) differisce.
func (r *run) restoreDatesGeo(id string, taken time.Time, gran string, g *flickr.Geo, ns flickr.Snapshot) error {
	ctx, F := r.ctx, r.e.F
	if !taken.IsZero() && (!ns.Taken.Equal(taken) || ns.TakenGranularity != gran) {
		if err := r.step("set_dates", id, datesVal{ns.Taken, ns.TakenGranularity}, datesVal{taken, gran},
			func() error { return F.SetDates(ctx, id, taken, gran) }); err != nil {
			return err
		}
	}
	switch {
	case g == nil && ns.Geo != nil:
		return r.step("remove_geo", id, ns.Geo, nil, func() error { return F.RemoveGeo(ctx, id) })
	case g != nil && !geoEq(g, ns.Geo):
		v := *g
		return r.step("set_geo", id, ns.Geo, g, func() error { return F.SetGeo(ctx, id, v) })
	}
	return nil
}

func (r *run) backup(s flickr.Snapshot) (replaceBefore, error) {
	data, err := r.e.F.DownloadOriginal(r.ctx, s)
	if err != nil {
		return replaceBefore{}, err
	}
	if len(data) == 0 {
		return replaceBefore{}, errors.New("originale vuoto")
	}
	meta, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return replaceBefore{}, err
	}
	dir := r.e.S.BackupDir(r.a.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return replaceBefore{}, err
	}
	rb := replaceBefore{
		Backup: filepath.Join(dir, "original."+formatExt(s.OriginalFormat)),
		Meta:   filepath.Join(dir, "meta.json"),
		Taken:  s.Taken, Granularity: s.TakenGranularity, Geo: s.Geo,
	}
	if err := writeAtomic(rb.Backup, data); err != nil {
		return replaceBefore{}, err
	}
	if err := writeAtomic(rb.Meta, meta); err != nil {
		return replaceBefore{}, err
	}
	return rb, nil
}

func formatExt(f string) string {
	f = strings.ToLower(f)
	if f == "" || len(f) > 5 {
		return "jpg"
	}
	for _, c := range f {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "jpg"
		}
	}
	return f
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ---- Undo ----

// Undo applica in ordine inverso l'inverso dei passi Done e, per
// un'azione interrotta, anche dell'ultimo passo non Done (la chiamata fallita
// puo' essere arrivata a Flickr: gli inversi sono idempotenti). Ogni passo
// annullato viene segnato Done=false e registrato subito, cosi' un undo
// interrotto ("undo_partial") si puo' rilanciare. Le correzioni di data/geo
// che seguono un replace sulla stessa foto non si invertono: l'inverso del
// replace rimette data e geo di prima.
func (e *Executor) Undo(ctx context.Context, actionID string) (store.Action, error) {
	a, err := e.S.Action(actionID)
	if err != nil {
		return store.Action{}, err
	}
	if a.Status == "undone" {
		return store.Action{}, fmt.Errorf("azione %s gia' annullata", actionID)
	}
	if a.CaseID == purgeCaseID {
		return store.Action{}, fmt.Errorf("azione %s: una cancellazione definitiva non si puo' annullare", actionID)
	}
	if latest, err := e.latestOpen(a.CaseID); err != nil {
		return store.Action{}, err
	} else if latest != "" && latest != a.ID {
		return store.Action{}, fmt.Errorf("azione %s: annullare prima l'azione più recente %s del caso %s", actionID, latest, a.CaseID)
	}
	uncertain := -1
	if n := len(a.Steps); n > 0 && !a.Steps[n-1].Done {
		switch a.Status {
		case "partial", "running", "undoing", "undo_partial":
			uncertain = n - 1
		}
	}
	var uerr error
	for i := len(a.Steps) - 1; i >= 0; i-- {
		st := a.Steps[i]
		if !st.Done && i != uncertain {
			continue
		}
		if !followsReplace(a.Steps, i) {
			if err := e.inverse(ctx, st); err != nil {
				uerr = fmt.Errorf("undo %s, passo %s su %s: %w", actionID, st.Op, st.PhotoID, err)
				break
			}
		}
		if !st.Done {
			continue // gia' Done=false: nulla da registrare
		}
		a.Steps[i].Done = false
		a.Status = "undoing"
		if err := e.S.AppendAction(a); err != nil {
			uerr = fmt.Errorf("log azioni durante undo (passo annullato su Flickr): %w", err)
			break
		}
	}
	a.Status = "undone"
	if uerr != nil {
		a.Status = "undo_partial"
	}
	if err := e.S.AppendAction(a); err != nil {
		uerr = errors.Join(uerr, fmt.Errorf("log azioni: %w", err))
	}
	if a.Kind == store.KindAlbumsCleanup || a.Kind == store.KindAutoAlbums {
		// albums-cleanup / auto-albums: il caso (se c'e') resta com'e' (stato e ActionID
		// sono quelli dell'azione che ha cestinato)
		c, _, err := e.caseOf(a.CaseID)
		if err != nil {
			return a, errors.Join(uerr, err)
		}
		if e.R != nil {
			e.R.Done(a, c)
		}
		return a, uerr
	}
	cs, err := e.S.Cases()
	if err != nil {
		return a, errors.Join(uerr, err)
	}
	c, found := store.CaseRec{ID: a.CaseID, Base: a.CaseID}, false
	for _, x := range cs {
		if x.ID == a.CaseID {
			c, found = x, true
		}
	}
	c.ActionID, c.Status, c.Updated = a.ID, a.Status, e.Now()
	if found {
		if perr := e.S.PutCase(c); perr != nil {
			uerr = errors.Join(uerr, fmt.Errorf("salvataggio caso: %w", perr))
		}
	}
	if e.R != nil {
		e.R.Done(a, c)
	}
	return a, uerr
}

// latestOpen: l'azione piu' recente non annullata del caso ("" se nessuna).
// Gli undo vanno dal piu' recente al piu' vecchio: annullarne uno piu'
// vecchio rimetterebbe stati "prima" che l'azione successiva ha gia' cambiato.
func (e *Executor) latestOpen(caseID string) (string, error) {
	acts, err := e.S.Actions() // ordinate per id
	if err != nil {
		return "", err
	}
	latest := ""
	for _, x := range acts {
		if x.CaseID == caseID && x.Status != "undone" {
			latest = x.ID
		}
	}
	return latest, nil
}

func followsReplace(steps []store.Step, i int) bool {
	switch steps[i].Op {
	case "set_dates", "set_geo", "remove_geo":
	default:
		return false
	}
	for j := 0; j < i; j++ {
		if steps[j].Op == "replace" && steps[j].Done && steps[j].PhotoID == steps[i].PhotoID {
			return true
		}
	}
	return false
}

func ownerTagIDs(s flickr.Snapshot, match func(raw string) bool) []string {
	var ids []string
	for _, t := range s.Tags {
		if t.Author != "" && t.Author == s.Owner && match(t.Raw) {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// errGuardHidden: l'undo renderebbe piu' visibile una foto nascosta da guard.
var errGuardHidden = errors.New("foto nascosta da flickr-guard: privacy non ripristinata")

// restorePerms rimette la privacy di pv se differisce, mai allargando la
// visibilita' di una foto con guard:hidden/guard:review. perm_comment e
// perm_addmeta: quelli salvati in pv, se noti, altrimenti quelli attuali.
func (e *Executor) restorePerms(ctx context.Context, s flickr.Snapshot, pv permsVal) error {
	p := pv.Privacy
	if s.Privacy == p {
		return nil
	}
	if isHidden(s) && widens(p, s.Privacy) {
		return errGuardHidden
	}
	pc, pa := pv.PermComment, pv.PermAddMeta
	if pc < 0 {
		pc = s.PermComment
	}
	if pa < 0 {
		pa = s.PermAddMeta
	}
	return e.F.SetPerms(ctx, s.ID, p, pc, pa)
}

func (e *Executor) inverse(ctx context.Context, st store.Step) error {
	F, id := e.F, st.PhotoID
	switch st.Op {
	case "set_meta":
		var m metaVal
		if err := json.Unmarshal(st.Before, &m); err != nil {
			return err
		}
		return F.SetMeta(ctx, id, m.Title, m.Description)
	case "add_tags":
		var raws []string
		if err := json.Unmarshal(st.After, &raws); err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		for _, tid := range ownerTagIDs(s, func(raw string) bool {
			for _, r := range raws {
				if strings.EqualFold(r, raw) {
					return true
				}
			}
			return false
		}) {
			if err := F.RemoveTag(ctx, tid); err != nil {
				return err
			}
		}
		return nil
	case "set_geo", "remove_geo":
		var g *flickr.Geo
		if err := json.Unmarshal(st.Before, &g); err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		switch {
		case g == nil && s.Geo != nil:
			return F.RemoveGeo(ctx, id)
		case g != nil && !geoEq(g, s.Geo):
			return F.SetGeo(ctx, id, *g)
		}
		return nil
	case "add_person":
		var nsid string
		if err := json.Unmarshal(st.After, &nsid); err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		for _, p := range s.People {
			if p == nsid {
				return F.RemovePerson(ctx, id, nsid)
			}
		}
		return nil
	case "add_to_album":
		var a albumVal
		if err := json.Unmarshal(st.After, &a); err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		for _, x := range s.Albums {
			if x.ID == a.AlbumID {
				return F.RemoveFromAlbum(ctx, a.AlbumID, id)
			}
		}
		return nil
	case "remove_from_album":
		var a albumVal
		if err := json.Unmarshal(st.Before, &a); err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		for _, x := range s.Albums {
			if x.ID == a.AlbumID {
				return nil // gia' nell'album
			}
		}
		return F.AddToAlbum(ctx, a.AlbumID, id)
	case "add_to_trash_album":
		var a trashAlbumVal
		_ = json.Unmarshal(st.After, &a)
		if a.AlbumID == "" {
			_ = json.Unmarshal(st.Before, &a)
		}
		if a.AlbumID == "" {
			a.AlbumID = e.S.TrashAlbum() // album creato ma passo non aggiornato
		}
		if a.AlbumID == "" {
			return nil
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		for _, x := range s.Albums {
			if x.ID == a.AlbumID {
				return F.RemoveFromAlbum(ctx, a.AlbumID, id)
			}
		}
		return nil
	case "set_perms":
		p, err := decodePerms(st.Before)
		if err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		return e.restorePerms(ctx, s, p)
	case "set_dates":
		var d datesVal
		if err := json.Unmarshal(st.Before, &d); err != nil {
			return err
		}
		return F.SetDates(ctx, id, d.Taken, d.Granularity)
	case "trash":
		var tag string
		p, err := decodePerms(st.Before)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(st.After, &tag); err != nil {
			return err
		}
		s, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		if s.Privacy != p.Privacy && isHidden(s) && widens(p.Privacy, s.Privacy) {
			return errGuardHidden // il tag cestino resta: lo stato rimane coerente
		}
		for _, tid := range ownerTagIDs(s, func(raw string) bool { return strings.EqualFold(raw, tag) }) {
			if err := F.RemoveTag(ctx, tid); err != nil {
				return err
			}
		}
		if err := e.restorePerms(ctx, s, p); err != nil {
			return err
		}
		return nil
	case "replace":
		var rb replaceBefore
		if err := json.Unmarshal(st.Before, &rb); err != nil {
			return err
		}
		data, err := os.ReadFile(rb.Backup)
		if err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		if err := F.Replace(ctx, id, data); err != nil {
			return err
		}
		ns, err := F.Snapshot(ctx, id)
		if err != nil {
			return err
		}
		if !rb.Taken.IsZero() && (!ns.Taken.Equal(rb.Taken) || ns.TakenGranularity != rb.Granularity) {
			if err := F.SetDates(ctx, id, rb.Taken, rb.Granularity); err != nil {
				return err
			}
		}
		switch {
		case rb.Geo == nil && ns.Geo != nil:
			return F.RemoveGeo(ctx, id)
		case rb.Geo != nil && !geoEq(rb.Geo, ns.Geo):
			return F.SetGeo(ctx, id, *rb.Geo)
		}
		return nil
	}
	return fmt.Errorf("operazione %q sconosciuta", st.Op)
}

// ---- Purge ----

// PurgeSkip e' una foto cestinata esclusa dalla cancellazione.
type PurgeSkip struct{ PhotoID, Reason string }

// SkippedError accompagna il risultato di Purge quando alcune foto sono state
// escluse (tag guard, statistiche, foto illeggibile): gli id ritornati
// insieme restano validi.
type SkippedError struct{ Skips []PurgeSkip }

func (e *SkippedError) Error() string {
	parts := make([]string, len(e.Skips))
	for i, s := range e.Skips {
		parts[i] = s.PhotoID + " (" + s.Reason + ")"
	}
	return fmt.Sprintf("purge: %d foto escluse: %s", len(e.Skips), strings.Join(parts, "; "))
}

// flickrPhotoNotFound: codice Flickr "Photo not found".
const flickrPhotoNotFound = 1

func readFailure(err error) string {
	var ae *flickr.APIError
	if errors.As(err, &ae) && ae.Code == flickrPhotoNotFound {
		return "già cancellata"
	}
	return "lettura fallita: " + err.Error()
}

// trashDate ritorna la data del tag cestino aggiunto dal proprietario.
func trashDate(s flickr.Snapshot) (time.Time, bool) {
	for _, t := range s.Tags {
		if t.Author == "" || t.Author != s.Owner || !strings.HasPrefix(strings.ToLower(t.Raw), trashPrefix) {
			continue
		}
		if d, err := time.Parse("2006-01-02", t.Raw[len(trashPrefix):]); err == nil {
			return d, true
		}
	}
	return time.Time{}, false
}

// eligible: "" se la foto si puo' cancellare, altrimenti il motivo da
// segnalare; old=false se semplicemente non e' ancora scaduta (non segnalata).
func eligible(s flickr.Snapshot, cutoff time.Time) (reason string, old bool) {
	d, ok := trashDate(s)
	if !ok {
		return "", false // non piu' nel cestino (ripristinata a mano)
	}
	if !d.Before(cutoff) {
		return "", false
	}
	if hasGuardTag(s) {
		return "tag guard", true
	}
	if s.Privacy != (flickr.Privacy{}) {
		return "di nuovo visibile", true
	}
	if s.Stats.Any() {
		return "statistiche non zero", true
	}
	if s.Stats.Albums > 0 {
		// gli album non sono statistiche, ma cancellarla la toglierebbe
		// dall'album (non automatico)
		return "ancora in un album", true
	}
	return "", true
}

// Purge elenca (confirm=false) o cancella definitivamente (confirm=true) le
// foto cestinate da flickr-sync da piu' di olderThan. Le candidate vengono
// dal log azioni (passi "trash" Done di azioni non annullate), mai da una
// ricerca su Flickr. Ogni cancellazione e' registrata come azione "purge".
func (e *Executor) Purge(ctx context.Context, olderThan time.Duration, confirm bool) ([]string, error) {
	if confirm {
		perms, err := e.F.CheckPerms(ctx)
		if err != nil {
			return nil, err
		}
		if perms != "delete" {
			return nil, errors.New(errNoDelete)
		}
	}
	actions, err := e.S.Actions()
	if err != nil {
		return nil, err
	}
	deleted := map[string]bool{}
	for _, a := range actions {
		if a.CaseID != purgeCaseID {
			continue
		}
		for _, st := range a.Steps {
			if st.Op == "delete" && st.Done {
				deleted[st.PhotoID] = true
			}
		}
	}
	seen := map[string]bool{}
	var cands []string
	for _, a := range actions {
		if (a.Status != "done" && a.Status != "partial") || a.CaseID == purgeCaseID {
			continue
		}
		for _, st := range a.Steps {
			if st.Op == "trash" && st.Done && !seen[st.PhotoID] && !deleted[st.PhotoID] {
				seen[st.PhotoID] = true
				cands = append(cands, st.PhotoID)
			}
		}
	}

	cutoff := e.Now().Add(-olderThan)
	var out []string
	var skips []PurgeSkip
	snaps := map[string]flickr.Snapshot{}
	for _, id := range cands {
		s, err := e.F.Snapshot(ctx, id)
		if err != nil {
			skips = append(skips, PurgeSkip{id, readFailure(err)})
			continue
		}
		reason, old := eligible(s, cutoff)
		switch {
		case !old:
		case reason != "":
			skips = append(skips, PurgeSkip{id, reason})
		default:
			out = append(out, id)
			snaps[id] = s
		}
	}
	skipErr := func() error {
		if len(skips) == 0 {
			return nil
		}
		return &SkippedError{Skips: skips}
	}
	if !confirm {
		return out, skipErr()
	}

	var done []string
	for _, id := range out {
		s, err := e.F.Snapshot(ctx, id) // statistiche rilette subito prima
		if err != nil {
			skips = append(skips, PurgeSkip{id, readFailure(err)})
			continue
		}
		if reason, old := eligible(s, cutoff); reason != "" || !old {
			if reason == "" {
				reason = "non piu' nel cestino"
			}
			skips = append(skips, PurgeSkip{id, reason})
			continue
		}
		if err := e.recordDelete(ctx, s); err != nil {
			return done, errors.Join(err, skipErr())
		}
		done = append(done, id)
	}
	return done, skipErr()
}

// recordDelete cancella la foto registrando il passo prima e dopo.
func (e *Executor) recordDelete(ctx context.Context, s flickr.Snapshot) error {
	id, err := e.S.NextActionID()
	if err != nil {
		return err
	}
	r := &run{e: e, ctx: ctx, a: store.Action{ID: id, CaseID: purgeCaseID, Status: "running", At: e.Now()}}
	err = r.step("delete", s.ID, s, nil, func() error { return e.F.Delete(ctx, s.ID) })
	r.a.Status = "done"
	if err != nil {
		r.a.Status = "partial"
	}
	if r.appended {
		if aerr := e.S.AppendAction(r.a); aerr != nil {
			err = errors.Join(err, aerr)
		}
	}
	return err
}
