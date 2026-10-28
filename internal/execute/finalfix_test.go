package execute

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

// ---- final review fixes ----

// I2: il caso messo in ask all'esecuzione porta le statistiche aggiornate.
func TestExecuteAskStoresFreshLive(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	c := caseFor(live)
	c.Live = &live
	v.f.photos["c"].Stats.Faves = 1
	v.f.photos["o"].Stats.Comments = 1
	if _, err := v.e.Execute(context.Background(), c, live); !errors.Is(err, ErrNeedsDecision) {
		t.Fatalf("err %v", err)
	}
	got := v.caseRec(t)
	if got.Live == nil || got.Live.Copies[2][0].Stats.Faves != 1 || got.Live.Originals[0].Stats.Comments != 1 {
		t.Fatalf("live vecchio: %+v", got.Live)
	}
}

// I2: anche nel percorso finish (ask a meta' azione, done) Live e' quello fresco.
func TestExecuteFinishStoresFreshLive(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	stale := live
	stale.Originals = []flickr.Snapshot{{ID: "o", Title: base, Description: "vecchia"}}
	c := caseFor(live)
	c.Live = &stale
	if _, err := v.e.Execute(context.Background(), c, live); err != nil {
		t.Fatal(err)
	}
	got := v.caseRec(t)
	if got.Live == nil || got.Live.Originals[0].Description != "mare" {
		t.Fatalf("live %+v", got.Live)
	}
}

// I3: cestino e undo ripassano perm_comment/perm_addmeta della foto.
func TestTrashAndUndoPreservePerms(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, PermComment: 1, PermAddMeta: 0})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: private, PermComment: 0, PermAddMeta: 1})
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	var sp []string
	for _, w := range v.f.writes() {
		if strings.HasPrefix(w, "SetPerms") {
			sp = append(sp, w)
		}
	}
	want := []string{
		"SetPerms c {true false false} 0/1",  // copia prende la privacy dell'originale
		"SetPerms o {false false false} 1/0", // cestino
		"SetPerms o {true false false} 1/0",  // undo cestino
		"SetPerms c {false false false} 0/1", // undo privacy copia
	}
	if !reflect.DeepEqual(sp, want) {
		t.Fatalf("setPerms\n got %q\nwant %q", sp, want)
	}
	if o, c := v.f.photos["o"], v.f.photos["c"]; o.PermComment != 1 || o.PermAddMeta != 0 || c.PermComment != 0 || c.PermAddMeta != 1 {
		t.Fatalf("permessi cambiati %+v %+v", o, c)
	}
	logged, _ := v.s.Action(a.ID)
	for _, st := range logged.Steps {
		if st.Op == "trash" || st.Op == "set_perms" {
			if !strings.Contains(string(st.Before), `"PermComment"`) {
				t.Fatalf("Before senza permessi: %s", st.Before)
			}
		}
	}
}

// I3: Before vecchio (solo Privacy) resta leggibile; permessi correnti usati.
func TestUndoOldPrivacyOnlyBefore(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "p", Privacy: private, PermComment: 2, PermAddMeta: 1,
		Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-28"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: "x", Status: "done", Steps: []store.Step{
		{Op: "trash", PhotoID: "p", Before: json.RawMessage(`{"Public":true,"Friend":false,"Family":false}`),
			After: json.RawMessage(`"flickrsync:trash=2026-10-28"`), Done: true}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.e.Undo(context.Background(), "a0001"); err != nil {
		t.Fatal(err)
	}
	if !has(v.f.writes(), "SetPerms p {true false false} 2/1") {
		t.Fatalf("writes %v", v.f.writes())
	}
}

// M5: Motion Photo riconosciuta dal tag del motion-scanner o dalla descrizione.
func TestMotionNoteDetection(t *testing.T) {
	for name, s := range map[string]flickr.Snapshot{
		"tag":  {Tags: []flickr.Tag{{Raw: "FlickrMP:Status=done"}}},
		"desc": {Description: "Foto al mare.\n\nThis is a Motion Photo: video at https://example/x"},
	} {
		t.Run(name, func(t *testing.T) {
			v := setup(t)
			s.ID, s.Title, s.Privacy, s.Stats = "o", base, public, flickr.Stats{Views: 5}
			v.f.add(s)
			v.f.files["o"] = []byte("OLD")
			live := v.rewrittenCase("o")
			a, err := v.e.Execute(context.Background(), caseFor(live), live)
			if err != nil || !a.MotionNote {
				t.Fatalf("%+v %v", a, err)
			}
		})
	}
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 5},
		Tags: []flickr.Tag{{Raw: "flickrmp:status=done", Author: "altro@N01"}}})
	v.f.files["o"] = []byte("OLD")
	live := v.rewrittenCase("o")
	if a, _ := v.e.Execute(context.Background(), caseFor(live), live); a.MotionNote {
		t.Fatal("tag di un altro utente preso per motion-scanner")
	}
}

// M6: un'azione interrotta e poi in ask lo dice nel motivo, col comando di undo.
func TestAskAfterPartialMentionsUndo(t *testing.T) {
	v := setup(t)
	v.keepCopyFixture()
	live := v.copyCase("o", "c")
	v.f.onSnapshot = func(id string, n int, s *flickr.Snapshot) {
		if id == "o" && n == 2 {
			s.Stats.Faves = 1
		}
	}
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if !errors.Is(err, ErrNeedsDecision) || a.Status != "partial" {
		t.Fatalf("%+v %v", a, err)
	}
	got := v.caseRec(t)
	if got.Status != "ask" || !strings.Contains(got.Decision.Reason, "azione "+a.ID+" interrotta") ||
		!strings.Contains(got.Decision.Reason, "`flickr-sync undo "+a.ID+"`") {
		t.Fatalf("motivo %q", got.Decision.Reason)
	}
}

// M7: una copia caricata dopo lo scan cambia la decisione: ask, nessuna scrittura.
func TestExecuteSeesCopyUploadedAfterScan(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 7}})
	v.f.files["o"] = []byte("OLD")
	live := v.copyCase("o", "")
	c := caseFor(live)
	if c.Decision.Kind != decide.ReplaceOriginal || c.Decision.Row != 5 {
		t.Fatalf("fixture %+v", c.Decision)
	}
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: public}) // caricata dopo lo scan
	_, err := v.e.Execute(context.Background(), c, live)
	if !errors.Is(err, ErrNeedsDecision) || len(v.f.writes()) != 0 {
		t.Fatalf("err %v writes %v", err, v.f.writes())
	}
	got := v.caseRec(t)
	if got.Status != "ask" || got.Decision.Row != 3 || got.Live == nil || len(got.Live.Copies[2]) != 1 {
		t.Fatalf("%+v", got)
	}
}

// M7: anche ExecuteDecision vede le foto arrivate dopo la lettura del caso.
func TestExecuteDecisionSeesNewPhotos(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Privacy: public, Stats: flickr.Stats{Views: 7}})
	v.f.files["o"] = []byte("OLD")
	live := v.copyCase("o", "")
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2", Privacy: public})
	d := decide.Decision{Kind: decide.ReplaceOriginalTrashCopy, ReplaceTarget: "o", Keep: []string{"o"}, Trash: []string{"c"}}
	if _, err := v.e.ExecuteDecision(context.Background(), caseFor(live), live, d); err != nil {
		t.Fatal(err)
	}
	if !has(tagRaws(v.f.photos["c"]), "flickrsync:trash=2026-10-28") {
		t.Fatalf("copia %+v", v.f.photos["c"])
	}
}

func trashAction(id, caseID, photo, status string) store.Action {
	return store.Action{ID: id, CaseID: caseID, Status: status, Steps: []store.Step{{Op: "trash", PhotoID: photo,
		Before: json.RawMessage(`{"Public":true}`), After: json.RawMessage(`"flickrsync:trash=2026-10-28"`), Done: true}}}
}

// M9: undo solo dell'azione piu' recente non annullata del caso.
func TestUndoRefusesOutOfOrder(t *testing.T) {
	v := setup(t)
	for _, p := range []string{"p1", "p2"} {
		v.f.add(flickr.Snapshot{ID: p, Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-28"}}})
	}
	for _, a := range []store.Action{trashAction("a0001", base, "p1", "done"), trashAction("a0002", "altro", "p9", "done"),
		trashAction("a0003", base, "p2", "done")} {
		if err := v.s.AppendAction(a); err != nil {
			t.Fatal(err)
		}
	}
	_, err := v.e.Undo(context.Background(), "a0001")
	if err == nil || !strings.Contains(err.Error(), "annullare prima l'azione più recente a0003") || len(v.f.writes()) != 0 {
		t.Fatalf("err %v writes %v", err, v.f.writes())
	}
	if a, _ := v.s.Action("a0001"); a.Status != "done" {
		t.Fatalf("azione toccata %+v", a)
	}
	if _, err := v.e.Undo(context.Background(), "a0003"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.e.Undo(context.Background(), "a0001"); err != nil {
		t.Fatal(err)
	}
	if !v.f.photos["p1"].Privacy.Public || !v.f.photos["p2"].Privacy.Public {
		t.Fatalf("%+v %+v", v.f.photos["p1"], v.f.photos["p2"])
	}
}

// M10: purge salta le foto cestinate tornate visibili.
func TestPurgeSkipsVisibleAgain(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "p1", Privacy: flickr.Privacy{Family: true}, Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-01"}}})
	v.f.add(flickr.Snapshot{ID: "p2", Tags: []flickr.Tag{{Raw: "flickrsync:trash=2026-10-01"}}})
	if err := v.s.AppendAction(store.Action{ID: "a0001", CaseID: "x", Status: "done", Steps: []store.Step{
		{Op: "trash", PhotoID: "p1", Done: true}, {Op: "trash", PhotoID: "p2", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	ids, err := v.e.Purge(context.Background(), 7*24*time.Hour, false)
	var sk *SkippedError
	if !reflect.DeepEqual(ids, []string{"p2"}) || !errors.As(err, &sk) || len(sk.Skips) != 1 ||
		sk.Skips[0].PhotoID != "p1" || sk.Skips[0].Reason != "di nuovo visibile" {
		t.Fatalf("ids %v err %v", ids, err)
	}
}
