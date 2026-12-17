package main

import (
	"strings"
	"testing"
)

// autoFixture: 300 e 301 in "Auto caricamento" (AC), 301 anche in "Mare" (M).
func autoFixture(h *harness) {
	h.f.sets = map[string]string{"AC": "Auto caricamento", "M": "Mare"}
	h.f.add(fphoto{ID: "300", Title: "a", Albums: []string{"AC"}})
	h.f.add(fphoto{ID: "301", Title: "b", Albums: []string{"AC", "M"}})
}

func TestAutoAlbumsListInDryRunYesRefused(t *testing.T) {
	h := newHarness(t)
	autoFixture(h)
	out := h.mustRun("auto-albums")
	if !strings.Contains(out, "tolgo 300 da 'Auto caricamento'") || !strings.Contains(out, "tolgo 301 da 'Auto caricamento'") ||
		!strings.Contains(out, "2 foto da togliere") || len(h.f.writeCalls()) != 0 {
		t.Fatalf("out %s writes %v", out, h.f.writeCalls())
	}
	if code, _, errOut := h.run("auto-albums", "--yes"); code == 0 || !strings.Contains(errOut, "dry-run") {
		t.Fatalf("exit %d %s", code, errOut)
	}
}

func TestAutoAlbumsYesThenUndo(t *testing.T) {
	h := newHarness(t)
	autoFixture(h)
	h.mustRun("mode", "manual")
	out := h.mustRun("auto-albums", "--yes", "--limit", "1")
	if w := h.f.writeCalls(); len(w) != 1 || w[0] != "flickr.photosets.removePhoto 300 AC" {
		t.Fatalf("writes %v\n%s", w, out)
	}
	if !strings.Contains(out, "a0001") || !strings.Contains(out, "1 rimaste al prossimo giro") {
		t.Fatalf("out %s", out)
	}
	if !strings.Contains(h.journalToday(), "album automatici: oggi tolte 1 foto in 1 giro (azione #a0001") {
		t.Fatalf("journal %s", h.journalToday())
	}
	h.mustRun("undo", "a0001")
	if p := h.f.photo("300"); len(p.Albums) != 1 || p.Albums[0] != "AC" {
		t.Fatalf("albums after undo %v", p.Albums)
	}
}

func TestScanAutoModeEmptiesAutoAlbums(t *testing.T) {
	h := newHarness(t)
	autoFixture(h)
	h.mustRun("mode", "auto")
	out := h.mustRun("scan")
	if w := h.f.writeCalls(); len(w) != 2 {
		t.Fatalf("writes %v\n%s", w, out)
	}
	if p := h.f.photo("301"); len(p.Albums) != 1 || p.Albums[0] != "M" {
		t.Fatalf("301 albums %v", p.Albums)
	}
	if !strings.Contains(out, "album automatici: tolte 2 foto") {
		t.Fatalf("out %s", out)
	}
}

func TestScanManualModeLeavesAutoAlbums(t *testing.T) {
	h := newHarness(t)
	autoFixture(h)
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("writes %v", w)
	}
}
