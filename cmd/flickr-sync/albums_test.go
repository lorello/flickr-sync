package main

import (
	"strings"
	"testing"

	"flickrsync/internal/decide"
	"flickrsync/internal/store"
)

// albumsFixture: action a0001 executed before remove_from_album existed:
// 100 trashed, 200 kept and in album A, but 100 is still in A.
func albumsFixture(t *testing.T, h *harness) {
	t.Helper()
	h.f.add(fphoto{ID: "100", Title: base, Tags: []ftag{{Raw: "flickrsync:trash=2026-10-28"}}, Albums: []string{"auto1", "A"}})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true, Albums: []string{"A"}})
	st := h.store()
	if err := st.AppendAction(store.Action{ID: "a0001", CaseID: base, Status: "done", At: t0,
		Steps: []store.Step{{Op: "trash", PhotoID: "100", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutCase(store.CaseRec{ID: base, Base: base, Status: "done", ActionID: "a0001",
		Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal, Keep: []string{"200"}, Trash: []string{"100"}, CopyMetaFrom: "100"}}); err != nil {
		t.Fatal(err)
	}
}

func TestAlbumsCleanupRefusedInDryRun(t *testing.T) {
	h := newHarness(t)
	albumsFixture(t, h)
	if code, _, errOut := h.run("albums-cleanup"); code == 0 || !strings.Contains(errOut, "dry-run") {
		t.Fatalf("exit %d %s", code, errOut)
	}
}

func TestAlbumsCleanupListThenYesThenUndo(t *testing.T) {
	h := newHarness(t)
	albumsFixture(t, h)
	h.mustRun("mode", "manual")
	out := h.mustRun("albums-cleanup")
	if !strings.Contains(out, "a0001: tolgo 100 da 'the joy of dressing'") || len(h.f.writeCalls()) != 0 {
		t.Fatalf("out %s writes %v", out, h.f.writeCalls())
	}
	out = h.mustRun("albums-cleanup", "--yes")
	if w := h.f.writeCalls(); len(w) != 2 || w[0] != "flickr.photosets.removePhoto 100 A" ||
		w[1] != "flickr.photosets.create 100 Cestino flickr-sync" {
		t.Fatalf("writes %v\n%s", w, out)
	}
	if !strings.Contains(out, "a0002") || !strings.Contains(h.journalToday(), "tolte dagli album le foto cestinate di") {
		t.Fatalf("out %s journal %s", out, h.journalToday())
	}
	if c := h.caseRec(base); c.Status != "done" || c.ActionID != "a0001" {
		t.Fatalf("case %+v", c)
	}
	h.mustRun("undo", "a0002")
	if p := h.f.photo("100"); len(p.Albums) != 2 || p.Albums[0] != "auto1" || p.Albums[1] != "A" {
		t.Fatalf("albums after undo %v", p.Albums)
	}
	if c := h.caseRec(base); c.Status != "done" {
		t.Fatalf("case after undo %+v", c)
	}
}

// A photo in "Cestino flickr-sync" (and an auto album) is still purged:
// neither counts as an album.
func TestPurgeIgnoresTrashAlbum(t *testing.T) {
	h := newHarness(t)
	h.f.sets = map[string]string{"T9": "Cestino flickr-sync"}
	h.f.add(fphoto{ID: "300", Title: "x", Tags: []ftag{{Raw: "flickrsync:trash=2026-09-01"}}, Albums: []string{"T9", "auto1"}})
	if err := h.store().AppendAction(store.Action{ID: "a0001", CaseID: "x", Status: "done", At: t0.AddDate(0, -2, 0),
		Steps: []store.Step{{Op: "trash", PhotoID: "300", Done: true}}}); err != nil {
		t.Fatal(err)
	}
	out := h.mustRun("purge")
	if !strings.Contains(out, "da cancellare: 300") || strings.Contains(out, "esclusa") {
		t.Fatalf("out %s", out)
	}
}

func TestAlbumsCleanupListsTrashAlbumAdds(t *testing.T) {
	h := newHarness(t)
	albumsFixture(t, h)
	h.mustRun("mode", "manual")
	out := h.mustRun("albums-cleanup")
	if !strings.Contains(out, "a0001: aggiungo 100 all'album 'Cestino flickr-sync'") {
		t.Fatalf("out %s", out)
	}
}
