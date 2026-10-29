package execute

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
	"flickrsync/internal/local"
	"flickrsync/internal/store"
)

// dupCase: stesso titolo, "new" e' la modifica (md5 == file locale).
func (v *env) dupCase() decide.Case {
	return decide.Case{
		Event: local.Event{Kind: local.Rewritten, File: local.File{Path: v.tp,
			Name: local.Name{Title: base, Base: base}, ModTime: now.Add(-48 * time.Hour)}},
		Now:       now,
		Originals: []flickr.Snapshot{*v.f.photos["old"], *v.f.photos["new"]},
		DupCopyID: "new",
	}
}

func TestExecuteKeepCopySameTitleNoTitleChange(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "old", Title: base, Description: "mare", Privacy: public, Tags: []flickr.Tag{{Raw: "sardegna"}}})
	v.f.add(flickr.Snapshot{ID: "new", Title: base, Privacy: public})
	before := map[string]flickr.Snapshot{"old": cloneSnap(*v.f.photos["old"]), "new": cloneSnap(*v.f.photos["new"])}
	live := v.dupCase()
	c := caseFor(live)
	if c.Decision.Kind != decide.KeepCopyTrashOriginal {
		t.Fatalf("decisione %+v", c.Decision)
	}
	a, err := v.e.Execute(context.Background(), c, live)
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(v.f.writes(), "|")
	if strings.Contains(w, "Replace") {
		t.Fatalf("nessun replace atteso: %s", w)
	}
	for _, st := range a.Steps {
		if st.Op == "set_meta" && !strings.Contains(string(st.After), `"Title":"`+base+`"`) {
			t.Fatalf("titolo cambiato: %s", st.After)
		}
	}
	if n := v.f.photos["new"]; n.Title != base || n.Description != "mare" || !has(tagRaws(n), "sardegna") {
		t.Fatalf("copia %+v", n)
	}
	if o := v.f.photos["old"]; o.Privacy != private || !has(tagRaws(o), "flickrsync:trash=2026-10-28") {
		t.Fatalf("originale %+v", o)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	for id, b := range before {
		if !reflect.DeepEqual(cloneSnap(*v.f.photos[id]), b) {
			t.Fatalf("undo %s\n got %+v\nwant %+v", id, *v.f.photos[id], b)
		}
	}
}

func TestExecuteKeepCopySameTitleSetMetaOnlyDescription(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "old", Title: base, Description: "mare"})
	v.f.add(flickr.Snapshot{ID: "new", Title: base})
	live := v.dupCase()
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err != nil {
		t.Fatal(err)
	}
	for _, c := range v.f.calls {
		if strings.HasPrefix(c, "SetMeta") && c != "SetMeta new "+base+"|mare" {
			t.Fatalf("setMeta %q", c)
		}
	}
}

func TestExecuteReplaceTrashCopySameTitle(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "old", Title: base, Privacy: public, Stats: flickr.Stats{Views: 4}})
	v.f.add(flickr.Snapshot{ID: "new", Title: base, Privacy: public,
		Albums: []flickr.Album{{ID: "s9", Title: "Palestra"}, {ID: "auto1", Title: "Auto caricamento"}}})
	v.f.files["old"] = []byte("CAMERA")
	live := v.dupCase()
	c := caseFor(live)
	if c.Decision.Kind != decide.ReplaceOriginalTrashCopy || c.Decision.ReplaceTarget != "old" {
		t.Fatalf("decisione %+v", c.Decision)
	}
	a, err := v.e.Execute(context.Background(), c, live)
	if err != nil {
		t.Fatal(err)
	}
	if string(v.f.files["old"]) != "NEW" {
		t.Fatalf("file old %q", v.f.files["old"])
	}
	if !has(tagRaws(v.f.photos["new"]), "flickrsync:trash=2026-10-28") {
		t.Fatalf("copia non cestinata %+v", v.f.photos["new"])
	}
	// album non automatici della foto cestinata copiati su quella tenuta
	if al := v.f.photos["old"].Albums; len(al) != 1 || al[0].ID != "s9" {
		t.Fatalf("album %+v", al)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if string(v.f.files["old"]) != "CAMERA" || len(v.f.photos["old"].Albums) != 0 || len(v.f.photos["new"].Tags) != 0 {
		t.Fatalf("undo: %q %+v %+v", v.f.files["old"], v.f.photos["old"], v.f.photos["new"])
	}
}

func TestManualDecisionSameTitle(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "old", Title: base, Stats: flickr.Stats{Views: 4}})
	v.f.add(flickr.Snapshot{ID: "new", Title: base, Stats: flickr.Stats{Faves: 1}})
	live := v.dupCase()
	d, err := ManualDecision(live, "keep-copy")
	if err != nil || d.Kind != decide.KeepCopyTrashOriginal || !reflect.DeepEqual(d.Keep, []string{"new"}) ||
		!reflect.DeepEqual(d.Trash, []string{"old"}) || d.CopyMetaFrom != "old" {
		t.Fatalf("keep-copy %+v %v", d, err)
	}
	d, err = ManualDecision(live, "replace-original")
	if err != nil || d.Kind != decide.ReplaceOriginalTrashCopy || d.ReplaceTarget != "old" ||
		!reflect.DeepEqual(d.Trash, []string{"new"}) {
		t.Fatalf("replace-original %+v %v", d, err)
	}
	live.DupCopyID = ""
	if _, err := ManualDecision(live, "keep-copy"); err == nil {
		t.Fatal("senza md5 deve restare ambiguo")
	}
}

func TestKeepCopyCopiesAlbumsOfLowerCopies(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base})
	v.f.add(flickr.Snapshot{ID: "c1", Title: base + "~1", Albums: []flickr.Album{{ID: "s7", Title: "Gite"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2"})
	live := v.copyCase("o", "c")
	live.Copies[1] = []flickr.Snapshot{*v.f.photos["c1"]}
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err != nil {
		t.Fatal(err)
	}
	if al := v.f.photos["c"].Albums; len(al) != 1 || al[0].ID != "s7" {
		t.Fatalf("album %+v", al)
	}
}

func TestPurgeRefusesPhotoInAlbum(t *testing.T) {
	v := setup(t)
	old := "flickrsync:trash=2026-10-01"
	v.f.add(flickr.Snapshot{ID: "p1", Tags: []flickr.Tag{{Raw: old}},
		Albums: []flickr.Album{{ID: "s1", Title: "Sardegna"}}, Stats: flickr.Stats{Albums: 1}})
	v.f.add(flickr.Snapshot{ID: "p2", Tags: []flickr.Tag{{Raw: old}},
		Albums: []flickr.Album{{ID: "auto1", Title: "Auto caricamento"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: "x", Status: "done",
		Steps: []store.Step{{Op: "trash", PhotoID: "p1", Done: true}, {Op: "trash", PhotoID: "p2", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	ids, err := v.e.Purge(context.Background(), 7*24*time.Hour, false)
	var sk *SkippedError
	if !errors.As(err, &sk) || len(sk.Skips) != 1 || sk.Skips[0].PhotoID != "p1" || sk.Skips[0].Reason != "ancora in un album" {
		t.Fatalf("err %v", err)
	}
	if !reflect.DeepEqual(ids, []string{"p2"}) {
		t.Fatalf("ids %v", ids)
	}
}
