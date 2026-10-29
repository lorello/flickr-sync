package main

import (
	"strings"
	"testing"
	"time"
)

// Google Foto "Salva": la modifica arriva su Flickr come foto nuova con lo
// stesso titolo; il file locale (nome originale) ha lo stesso md5 della nuova.
func (h *harness) sameTitleDup(localMatches bool, oldViews int) {
	camera, edited := synthJPEG(h.t, 0), synthJPEG(h.t, 1)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: oldViews})
	h.f.add(fphoto{ID: "300", Title: base, Public: true, Posted: 1757790000})
	h.f.files["100"], h.f.files["300"] = camera, edited
	loc := edited
	if !localMatches {
		loc = []byte("altro contenuto")
	}
	h.file(base+".jpg", loc, t0.Add(-48*time.Hour))
}

func TestScanSameTitleDupKeepsEdited(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(true, 0)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  pending  riga 1  tieni-copia") {
		t.Fatalf("scan: %q", out)
	}
	c := h.caseRec(base)
	if c.Live == nil || c.Live.DupCopyID != "300" || c.Decision.CopyMetaFrom != "100" ||
		len(c.Decision.Keep) != 1 || c.Decision.Keep[0] != "300" {
		t.Fatalf("caso %+v", c)
	}
	if sh := h.mustRun("show", base); !strings.Contains(sh, "titolo doppio: md5: 300 uguale al file locale") {
		t.Fatalf("show: %q", sh)
	}
	h.mustRun("mode", "manual")
	out = h.mustRun("approve", base)
	if !strings.Contains(out, base+"  done  a0001") {
		t.Fatalf("approve: %q", out)
	}
	if o := h.f.photo("100"); o.Public || len(o.Tags) != 1 || !strings.HasPrefix(o.Tags[0].Raw, "flickrsync:trash=") {
		t.Fatalf("originale %+v", o)
	}
	if n := h.f.photo("300"); !n.Public || len(n.Tags) != 0 {
		t.Fatalf("copia %+v", n)
	}
	for _, w := range h.f.writeCalls() {
		if strings.HasPrefix(w, "flickr.photos.setMeta") || strings.HasPrefix(w, "replace") {
			t.Fatalf("scrittura inattesa %q", w)
		}
	}
	h.mustRun("undo", "a0001")
	if o := h.f.photo("100"); !o.Public || len(o.Tags) != 0 {
		t.Fatalf("undo %+v", o)
	}
}

func TestScanSameTitleDupOriginalWithStatsReplaces(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(true, 5)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  pending  riga 3  sostituisci-originale-cestina-copia") {
		t.Fatalf("scan: %q", out)
	}
	if d := h.caseRec(base).Decision; d.ReplaceTarget != "100" || len(d.Trash) != 1 || d.Trash[0] != "300" {
		t.Fatalf("decisione %+v", d)
	}
}

func TestScanSameTitleDupNoMatchAsks(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(false, 0)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  ask  riga -  chiedi  titolo ambiguo") || !strings.Contains(out, "md5") {
		t.Fatalf("scan: %q", out)
	}
	if c := h.caseRec(base); c.Live.DupCopyID != "" {
		t.Fatalf("caso %+v", c)
	}
}

func TestScanSameTitleDupBothMatchAsks(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(true, 0)
	h.f.files["100"] = h.f.files["300"]
	out := h.mustRun("scan")
	if !strings.Contains(out, "titolo ambiguo") || !strings.Contains(out, "2 foto uguali") {
		t.Fatalf("scan: %q", out)
	}
}

func TestScanSingleOriginalNoDownloadForMd5(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("scan")
	if n := h.f.callCount("flickr.photos.getSizes"); n != 0 {
		t.Fatalf("getSizes chiamato %d volte senza titoli doppi", n)
	}
}
