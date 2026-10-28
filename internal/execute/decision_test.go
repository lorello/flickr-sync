package execute

import (
	"context"
	"errors"
	"strings"
	"testing"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
)

// row4Fixture: originale e copia entrambi con statistiche -> Ask (riga 4).
func (v *env) row4Fixture() decide.Case {
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Description: "mare", Privacy: public, Stats: flickr.Stats{Views: 12, Faves: 1}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: private, Stats: flickr.Stats{Views: 3}})
	v.f.files["o"] = []byte("OLD")
	return v.copyCase("o", "c")
}

func TestManualDecisionKeepCopy(t *testing.T) {
	v := setup(t)
	live := v.row4Fixture()
	if d := decide.Decide(live); d.Kind != decide.Ask || d.Row != 4 {
		t.Fatalf("fixture %+v", d)
	}
	d, err := ManualDecision(live, "keep-copy")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != decide.KeepCopyTrashOriginal || d.CopyMetaFrom != "o" || !sameSet(d.Keep, []string{"c"}) || !sameSet(d.Trash, []string{"o"}) || d.Row != 4 {
		t.Fatalf("%+v", d)
	}
	d, err = ManualDecision(live, "replace-original")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != decide.ReplaceOriginalTrashCopy || d.ReplaceTarget != "o" || !sameSet(d.Keep, []string{"o"}) || !sameSet(d.Trash, []string{"c"}) {
		t.Fatalf("%+v", d)
	}
	if _, err := ManualDecision(live, "boh"); err == nil {
		t.Fatal("scelta sconosciuta accettata")
	}
}

func TestManualDecisionReplaceOriginalWithoutCopy(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Stats: flickr.Stats{Views: 1}})
	live := v.copyCase("o", "")
	d, err := ManualDecision(live, "replace-original")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != decide.ReplaceOriginal || d.ReplaceTarget != "o" || len(d.Trash) != 0 {
		t.Fatalf("%+v", d)
	}
	if _, err := ManualDecision(live, "keep-copy"); err == nil {
		t.Fatal("keep-copy senza copia su Flickr accettato")
	}
}

func TestManualDecisionAmbiguousRefused(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base})
	v.f.add(flickr.Snapshot{ID: "o2", Title: base})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2"})
	live := v.copyCase("o", "c")
	live.Originals = append(live.Originals, *v.f.photos["o2"])
	for _, ch := range []string{"keep-copy", "replace-original"} {
		if _, err := ManualDecision(live, ch); err == nil {
			t.Errorf("%s: originale ambiguo accettato", ch)
		}
	}
}

func TestManualDecisionIgnoresTrashedPhotos(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base})
	v.f.add(flickr.Snapshot{ID: "old", Title: base, Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-01-01"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2"})
	live := v.copyCase("o", "c")
	live.Originals = append(live.Originals, *v.f.photos["old"])
	d, err := ManualDecision(live, "keep-copy")
	if err != nil {
		t.Fatal(err)
	}
	if !sameSet(d.Trash, []string{"o"}) {
		t.Fatalf("%+v", d)
	}
}

func TestExecuteDecisionTrashesDespiteStats(t *testing.T) {
	v := setup(t)
	live := v.row4Fixture()
	c := caseFor(live)
	c.Status = "ask"
	d, _ := ManualDecision(live, "keep-copy")
	a, err := v.e.ExecuteDecision(context.Background(), c, live, d)
	if err != nil {
		t.Fatal(err)
	}
	o, cp := v.f.photos["o"], v.f.photos["c"]
	if o.Privacy != private || !has(tagRaws(o), "flickrsync:trash=2026-10-28") {
		t.Fatalf("orig %+v", o)
	}
	if cp.Privacy != public || cp.Description != "mare" {
		t.Fatalf("copy %+v", cp)
	}
	got := v.caseRec(t)
	if a.Status != "done" || got.Status != "done" || got.ActionID != a.ID || got.Decision.Kind != decide.KeepCopyTrashOriginal {
		t.Fatalf("action %+v case %+v", a, got)
	}
	if len(v.r.got) != 1 {
		t.Fatalf("reporter %v", v.r.got)
	}
	// undo rimette tutto
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if v.f.photos["o"].Privacy != public || v.f.photos["c"].Privacy != private {
		t.Fatalf("undo: %+v %+v", v.f.photos["o"], v.f.photos["c"])
	}
}

func TestExecuteDecisionReplaceOriginalTrashCopy(t *testing.T) {
	v := setup(t)
	live := v.row4Fixture()
	c := caseFor(live)
	d, _ := ManualDecision(live, "replace-original")
	a, err := v.e.ExecuteDecision(context.Background(), c, live, d)
	if err != nil {
		t.Fatal(err)
	}
	if string(v.f.files["o"]) != "NEW" || len(v.f.replaced) != 1 {
		t.Fatalf("replace: %q", v.f.files["o"])
	}
	if !has(tagRaws(v.f.photos["c"]), "flickrsync:trash=2026-10-28") {
		t.Fatalf("copy not trashed: %+v", v.f.photos["c"])
	}
	if a.Steps[0].Op != "replace" {
		t.Fatalf("steps %+v", a.Steps)
	}
}

func TestExecuteDecisionLocalNewerCopy(t *testing.T) {
	// Ask "copia ~N locale mai arrivata": il file locale e' ~3, su Flickr c'e'
	// solo ~2. replace-original usa il file locale e cestina la ~2.
	v := setup(t)
	live := v.row4Fixture()
	live.Event.File.Name.Copy = 3
	live.Event.File.Name.Title = base + "~3"
	c := caseFor(live)
	d, _ := ManualDecision(live, "replace-original")
	if _, err := v.e.ExecuteDecision(context.Background(), c, live, d); err != nil {
		t.Fatal(err)
	}
	if string(v.f.files["o"]) != "NEW" || !has(tagRaws(v.f.photos["c"]), "flickrsync:trash=2026-10-28") {
		t.Fatalf("o=%q c=%+v", v.f.files["o"], v.f.photos["c"])
	}
}

func TestExecuteDecisionNeverWidensGuarded(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 1}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: private, Stats: flickr.Stats{Views: 1},
		Tags: []flickr.Tag{{Raw: "guard:hidden"}}})
	live := v.copyCase("o", "c")
	c := caseFor(live)
	d, err := ManualDecision(live, "keep-copy")
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.e.ExecuteDecision(context.Background(), c, live, d)
	if !errors.Is(err, ErrNeedsDecision) {
		t.Fatalf("err %v", err)
	}
	if w := v.f.writes(); len(w) != 0 {
		t.Fatalf("writes %v", w)
	}
	if v.caseRec(t).Status != "ask" {
		t.Fatalf("case %+v", v.caseRec(t))
	}
}

func TestExecuteDecisionRejectsUnknownPhoto(t *testing.T) {
	v := setup(t)
	live := v.row4Fixture()
	c := caseFor(live)
	d := decide.Decision{Kind: decide.KeepCopyTrashOriginal, Keep: []string{"zzz"}, Trash: []string{"o"}, CopyMetaFrom: "o"}
	_, err := v.e.ExecuteDecision(context.Background(), c, live, d)
	if err == nil || !strings.Contains(err.Error(), "zzz") {
		t.Fatalf("err %v", err)
	}
	if w := v.f.writes(); len(w) != 0 {
		t.Fatalf("writes %v", w)
	}
	_, err = v.e.ExecuteDecision(context.Background(), c, live, decide.Decision{Kind: decide.Ask})
	if err == nil {
		t.Fatal("Ask eseguito")
	}
}
