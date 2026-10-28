package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/local"
	"flickrsync/internal/store"
)

// ---- final review fixes ----

// I1: dopo undo + nuova modifica il caso resta ask a ogni valutazione
// (nuovi eventi, scan --backlog) finche' l'utente non fa retry o decide.
func TestAfterUndoStaysAsk(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "auto")
	h.mustRun("scan")
	h.mustRun("undo", "a0001")
	h.f.resetWrites()
	h.f.add(fphoto{ID: "300", Title: base + "~3", Public: true})
	h.file(base+"~3.jpg", []byte("copy3"), t0.Add(-30*time.Hour))
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "ask" || !c.AfterUndo {
		t.Fatalf("dopo la prima modifica: %+v", c)
	}
	h.f.add(fphoto{ID: "400", Title: base + "~4", Public: true})
	h.file(base+"~4.jpg", []byte("copy4"), t0.Add(-30*time.Hour))
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "ask" || !c.AfterUndo || c.Live.Event.File.Name.Copy != 4 {
		t.Fatalf("seconda modifica: %+v", c)
	}
	h.mustRun("scan", "--backlog")
	if c := h.caseRec(base); c.Status != "ask" || !c.AfterUndo {
		t.Fatalf("scan --backlog: %+v", c)
	}
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("scritture in auto dopo undo: %v", w)
	}
	out := h.mustRun("retry", base)
	if c := h.caseRec(base); c.AfterUndo || c.Status == "ask" {
		t.Fatalf("retry non sblocca: %q %+v", out, c)
	}
}

// I1: decide azzera AfterUndo.
func TestAfterUndoClearedByDecide(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "auto")
	h.mustRun("scan")
	h.mustRun("undo", "a0001")
	h.f.add(fphoto{ID: "300", Title: base + "~3", Public: true})
	h.file(base+"~3.jpg", []byte("copy3"), t0.Add(-30*time.Hour))
	h.mustRun("scan")
	h.mustRun("decide", base, "skip")
	if c := h.caseRec(base); c.AfterUndo || c.Status != "skipped" {
		t.Fatalf("%+v", c)
	}
}

// I4a: copia senza originale su Flickr: nessuno Snapshot (riga 6 basta la presenza).
func TestScanNoSnapshotWithoutOriginal(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	out := h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" || c.Decision.Row != 6 {
		t.Fatalf("%q %+v", out, c)
	}
	if n := h.f.callCount("flickr.photos.getInfo"); n != 0 {
		t.Fatalf("getInfo chiamato %d volte", n)
	}
	if !strings.Contains(out, "copia~2=200 (non letta)") {
		t.Fatalf("%q", out)
	}
}

// I4c: scan --limit N tratta al massimo N foto con eventi; le altre restano
// fuori da files.json e si ripresentano allo scan dopo.
func TestScanLimitDefersEvents(t *testing.T) {
	h := newHarness(t)
	names := []string{"PXL_20260913_100000000", "PXL_20260913_110000000", "PXL_20260913_120000000"}
	for _, n := range names {
		h.file(n+"~2.jpg", []byte("c"), t0.Add(-time.Hour))
	}
	out := h.mustRun("scan", "--limit", "2")
	if cs, _ := h.store().Cases(); len(cs) != 2 {
		t.Fatalf("casi %d: %q", len(cs), out)
	}
	if !strings.Contains(out, "1 rimandati") {
		t.Fatalf("%q", out)
	}
	files, _ := h.store().Files()
	if _, ok := files[filepath.Join(h.source, "Camera", names[2]+"~2.jpg")]; ok {
		t.Fatal("stato del file rimandato salvato")
	}
	h.mustRun("scan", "--limit", "2")
	if c := h.caseRec(names[2]); c.Status != statusNothingYet {
		t.Fatalf("%+v", c)
	}
	if code, _, _ := h.run("scan", "--limit", "0"); code == 0 {
		t.Fatal("--limit 0 accettato")
	}
}

// M6: azione interrotta poi ask: il blocco DOING resta aperto, motivo e show
// citano l'azione e il comando di undo.
func TestPartialThenAskKeepsDoingBlock(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	h.f.failMeth = map[string]bool{"flickr.photos.setPerms": true}
	if code, _, _ := h.run("approve", base); code == 0 {
		t.Fatal("approve con setPerms rotto riuscito")
	}
	if c := h.caseRec(base); c.Status != "partial" {
		t.Fatalf("%+v", c)
	}
	h.f.failMeth = nil
	h.f.add(fphoto{ID: "300", Title: base + "~3", Public: true})
	h.file(base+"~3.jpg", []byte("copy3"), t0.Add(-30*time.Hour))
	h.mustRun("scan")
	c := h.caseRec(base)
	if c.Status != "ask" || !strings.Contains(c.Decision.Reason, "`flickr-sync undo a0001`") {
		t.Fatalf("%+v", c)
	}
	j := h.journalToday()
	if !strings.Contains(j, "- DOING flickr-sync: azione interrotta a metà") || strings.Contains(j, "- TODO flickr-sync: decidere") ||
		strings.Contains(j, "- DONE flickr-sync: azione interrotta") {
		t.Fatalf("journal %q", j)
	}
	if show := h.mustRun("show", base); !strings.Contains(show, "azione: a0001 (partial)") || !strings.Contains(show, "`flickr-sync undo a0001`") {
		t.Fatalf("show %q", show)
	}
	h.mustRun("undo", "a0001")
	if j := h.journalToday(); !strings.Contains(j, "- DONE flickr-sync: azione interrotta a metà") {
		t.Fatalf("journal dopo undo %q", j)
	}
}

// M8: approve/decide rifiutano un caso con l'ultima azione rimasta "running".
func TestApproveRefusesRunningAction(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	if err := h.store().AppendAction(store.Action{ID: "a0001", CaseID: base, Status: "running", At: t0}); err != nil {
		t.Fatal(err)
	}
	want := "azione a0001 interrotta: usare flickr-sync undo a0001 o retry"
	code, _, errOut := h.run("approve", base)
	if code == 0 || !strings.Contains(errOut, want) {
		t.Fatalf("approve: %d %q", code, errOut)
	}
	code, _, errOut = h.run("decide", base, "keep-copy")
	if code == 0 || !strings.Contains(errOut, want) {
		t.Fatalf("decide: %d %q", code, errOut)
	}
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("scritture %v", w)
	}
	// retry chiude l'azione come interrotta (partial): approve torna possibile
	h.mustRun("retry", base)
	if a, _ := h.store().Action("a0001"); a.Status != "partial" {
		t.Fatalf("%+v", a)
	}
	if out := h.mustRun("approve", base); !strings.Contains(out, base+"  done  a0002") {
		t.Fatalf("%q", out)
	}
}

// M13: stessa ~N in due alberi (Camera/ e radice): vince la mtime piu'
// recente, a parita' il path lessicograficamente ultimo.
func TestBestTieBreak(t *testing.T) {
	mk := func(path string, mt time.Time) local.Event {
		return local.Event{Kind: local.CopyAppeared, File: local.File{Path: path, ModTime: mt,
			Name: local.Name{Title: base + "~2", Base: base, Copy: 2}}}
	}
	older := mk("/s/Camera/"+base+"~2.jpg", t0.Add(-2*time.Hour))
	newer := mk("/s/"+base+"~2.jpg", t0.Add(-time.Hour))
	for _, l := range [][]local.Event{{older, newer}, {newer, older}} {
		if b := best(l); b.File.Path != newer.File.Path {
			t.Fatalf("mtime: %s", b.File.Path)
		}
	}
	a, b := mk("/s/Camera/x.jpg", t0), mk("/s/z/x.jpg", t0)
	for _, l := range [][]local.Event{{a, b}, {b, a}} {
		if got := best(l); got.File.Path != b.File.Path {
			t.Fatalf("path: %s", got.File.Path)
		}
	}
}

// M13: retry (newestLocal) usa lo stesso spareggio.
func TestNewestLocalTieBreak(t *testing.T) {
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("vecchia"), t0.Add(-3*time.Hour)) // Camera/
	root := filepath.Join(h.source, base+"~2.jpg")
	os.WriteFile(root, []byte("nuova"), 0o644)
	os.Chtimes(root, t0.Add(-time.Hour), t0.Add(-time.Hour))
	a := &app{source: h.source}
	ev, err := a.newestLocal(base)
	if err != nil || ev.File.Path != root {
		t.Fatalf("%+v %v", ev.File.Path, err)
	}
}
