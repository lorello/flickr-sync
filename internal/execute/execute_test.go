package execute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
	"flickrsync/internal/local"
	"flickrsync/internal/store"
)

const (
	me   = "me@N00"
	base = "PXL_20260913_162329255"
)

var now = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

// fake e' un Flickr in memoria che registra le chiamate.
type fake struct {
	photos  map[string]*flickr.Snapshot
	files   map[string][]byte
	calls   []string
	perms   string
	nextTag int
	snapN   map[string]int
	// hook opzionali
	fail       map[string]error // per metodo
	failNth    map[string]int   // fallisce solo l'n-esima chiamata del metodo (con failNthErr)
	nth        map[string]int
	replaceErr error // Replace applicato su Flickr, poi errore (es. timeout)
	onReplace  func(s *flickr.Snapshot)
	onSnapshot func(id string, n int, s *flickr.Snapshot)
	replaced   [][]byte
	sets       map[string]string // album esistenti: id -> titolo
	nextSet    int
}

func newFake() *fake {
	return &fake{photos: map[string]*flickr.Snapshot{}, files: map[string][]byte{}, perms: "write",
		snapN: map[string]int{}, fail: map[string]error{}}
}

func cloneSnap(s flickr.Snapshot) flickr.Snapshot {
	s.Tags = append([]flickr.Tag(nil), s.Tags...)
	s.People = append([]string(nil), s.People...)
	s.Albums = append([]flickr.Album(nil), s.Albums...)
	if len(s.Tags) == 0 {
		s.Tags = nil
	}
	if len(s.Albums) == 0 {
		s.Albums = nil
	}
	if len(s.People) == 0 {
		s.People = nil
	}
	if s.Geo != nil {
		g := *s.Geo
		s.Geo = &g
	}
	return s
}

func (f *fake) add(s flickr.Snapshot) {
	if s.Owner == "" {
		s.Owner = me
	}
	for i := range s.Tags {
		if s.Tags[i].ID == "" {
			f.nextTag++
			s.Tags[i].ID = fmt.Sprintf("t%d", f.nextTag)
		}
		if s.Tags[i].Author == "" {
			s.Tags[i].Author = s.Owner
		}
	}
	c := cloneSnap(s)
	f.photos[s.ID] = &c
}

func (f *fake) rec(m string, args ...any) error {
	f.calls = append(f.calls, strings.TrimSpace(m+" "+fmt.Sprint(args...)))
	if f.nth == nil {
		f.nth = map[string]int{}
	}
	f.nth[m]++
	if n, ok := f.failNth[m]; ok && n == f.nth[m] {
		return fmt.Errorf("%s: fallita la chiamata %d", m, n)
	}
	return f.fail[m]
}

func (f *fake) get(id string) (*flickr.Snapshot, error) {
	p, ok := f.photos[id]
	if !ok {
		return nil, &flickr.APIError{Code: 1, Message: "Photo not found"}
	}
	return p, nil
}

func (f *fake) writes() []string {
	var w []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "Snapshot") && !strings.HasPrefix(c, "DownloadOriginal") && !strings.HasPrefix(c, "CheckPerms") &&
			!strings.HasPrefix(c, "FindByBase") && !strings.HasPrefix(c, "FindAlbumByTitle") && !strings.HasPrefix(c, "AlbumExists") &&
			!strings.HasPrefix(c, "AlbumIDsByTitle") && !strings.HasPrefix(c, "AlbumPhotoIDs") {
			w = append(w, c)
		}
	}
	return w
}

func (f *fake) Snapshot(_ context.Context, id string) (flickr.Snapshot, error) {
	if err := f.rec("Snapshot", id); err != nil {
		return flickr.Snapshot{}, err
	}
	p, err := f.get(id)
	if err != nil {
		return flickr.Snapshot{}, err
	}
	f.snapN[id]++
	if f.onSnapshot != nil {
		f.onSnapshot(id, f.snapN[id], p)
	}
	return cloneSnap(*p), nil
}

func (f *fake) DownloadOriginal(_ context.Context, s flickr.Snapshot) ([]byte, error) {
	if err := f.rec("DownloadOriginal", s.ID); err != nil {
		return nil, err
	}
	return append([]byte(nil), f.files[s.ID]...), nil
}

func (f *fake) CheckPerms(context.Context) (string, error) {
	return f.perms, f.rec("CheckPerms")
}

func (f *fake) Replace(_ context.Context, id string, jpeg []byte) error {
	if err := f.rec("Replace", id, " ", string(jpeg)); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	f.files[id] = append([]byte(nil), jpeg...)
	f.replaced = append(f.replaced, f.files[id])
	if f.onReplace != nil {
		f.onReplace(p)
	}
	return f.replaceErr
}

func (f *fake) SetPerms(_ context.Context, id string, pr flickr.Privacy, permComment, permAddMeta int) error {
	if err := f.rec("SetPerms", id, " ", pr, " ", fmt.Sprintf("%d/%d", permComment, permAddMeta)); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	p.Privacy = pr
	if permComment < 0 {
		permComment = flickr.FallbackPermComment
	}
	if permAddMeta < 0 {
		permAddMeta = flickr.FallbackPermAddMeta
	}
	p.PermComment, p.PermAddMeta = permComment, permAddMeta
	return nil
}

// FindByBase: come il client, raggruppa per titolo (finestra di scatto ignorata).
func (f *fake) FindByBase(_ context.Context, b string, _ time.Time) ([]flickr.Photo, map[int][]flickr.Photo, error) {
	if err := f.rec("FindByBase", b); err != nil {
		return nil, nil, err
	}
	var ids []string
	for id := range f.photos {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var origs []flickr.Photo
	copies := map[int][]flickr.Photo{}
	for _, id := range ids {
		p := f.photos[id]
		if p.Title == b {
			origs = append(origs, flickr.Photo{ID: id, Title: p.Title})
			continue
		}
		if rest, ok := strings.CutPrefix(p.Title, b+"~"); ok {
			if n, err := strconv.Atoi(rest); err == nil && n > 0 && strconv.Itoa(n) == rest {
				copies[n] = append(copies[n], flickr.Photo{ID: id, Title: p.Title})
			}
		}
	}
	return origs, copies, nil
}

func (f *fake) SetMeta(_ context.Context, id, title, desc string) error {
	if err := f.rec("SetMeta", id, " ", title, "|", desc); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	p.Title, p.Description = title, desc
	return nil
}

func (f *fake) AddTags(_ context.Context, id string, raw []string) error {
	if err := f.rec("AddTags", id, " ", strings.Join(raw, ",")); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	for _, r := range raw {
		f.nextTag++
		p.Tags = append(p.Tags, flickr.Tag{ID: fmt.Sprintf("t%d", f.nextTag), Raw: r, Author: p.Owner})
	}
	return nil
}

func (f *fake) RemoveTag(_ context.Context, tagID string) error {
	if err := f.rec("RemoveTag", tagID); err != nil {
		return err
	}
	for _, p := range f.photos {
		for i, t := range p.Tags {
			if t.ID == tagID {
				p.Tags = append(p.Tags[:i:i], p.Tags[i+1:]...)
				return nil
			}
		}
	}
	return &flickr.APIError{Code: 1, Message: "Tag not found"}
}

func (f *fake) SetDates(_ context.Context, id string, taken time.Time, gran string) error {
	if err := f.rec("SetDates", id, " ", taken.Format(time.DateTime), " ", gran); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	p.Taken, p.TakenGranularity = taken, gran
	return nil
}

func (f *fake) SetGeo(_ context.Context, id string, g flickr.Geo) error {
	if err := f.rec("SetGeo", id, " ", g); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	p.Geo = &g
	return nil
}

func (f *fake) RemoveGeo(_ context.Context, id string) error {
	if err := f.rec("RemoveGeo", id); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	p.Geo = nil
	return nil
}

func (f *fake) AddPerson(_ context.Context, id, nsid string) error {
	if err := f.rec("AddPerson", id, " ", nsid); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	p.People = append(p.People, nsid)
	return nil
}

func (f *fake) RemovePerson(_ context.Context, id, nsid string) error {
	if err := f.rec("RemovePerson", id, " ", nsid); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	for i, n := range p.People {
		if n == nsid {
			p.People = append(p.People[:i:i], p.People[i+1:]...)
			return nil
		}
	}
	return errors.New("person not found")
}

func (f *fake) IsAutoAlbum(title string) bool { return title == "Auto caricamento" }

func (f *fake) AddToAlbum(_ context.Context, albumID, id string) error {
	if err := f.rec("AddToAlbum", albumID, id); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	title := "t-" + albumID
	if t, ok := f.sets[albumID]; ok {
		title = t
	}
	p.Albums = append(p.Albums, flickr.Album{ID: albumID, Title: title})
	return nil
}

func (f *fake) FindAlbumByTitle(_ context.Context, title string) (string, error) {
	if err := f.rec("FindAlbumByTitle", title); err != nil {
		return "", err
	}
	for id, t := range f.sets {
		if strings.EqualFold(t, title) {
			return id, nil
		}
	}
	return "", nil
}

func (f *fake) AlbumExists(_ context.Context, id string) (bool, error) {
	if err := f.rec("AlbumExists", id); err != nil {
		return false, err
	}
	_, ok := f.sets[id]
	return ok, nil
}

func (f *fake) CreateAlbum(_ context.Context, title, primary string) (string, error) {
	if err := f.rec("CreateAlbum", title, " ", primary); err != nil {
		return "", err
	}
	p, err := f.get(primary)
	if err != nil {
		return "", err
	}
	if f.sets == nil {
		f.sets = map[string]string{}
	}
	f.nextSet++
	id := fmt.Sprintf("set%d", f.nextSet)
	f.sets[id] = title
	p.Albums = append(p.Albums, flickr.Album{ID: id, Title: title})
	return id, nil
}

func (f *fake) RemoveFromAlbum(_ context.Context, albumID, id string) error {
	if err := f.rec("RemoveFromAlbum", albumID, id); err != nil {
		return err
	}
	p, err := f.get(id)
	if err != nil {
		return err
	}
	for i, a := range p.Albums {
		if a.ID == albumID {
			p.Albums = append(p.Albums[:i:i], p.Albums[i+1:]...)
			return nil
		}
	}
	return errors.New("photo not in album")
}

func (f *fake) Delete(_ context.Context, id string) error {
	if err := f.rec("Delete", id); err != nil {
		return err
	}
	delete(f.photos, id)
	return nil
}

type reporter struct{ got []store.Action }

func (r *reporter) Done(a store.Action, _ store.CaseRec) { r.got = append(r.got, a) }

type env struct {
	f  *fake
	s  *store.Store
	e  *Executor
	r  *reporter
	tp string // file locale
}

func setup(t *testing.T) *env {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	tp := filepath.Join(t.TempDir(), base+"~2.jpg")
	if err := os.WriteFile(tp, []byte("NEW"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake()
	r := &reporter{}
	return &env{f: f, s: s, r: r, tp: tp, e: &Executor{F: f, S: s, R: r, Now: func() time.Time { return now }}}
}

func (v *env) copyCase(orig, cp string) decide.Case {
	c := decide.Case{
		Event: local.Event{Kind: local.CopyAppeared, File: local.File{Path: v.tp,
			Name: local.Name{Title: base + "~2", Base: base, Copy: 2}, ModTime: now.Add(-48 * time.Hour)}},
		LocalCopyMTime: now.Add(-48 * time.Hour),
		Now:            now,
		Copies:         map[int][]flickr.Snapshot{},
	}
	if orig != "" {
		c.Originals = []flickr.Snapshot{*v.f.photos[orig]}
	}
	if cp != "" {
		c.Copies[2] = []flickr.Snapshot{*v.f.photos[cp]}
	}
	return c
}

func (v *env) rewrittenCase(orig string) decide.Case {
	return decide.Case{
		Event: local.Event{Kind: local.Rewritten, File: local.File{Path: v.tp,
			Name: local.Name{Title: base, Base: base}, ModTime: now.Add(-48 * time.Hour)}},
		Now:       now,
		Originals: []flickr.Snapshot{*v.f.photos[orig]},
	}
}

func caseFor(live decide.Case) store.CaseRec {
	return store.CaseRec{ID: base, Base: base, Status: "pending", Decision: decide.Decide(live)}
}

func (v *env) caseRec(t *testing.T) store.CaseRec {
	t.Helper()
	cs, err := v.s.Cases()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == base {
			return c
		}
	}
	t.Fatal("case not found")
	return store.CaseRec{}
}

func tagRaws(s *flickr.Snapshot) []string {
	var r []string
	for _, t := range s.Tags {
		r = append(r, t.Raw)
	}
	return r
}

func has(list []string, x string) bool {
	for _, l := range list {
		if l == x {
			return true
		}
	}
	return false
}

var (
	public  = flickr.Privacy{Public: true}
	private = flickr.Privacy{}
	geo1    = &flickr.Geo{Lat: "39.2", Lon: "9.1", Accuracy: 16}
	t0      = time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC)
	t1      = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
)

func (v *env) keepCopyFixture() {
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Description: "mare", Privacy: public, Geo: geo1,
		Tags:   []flickr.Tag{{Raw: "sardegna"}, {Raw: "flickrsync:old=1"}, {Raw: "Guard:checked"}},
		People: []string{"N1"}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: private, Tags: []flickr.Tag{{Raw: "mio"}}})
}

func TestExecuteKeepCopyCopiesMetaAndPrivacy(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	c := caseFor(live)
	if c.Decision.Kind != decide.KeepCopyTrashOriginal {
		t.Fatalf("fixture: %+v", c.Decision)
	}
	a, err := v.e.Execute(context.Background(), c, live)
	if err != nil {
		t.Fatal(err)
	}
	cp, o := v.f.photos["c"], v.f.photos["o"]
	if cp.Privacy != public || cp.Description != "mare" || cp.Title != base+"~2" {
		t.Fatalf("copy %+v", cp)
	}
	if !has(tagRaws(cp), "sardegna") || has(tagRaws(cp), "flickrsync:old=1") || has(tagRaws(cp), "Guard:checked") || !has(tagRaws(cp), "mio") {
		t.Fatalf("copy tags %v", tagRaws(cp))
	}
	if !reflect.DeepEqual(cp.People, []string{"N1"}) || cp.Geo == nil || *cp.Geo != *geo1 {
		t.Fatalf("copy people/geo %+v %+v", cp.People, cp.Geo)
	}
	if o.Privacy != private || !has(tagRaws(o), "flickrsync:trash=2026-10-28") {
		t.Fatalf("orig %+v", o)
	}
	// privacy della copia per ultima tra i metadati, poi il cestino, poi
	// l'album cestino (creato con l'originale come copertina)
	w := v.f.writes()
	if !strings.HasPrefix(w[len(w)-4], "SetPerms c") || !strings.HasPrefix(w[len(w)-3], "SetPerms o") || !strings.HasPrefix(w[len(w)-2], "AddTags o") ||
		!strings.HasPrefix(w[len(w)-1], "CreateAlbum") {
		t.Fatalf("order %v", w)
	}
	if a.Status != "done" || v.caseRec(t).Status != "done" || v.caseRec(t).ActionID != a.ID {
		t.Fatalf("action %+v case %+v", a, v.caseRec(t))
	}
	for _, st := range a.Steps {
		if !st.Done {
			t.Fatalf("step not done %+v", st)
		}
	}
	if len(v.r.got) != 1 {
		t.Fatalf("reporter %v", v.r.got)
	}
	logged, _ := v.s.Action(a.ID)
	if !reflect.DeepEqual(logged.Steps, a.Steps) {
		t.Fatalf("log %+v", logged)
	}
}

func TestExecuteKeepCopyHandwrittenTitle(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: "Tramonto", Privacy: public})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: public})
	live := v.copyCase("o", "c")
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err != nil {
		t.Fatal(err)
	}
	if v.f.photos["c"].Title != "Tramonto" {
		t.Fatalf("%+v", v.f.photos["c"])
	}
}

func TestExecuteReplaceBacksUpAndRestoresDateGeo(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Taken: t0, TakenGranularity: "0", Geo: geo1,
		OriginalFormat: "jpg", Description: "Motion: https://example/FlickrMP", Stats: flickr.Stats{Views: 5}})
	v.f.files["o"] = []byte("OLD")
	v.f.onReplace = func(s *flickr.Snapshot) { s.Taken = t1; s.Geo = nil }
	live := v.rewrittenCase("o")
	c := caseFor(live)
	a, err := v.e.Execute(context.Background(), c, live)
	if err != nil {
		t.Fatal(err)
	}
	if string(v.f.files["o"]) != "NEW" {
		t.Fatalf("not replaced")
	}
	o := v.f.photos["o"]
	if !o.Taken.Equal(t0) || o.Geo == nil || *o.Geo != *geo1 {
		t.Fatalf("not restored %+v", o)
	}
	if !has(v.f.calls, "SetDates o "+t0.Format(time.DateTime)+" 0") {
		t.Fatalf("calls %v", v.f.calls)
	}
	dir := v.s.BackupDir(a.ID)
	if b, err := os.ReadFile(filepath.Join(dir, "original.jpg")); err != nil || string(b) != "OLD" {
		t.Fatalf("backup %q %v", b, err)
	}
	var meta flickr.Snapshot
	if b, err := os.ReadFile(filepath.Join(dir, "meta.json")); err != nil || json.Unmarshal(b, &meta) != nil || meta.ID != "o" || !meta.Taken.Equal(t0) {
		t.Fatalf("meta %+v %v", meta, err)
	}
	if !a.MotionNote || a.Status != "done" {
		t.Fatalf("%+v", a)
	}
	var ops []string
	for _, s := range a.Steps {
		ops = append(ops, s.Op)
	}
	if !reflect.DeepEqual(ops, []string{"replace", "set_dates", "set_geo"}) {
		t.Fatalf("ops %v", ops)
	}
}

func TestExecuteNoReplaceWhenBackupFails(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 5}})
	v.f.fail["DownloadOriginal"] = errors.New("boom")
	live := v.rewrittenCase("o")
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err == nil {
		t.Fatal("expected error")
	}
	if len(v.f.writes()) != 0 {
		t.Fatalf("writes %v", v.f.writes())
	}
}

func TestExecuteRedecidesOnLiveStats(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	c := caseFor(live) // row1 con i dati vecchi
	v.f.photos["c"].Stats.Faves = 1
	v.f.photos["o"].Stats.Comments = 1
	a, err := v.e.Execute(context.Background(), c, live) // live con snapshot vecchi: l'esecutore rilegge
	if !errors.Is(err, ErrNeedsDecision) {
		t.Fatalf("err %v", err)
	}
	if a.ID != "" || len(v.f.writes()) != 0 {
		t.Fatalf("action %+v writes %v", a, v.f.writes())
	}
	got := v.caseRec(t)
	if got.Status != "ask" || got.Decision.Reason != "decisione cambiata con dati aggiornati" {
		t.Fatalf("case %+v", got)
	}
}

func TestExecuteAbortsTrashWhenStatsAppear(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	v.f.onSnapshot = func(id string, n int, s *flickr.Snapshot) {
		if id == "o" && n == 2 { // rilettura subito prima del cestino
			s.Stats.Faves = 1
		}
	}
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if !errors.Is(err, ErrNeedsDecision) {
		t.Fatalf("err %v", err)
	}
	if v.f.photos["o"].Privacy != public || has(tagRaws(v.f.photos["o"]), "flickrsync:trash=2026-10-28") {
		t.Fatalf("orig trashed %+v", v.f.photos["o"])
	}
	if a.Status != "partial" || v.caseRec(t).Status != "ask" {
		t.Fatalf("action %+v case %+v", a, v.caseRec(t))
	}
}

func TestExecuteNeverPublishesGuardedCopy(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	v.f.photos["c"].Tags = append(v.f.photos["c"].Tags, flickr.Tag{ID: "g", Raw: "guard:hidden", Author: me})
	live := v.copyCase("o", "c")
	c := caseFor(live)
	c.Decision = decide.Decision{Kind: decide.KeepCopyTrashOriginal, Row: 1, Keep: []string{"c"}, Trash: []string{"o"}, CopyMetaFrom: "o"}
	if _, err := v.e.Execute(context.Background(), c, live); !errors.Is(err, ErrNeedsDecision) {
		t.Fatalf("err %v", err)
	}
	if len(v.f.writes()) != 0 || v.f.photos["c"].Privacy != private {
		t.Fatalf("writes %v", v.f.writes())
	}
}

func row3Fixture(v *env) (decide.Case, store.CaseRec) {
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Taken: t0, OriginalFormat: "jpg", Stats: flickr.Stats{Views: 7}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: public})
	v.f.files["o"] = []byte("OLD")
	live := v.copyCase("o", "c")
	return live, caseFor(live)
}

func TestExecutePartialFailureIsUndoable(t *testing.T) {
	v := setup(t)
	live, c := row3Fixture(v)
	if c.Decision.Kind != decide.ReplaceOriginalTrashCopy {
		t.Fatalf("fixture %+v", c.Decision)
	}
	v.f.fail["SetPerms"] = errors.New("boom")
	a, err := v.e.Execute(context.Background(), c, live)
	if err == nil || a.Status != "partial" || v.caseRec(t).Status != "partial" {
		t.Fatalf("err %v action %+v case %+v", err, a, v.caseRec(t))
	}
	if !a.Steps[0].Done || a.Steps[0].Op != "replace" || a.Steps[len(a.Steps)-1].Done {
		t.Fatalf("steps %+v", a.Steps)
	}
	delete(v.f.fail, "SetPerms")
	u, err := v.e.Undo(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(v.f.files["o"]) != "OLD" || len(v.f.replaced) != 2 {
		t.Fatalf("not restored: %q %d", v.f.files["o"], len(v.f.replaced))
	}
	if u.Status != "undone" || v.caseRec(t).Status != "undone" {
		t.Fatalf("undo %+v case %+v", u, v.caseRec(t))
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err == nil {
		t.Fatal("double undo must fail")
	}
}

func TestUndoReplaceRestoresDates(t *testing.T) {
	v := setup(t)
	live, c := row3Fixture(v)
	v.f.onReplace = func(s *flickr.Snapshot) { s.Taken = t1; s.Geo = geo1 }
	a, err := v.e.Execute(context.Background(), c, live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	o, cp := v.f.photos["o"], v.f.photos["c"]
	if string(v.f.files["o"]) != "OLD" || !o.Taken.Equal(t0) || o.Geo != nil {
		t.Fatalf("orig %+v", o)
	}
	if cp.Privacy != public || len(cp.Tags) != 0 {
		t.Fatalf("copy %+v", cp)
	}
}

func TestUndoKeepCopyRestoresBoth(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	origBefore, copyBefore := cloneSnap(*v.f.photos["o"]), cloneSnap(*v.f.photos["c"])
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	u, err := v.e.Undo(context.Background(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cloneSnap(*v.f.photos["o"]), origBefore) {
		t.Fatalf("orig\n got %+v\nwant %+v", *v.f.photos["o"], origBefore)
	}
	if !reflect.DeepEqual(cloneSnap(*v.f.photos["c"]), copyBefore) {
		t.Fatalf("copy\n got %+v\nwant %+v", *v.f.photos["c"], copyBefore)
	}
	if u.Status != "undone" || v.caseRec(t).Status != "undone" || len(v.r.got) != 2 {
		t.Fatalf("undo %+v case %+v", u, v.caseRec(t))
	}
}

func TestExecuteRejectsNonActionable(t *testing.T) {
	v := setup(t)
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.Ask}}
	if _, err := v.e.Execute(context.Background(), c, decide.Case{}); err == nil {
		t.Fatal("expected error")
	}
}

func purgeFixture(t *testing.T, v *env) {
	t.Helper()
	old := "flickrsync:trash=2026-10-01"
	v.f.add(flickr.Snapshot{ID: "p1", Tags: []flickr.Tag{{Raw: old}}})
	v.f.add(flickr.Snapshot{ID: "p2", Tags: []flickr.Tag{{Raw: old}, {Raw: "guard:hidden"}}})
	v.f.add(flickr.Snapshot{ID: "p3", Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-27"}}})
	v.f.add(flickr.Snapshot{ID: "p4", Tags: []flickr.Tag{{Raw: old, Author: "other@N01"}}})
	v.f.add(flickr.Snapshot{ID: "p5", Tags: []flickr.Tag{{Raw: old}}}) // azione annullata
	steps := func(ids ...string) []store.Step {
		var s []store.Step
		for _, id := range ids {
			s = append(s, store.Step{Op: "trash", PhotoID: id, Done: true})
		}
		return s
	}
	for _, a := range []store.Action{
		{ID: "a0001", CaseID: "x", Status: "done", Steps: steps("p1", "p2", "p3", "p4")},
		{ID: "a0002", CaseID: "y", Status: "undone", Steps: steps("p5")},
	} {
		if err := v.s.AppendAction(a); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPurgeSkipsGuardAndNeedsDelete(t *testing.T) {
	v := setup(t)
	purgeFixture(t, v)
	ids, err := v.e.Purge(context.Background(), 7*24*time.Hour, false)
	var sk *SkippedError
	if !errors.As(err, &sk) || len(sk.Skips) != 1 || sk.Skips[0].PhotoID != "p2" {
		t.Fatalf("err %v", err)
	}
	if !reflect.DeepEqual(ids, []string{"p1"}) {
		t.Fatalf("ids %v", ids)
	}
	if len(v.f.writes()) != 0 {
		t.Fatalf("writes %v", v.f.writes())
	}
	_, err = v.e.Purge(context.Background(), 7*24*time.Hour, true)
	if err == nil || err.Error() != "serve token con permesso delete: rilanciare authorize con perms=delete" {
		t.Fatalf("err %v", err)
	}
	if len(v.f.writes()) != 0 {
		t.Fatalf("writes %v", v.f.writes())
	}
}

func TestPurgeDeletesWithDeletePerms(t *testing.T) {
	v := setup(t)
	purgeFixture(t, v)
	v.f.perms = "delete"
	v.f.add(flickr.Snapshot{ID: "p6", Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-01"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0003", CaseID: "z", Status: "done",
		Steps: []store.Step{{Op: "trash", PhotoID: "p6", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	v.f.onSnapshot = func(id string, n int, s *flickr.Snapshot) {
		if id == "p6" && n == 2 { // rilettura subito prima del delete
			s.Stats.Faves = 1
		}
	}
	ids, err := v.e.Purge(context.Background(), 7*24*time.Hour, true)
	var sk *SkippedError
	if !errors.As(err, &sk) || len(sk.Skips) != 2 {
		t.Fatalf("err %v", err)
	}
	if !reflect.DeepEqual(ids, []string{"p1"}) || !reflect.DeepEqual(v.f.writes(), []string{"Delete p1"}) {
		t.Fatalf("ids %v writes %v", ids, v.f.writes())
	}
	// una foto gia' cancellata non viene riproposta
	v.f.onSnapshot = nil
	v.f.calls = nil
	ids, _ = v.e.Purge(context.Background(), 7*24*time.Hour, false)
	if has(ids, "p1") || has(v.f.calls, "Snapshot p1") {
		t.Fatalf("p1 again: %v %v", ids, v.f.calls)
	}
}

func TestExecuteNoReplaceWhenOriginalEmpty(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 5}})
	live := v.rewrittenCase("o")
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err == nil {
		t.Fatal("expected error")
	}
	if len(v.f.writes()) != 0 {
		t.Fatalf("writes %v", v.f.writes())
	}
	if cs, _ := v.s.Cases(); len(cs) != 0 {
		t.Fatalf("case touched without writes: %+v", cs)
	}
}

// ---- fix round 1 ----

func TestUndoRestoresBackupAfterFailedReplace(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Taken: t0, OriginalFormat: "jpg",
		Description: "flickrmp link", Stats: flickr.Stats{Views: 5}})
	v.f.files["o"] = []byte("OLD")
	v.f.replaceErr = errors.New("timeout")
	live := v.rewrittenCase("o")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err == nil || a.Status != "partial" || a.Steps[len(a.Steps)-1].Op != "replace" || a.Steps[len(a.Steps)-1].Done {
		t.Fatalf("err %v action %+v", err, a)
	}
	if a.MotionNote {
		t.Fatal("MotionNote set although replace failed")
	}
	v.f.replaceErr = nil
	u, err := v.e.Undo(context.Background(), a.ID)
	if err != nil || u.Status != "undone" {
		t.Fatalf("undo %+v %v", u, err)
	}
	if string(v.f.files["o"]) != "OLD" {
		t.Fatalf("backup not restored: %q", v.f.files["o"])
	}
}

func TestUndoRestoresPrivacyAfterFailedTrashRollback(t *testing.T) {
	v := setup(t)
	live, c := row3Fixture(v)
	v.f.failNth = map[string]int{"SetPerms": 2} // 1: privata ok, 2: rollback fallisce
	v.f.fail["AddTags"] = errors.New("boom")
	a, err := v.e.Execute(context.Background(), c, live)
	if err == nil || a.Status != "partial" {
		t.Fatalf("err %v action %+v", err, a)
	}
	if v.f.photos["c"].Privacy != private {
		t.Fatalf("fixture: copy should be left private, %+v", v.f.photos["c"])
	}
	v.f.failNth = nil
	delete(v.f.fail, "AddTags")
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if v.f.photos["c"].Privacy != public || string(v.f.files["o"]) != "OLD" {
		t.Fatalf("copy %+v orig %q", v.f.photos["c"], v.f.files["o"])
	}
}

func TestUndoTrashPartialFailureRemovesTag(t *testing.T) {
	v := setup(t)
	live, c := row3Fixture(v)
	v.f.failNth = map[string]int{"SetPerms": 2}
	v.f.fail["AddTags"] = errors.New("boom")
	a, _ := v.e.Execute(context.Background(), c, live)
	delete(v.f.fail, "AddTags")
	v.f.failNth = nil
	// il tag e' arrivato a Flickr nonostante l'errore: l'undo deve toglierlo
	v.f.photos["c"].Tags = append(v.f.photos["c"].Tags, flickr.Tag{ID: "tx", Raw: "flickrsync:trash=2026-10-28", Author: me})
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if len(v.f.photos["c"].Tags) != 0 || v.f.photos["c"].Privacy != public {
		t.Fatalf("copy %+v", v.f.photos["c"])
	}
}

func TestUndoRefusesToRepublishGuardedPhoto(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	o := v.f.photos["o"]
	o.Tags = append(o.Tags, flickr.Tag{ID: "gh", Raw: "guard:hidden", Author: me})
	u, err := v.e.Undo(context.Background(), a.ID)
	if err == nil || !strings.Contains(err.Error(), "foto nascosta da flickr-guard: privacy non ripristinata") {
		t.Fatalf("err %v", err)
	}
	if o.Privacy != private || u.Status != "undo_partial" {
		t.Fatalf("orig %+v undo %+v", o, u)
	}
	last := u.Steps[len(u.Steps)-2] // the last one is add_to_trash_album (undone first)
	if last.Op != "trash" || !last.Done || u.Steps[len(u.Steps)-1].Done {
		t.Fatalf("trash step should stay not-undone: %+v", last)
	}
	if v.caseRec(t).Status != "undo_partial" || len(v.r.got) != 2 || v.r.got[1].Status != "undo_partial" {
		t.Fatalf("case %+v reporter %+v", v.caseRec(t), v.r.got)
	}
}

func TestUndoMissingCaseDoesNotCreateOne(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "c", Title: "nuovo", Description: "d"})
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: "sparito", Status: "done", Steps: []store.Step{
		{Op: "set_meta", PhotoID: "c", Before: json.RawMessage(`{"Title":"vecchio","Description":""}`), After: json.RawMessage(`{}`), Done: true}}}); err != nil {
		t.Fatal(err)
	}
	u, err := v.e.Undo(context.Background(), "a0001")
	if err != nil || u.Status != "undone" || v.f.photos["c"].Title != "vecchio" {
		t.Fatalf("%+v %v", u, err)
	}
	if cs, _ := v.s.Cases(); len(cs) != 0 {
		t.Fatalf("case fabricated: %+v", cs)
	}
}

func TestExecuteRejectsEmptyLocalFile(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 5}})
	v.f.files["o"] = []byte("OLD")
	if err := os.WriteFile(v.tp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	live := v.rewrittenCase("o")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err == nil || a.ID != "" || len(v.f.writes()) != 0 {
		t.Fatalf("err %v action %+v writes %v", err, a, v.f.writes())
	}
}

func TestPurgeOnlyDoneOrPartialActions(t *testing.T) {
	v := setup(t)
	old := "flickrsync:trash=2026-10-01"
	for _, id := range []string{"q1", "q2", "q3"} {
		v.f.add(flickr.Snapshot{ID: id, Tags: []flickr.Tag{{Raw: old}}})
	}
	tr := func(id string) []store.Step { return []store.Step{{Op: "trash", PhotoID: id, Done: true}} }
	for _, a := range []store.Action{
		{ID: "a0001", CaseID: "x", Status: "undo_partial", Steps: tr("q1")},
		{ID: "a0002", CaseID: "y", Status: "partial", Steps: tr("q2")},
		{ID: "a0003", CaseID: "z", Status: "undoing", Steps: tr("q3")},
	} {
		if err := v.s.AppendAction(a); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := v.e.Purge(context.Background(), 7*24*time.Hour, false)
	if err != nil || !reflect.DeepEqual(ids, []string{"q2"}) {
		t.Fatalf("ids %v err %v", ids, err)
	}
}

func TestPurgeReportsAlreadyDeleted(t *testing.T) {
	v := setup(t)
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: "x", Status: "done",
		Steps: []store.Step{{Op: "trash", PhotoID: "gone", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	ids, err := v.e.Purge(context.Background(), 7*24*time.Hour, false)
	var sk *SkippedError
	if len(ids) != 0 || !errors.As(err, &sk) || len(sk.Skips) != 1 || sk.Skips[0].Reason != "già cancellata" {
		t.Fatalf("ids %v err %v", ids, err)
	}
}

func albumFixture(v *env) {
	v.keepCopyFixture()
	o := v.f.photos["o"]
	o.Albums = []flickr.Album{{ID: "auto1", Title: "Auto caricamento"}, {ID: "s2", Title: "Sardegna"}, {ID: "s3", Title: "Mare"}}
	// Stats stay zero so decide still picks keep-copy; "s3" is already on the copy.
	v.f.photos["c"].Albums = []flickr.Album{{ID: "s3", Title: "Mare"}}
}

func TestExecuteKeepCopyAddsNonAutoAlbums(t *testing.T) {
	v := setup(t)
	albumFixture(v)
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.f.photos["c"].Albums; len(got) != 2 || got[1].ID != "s2" {
		t.Fatalf("copy albums %+v", got)
	}
	w := strings.Join(v.f.writes(), "|")
	if strings.Contains(w, "AddToAlbum auto1") || strings.Contains(w, "AddToAlbum s3") || !strings.Contains(w, "AddToAlbum s2c") {
		t.Fatalf("writes %s", w)
	}
	if strings.Index(w, "AddPerson") > strings.Index(w, "AddToAlbum") || strings.Index(w, "AddToAlbum") > strings.Index(w, "SetPerms c") {
		t.Fatalf("order %s", w)
	}
	var found bool
	for _, st := range a.Steps {
		if st.Op == "add_to_album" {
			found = true
			if string(st.After) != `{"album_id":"s2","title":"Sardegna"}` {
				t.Fatalf("after %s", st.After)
			}
		}
	}
	if !found {
		t.Fatal("no add_to_album step")
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if got := v.f.photos["c"].Albums; len(got) != 1 || got[0].ID != "s3" {
		t.Fatalf("after undo %+v", got)
	}
}

func TestUndoAddToAlbumIdempotent(t *testing.T) {
	v := setup(t)
	albumFixture(v)
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	v.f.photos["c"].Albums = []flickr.Album{{ID: "s3", Title: "Mare"}} // removed by hand
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	// execute itself removes the trashed original ("RemoveFromAlbum s2o"):
	// undo must not try to remove the copy from s2 again.
	if strings.Contains(strings.Join(v.f.writes(), "|"), "RemoveFromAlbum s2c") {
		t.Fatalf("must not remove: %v", v.f.writes())
	}
}

func (f *fake) AlbumIDsByTitle(_ context.Context, title string) ([]string, error) {
	if err := f.rec("AlbumIDsByTitle", title); err != nil {
		return nil, err
	}
	var ids []string
	for id, t := range f.sets {
		if strings.EqualFold(strings.TrimSpace(t), strings.TrimSpace(title)) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (f *fake) AlbumPhotoIDs(_ context.Context, albumID string) ([]string, error) {
	if err := f.rec("AlbumPhotoIDs", albumID); err != nil {
		return nil, err
	}
	var ids []string
	for id, p := range f.photos {
		for _, a := range p.Albums {
			if a.ID == albumID {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids, nil
}
