package execute

import (
	"context"
	"errors"
	"strings"
	"testing"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

// albumIDs: album della foto escluso l'album cestino (testato a parte).
func albumIDs(s *flickr.Snapshot) []string {
	var ids []string
	for _, a := range s.Albums {
		if a.Title != flickr.TrashAlbumTitle {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func allAlbumIDs(s *flickr.Snapshot) []string {
	var ids []string
	for _, a := range s.Albums {
		ids = append(ids, a.ID)
	}
	return ids
}

func stepsOf(a store.Action, op string) []store.Step {
	var out []store.Step
	for _, st := range a.Steps {
		if st.Op == op {
			out = append(out, st)
		}
	}
	return out
}

// keep-copy: the trashed original leaves the non-auto album the copy joined;
// the auto album is left alone; undo puts everything back.
func TestKeepCopyRemovesTrashedFromAlbums(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public,
		Albums: []flickr.Album{{ID: "auto1", Title: "Auto caricamento"}, {ID: "A", Title: "the joy of dressing"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: public})
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	if got := albumIDs(v.f.photos["c"]); len(got) != 1 || got[0] != "A" {
		t.Fatalf("copy albums %v", got)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 1 || got[0] != "auto1" {
		t.Fatalf("orig albums %v", got)
	}
	w := strings.Join(v.f.writes(), "|")
	add, rem, tr := strings.Index(w, "AddToAlbum Ac"), strings.Index(w, "RemoveFromAlbum Ao"), strings.Index(w, "AddTags o")
	if add < 0 || rem < 0 || tr < 0 || !(add < rem && rem < tr) || strings.Contains(w, "auto1") {
		t.Fatalf("writes %s", w)
	}
	rs := stepsOf(a, "remove_from_album")
	if len(rs) != 1 || rs[0].PhotoID != "o" || !rs[0].Done || string(rs[0].Before) != `{"album_id":"A","title":"the joy of dressing"}` {
		t.Fatalf("steps %+v", a.Steps)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 2 || !has(got, "A") || !has(got, "auto1") {
		t.Fatalf("orig albums after undo %v", got)
	}
	if got := albumIDs(v.f.photos["c"]); len(got) != 0 {
		t.Fatalf("copy albums after undo %v", got)
	}
}

// Album where the kept photo already was: the trashed one leaves it too.
func TestKeepCopyRemovesFromAlbumAlreadyShared(t *testing.T) {
	v := setup(t)
	albumFixture(v) // o: auto1, s2, s3; c: s3
	live := v.copyCase("o", "c")
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err != nil {
		t.Fatal(err)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 1 || got[0] != "auto1" {
		t.Fatalf("orig albums %v", got)
	}
}

// row 3: the trashed copy leaves album B, which the original joins.
func TestReplaceTrashCopyRemovesCopyFromAlbums(t *testing.T) {
	v := setup(t)
	live, c := row3Fixture(v)
	v.f.photos["c"].Albums = []flickr.Album{{ID: "B", Title: "Gite"}}
	live.Copies[2] = []flickr.Snapshot{*v.f.photos["c"]}
	a, err := v.e.Execute(context.Background(), c, live)
	if err != nil {
		t.Fatal(err)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 1 || got[0] != "B" {
		t.Fatalf("orig albums %v", got)
	}
	if got := albumIDs(v.f.photos["c"]); len(got) != 0 {
		t.Fatalf("copy albums %v", got)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if got := albumIDs(v.f.photos["c"]); len(got) != 1 || got[0] != "B" {
		t.Fatalf("copy albums after undo %v", got)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 0 {
		t.Fatalf("orig albums after undo %v", got)
	}
}

// AddToAlbum failed: the kept photo is not in the album, so the trashed one
// must not leave it (and nothing is trashed).
func TestNoRemovalWhenKeptNotMember(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Albums: []flickr.Album{{ID: "A", Title: "Mare"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: public})
	v.f.fail["AddToAlbum"] = errors.New("boom")
	live := v.copyCase("o", "c")
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err == nil {
		t.Fatal("want error")
	}
	w := strings.Join(v.f.writes(), "|")
	if strings.Contains(w, "RemoveFromAlbum") || strings.Contains(w, "AddTags o") {
		t.Fatalf("writes %s", w)
	}
}

func TestAlbumRemovalsRule(t *testing.T) {
	isAuto := func(t string) bool { return t == "Auto caricamento" }
	trashed := flickr.Snapshot{ID: "o", Albums: []flickr.Album{{ID: "auto1", Title: "Auto caricamento"}, {ID: "A"}, {ID: "B"}}}
	kept := flickr.Snapshot{ID: "c", Albums: []flickr.Album{{ID: "auto1", Title: "Auto caricamento"}, {ID: "B"}}}
	got := albumRemovals(trashed, kept, isAuto)
	if len(got) != 1 || got[0].ID != "B" {
		t.Fatalf("removals %+v", got)
	}
}

// ---- albums-cleanup (backfill) ----

// cleanupFixture: action a0001 already done before the change: o trashed,
// c kept and added to A, but o is still in A (and in an auto album).
func cleanupFixture(t *testing.T, v *env) {
	t.Helper()
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-28"}},
		Albums: []flickr.Album{{ID: "auto1", Title: "Auto caricamento"}, {ID: "A", Title: "the joy of dressing"}, {ID: "Z", Title: "solo orig"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Albums: []flickr.Album{{ID: "A", Title: "the joy of dressing"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: base, Status: "done", At: now,
		Steps: []store.Step{{Op: "add_to_album", PhotoID: "c", Done: true}, {Op: "trash", PhotoID: "o", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	// an undone action must be ignored
	v.f.add(flickr.Snapshot{ID: "u", Title: "U", Albums: []flickr.Album{{ID: "A", Title: "the joy of dressing"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0002", CaseID: "other", Status: "undone", At: now,
		Steps: []store.Step{{Op: "trash", PhotoID: "u", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []store.CaseRec{
		{ID: base, Base: base, Status: "done", ActionID: "a0001", Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal,
			Keep: []string{"c"}, Trash: []string{"o"}, CopyMetaFrom: "o"}},
		{ID: "other", Base: "other", Status: "undone", ActionID: "a0002", Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal,
			Keep: []string{"c"}, Trash: []string{"u"}}},
	} {
		if err := v.s.PutCase(c); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAlbumsCleanupDryRunListsOnly(t *testing.T) {
	v := setup(t)
	cleanupFixture(t, v)
	res, err := v.e.AlbumsCleanup(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removals) != 1 {
		t.Fatalf("removals %+v", res.Removals)
	}
	r := res.Removals[0]
	if r.ActionID != "a0001" || r.CaseID != base || r.PhotoID != "o" || r.KeptID != "c" || r.Album.ID != "A" || r.Album.Title != "the joy of dressing" {
		t.Fatalf("removal %+v", r)
	}
	if len(res.Actions) != 0 || len(v.f.writes()) != 0 {
		t.Fatalf("writes %v actions %v", v.f.writes(), res.Actions)
	}
	if acts, _ := v.s.Actions(); len(acts) != 2 {
		t.Fatalf("actions %d", len(acts))
	}
}

func TestAlbumsCleanupYesRecordsUndoableAction(t *testing.T) {
	v := setup(t)
	cleanupFixture(t, v)
	res, err := v.e.AlbumsCleanup(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Actions) != 1 {
		t.Fatalf("actions %+v", res.Actions)
	}
	a := res.Actions[0]
	if a.ID != "a0003" || a.CaseID != base || a.Status != "done" || a.Kind != store.KindAlbumsCleanup ||
		len(a.Steps) != 2 || a.Steps[0].Op != "remove_from_album" || !a.Steps[0].Done || a.Steps[0].PhotoID != "o" ||
		a.Steps[1].Op != "add_to_trash_album" {
		t.Fatalf("action %+v", a)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 2 || !has(got, "auto1") || !has(got, "Z") {
		t.Fatalf("orig albums %v", got)
	}
	if got := albumIDs(v.f.photos["u"]); len(got) != 1 {
		t.Fatalf("undone action touched: %v", got)
	}
	if c := v.caseRec(t); c.Status != "done" || c.ActionID != "a0001" {
		t.Fatalf("case %+v", c)
	}
	if len(v.r.got) != 1 || v.r.got[0].ID != "a0003" {
		t.Fatalf("reporter %+v", v.r.got)
	}
	// rerun: nothing left
	res, err = v.e.AlbumsCleanup(context.Background(), true)
	if err != nil || len(res.Removals) != 0 || len(res.Actions) != 0 {
		t.Fatalf("rerun %+v %v", res, err)
	}
	// the original action can't be undone before the cleanup one
	if _, err := v.e.Undo(context.Background(), "a0001"); err == nil || !strings.Contains(err.Error(), "a0003") {
		t.Fatalf("undo order: %v", err)
	}
	u, err := v.e.Undo(context.Background(), "a0003")
	if err != nil || u.Status != "undone" {
		t.Fatalf("undo %+v %v", u, err)
	}
	if got := albumIDs(v.f.photos["o"]); !has(got, "A") {
		t.Fatalf("orig albums after undo %v", got)
	}
	if c := v.caseRec(t); c.Status != "done" || c.ActionID != "a0001" {
		t.Fatalf("case after undo %+v", c)
	}
}

func TestAlbumsCleanupReplaceTrashCopyUsesReplaceTarget(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Albums: []flickr.Album{{ID: "B", Title: "Gite"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-28"}},
		Albums: []flickr.Album{{ID: "B", Title: "Gite"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: base, Status: "done", At: now,
		Steps: []store.Step{{Op: "replace", PhotoID: "o", Done: true}, {Op: "trash", PhotoID: "c", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := v.s.PutCase(store.CaseRec{ID: base, Base: base, Status: "done", ActionID: "a0001",
		Decision: decide.Decision{Kind: decide.ReplaceOriginalTrashCopy, ReplaceTarget: "o", Keep: []string{"o"}, Trash: []string{"c"}}}); err != nil {
		t.Fatal(err)
	}
	res, err := v.e.AlbumsCleanup(context.Background(), true)
	if err != nil || len(res.Actions) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := albumIDs(v.f.photos["c"]); len(got) != 0 {
		t.Fatalf("copy albums %v", got)
	}
	if got := albumIDs(v.f.photos["o"]); len(got) != 1 {
		t.Fatalf("orig albums %v", got)
	}
}
