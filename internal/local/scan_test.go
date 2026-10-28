package local

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseName(t *testing.T) {
	n, ok := ParseName("PXL_20260913_162329255.MP~2.jpg")
	if !ok || n.Title != "PXL_20260913_162329255.MP~2" || n.Base != "PXL_20260913_162329255.MP" || n.Copy != 2 {
		t.Fatalf("got %+v ok=%v", n, ok)
	}
	if want := time.Date(2026, 9, 13, 16, 23, 29, 255e6, time.UTC); !n.Taken.Equal(want) {
		t.Fatalf("taken %v want %v", n.Taken, want)
	}
	n, ok = ParseName("PXL_20260913_162329255.jpg")
	if !ok || n.Copy != 0 || n.Base != n.Title {
		t.Fatalf("got %+v ok=%v", n, ok)
	}
	n, ok = ParseName("PXL_20250825_060218080~3.JPG")
	if !ok || n.Copy != 3 || n.Base != "PXL_20250825_060218080" || n.Title != "PXL_20250825_060218080~3" {
		t.Fatalf("got %+v ok=%v", n, ok)
	}
	for _, bad := range []string{"IMG-20260101-WA0001.jpg", "PXL_20260913_162329255.mp4", "pxl_20260913_162329255.jpg", "PXL_20260913_162329255.jpg.tmp"} {
		if _, ok := ParseName(bad); ok {
			t.Errorf("%s should not parse", bad)
		}
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanIgnoresJunk(t *testing.T) {
	root := t.TempDir()
	touch(t, filepath.Join(root, ".stversions", "PXL_20260913_162329255.jpg"))
	touch(t, filepath.Join(root, ".syncthing.PXL_20260913_162329256.jpg.tmp"))
	touch(t, filepath.Join(root, "~syncthing~PXL_20260913_162329257.jpg.tmp"))
	touch(t, filepath.Join(root, "a.webp"))
	touch(t, filepath.Join(root, "IMG-20260101-WA0001.jpg"))
	good := filepath.Join(root, "Camera", "PXL_20260913_162329258.jpg")
	touch(t, good)
	files, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != good || files[0].Size != 1 || files[0].Name.Copy != 0 {
		t.Fatalf("got %+v", files)
	}
	if _, err := Scan(filepath.Join(root, "nope")); err == nil {
		t.Fatal("expected error on missing root")
	}
}

func mk(name string, mod time.Time) File {
	n, ok := ParseName(name)
	if !ok {
		panic(name)
	}
	return File{Path: "/r/" + name, Name: n, Size: 10, ModTime: mod}
}

func TestDiffEvents(t *testing.T) {
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	copy2 := mk("PXL_20260913_162329255~2.jpg", now)
	orig := mk("PXL_20260913_162329255.jpg", now)
	fresh := mk("PXL_20260914_162329255.jpg", now)
	prev := map[string]FileState{orig.Path: {Size: 10, ModTime: now.Add(-time.Hour)}}
	ev := Diff([]File{copy2, orig, fresh}, prev)
	if len(ev) != 2 || ev[0].Kind != CopyAppeared || ev[0].File.Path != copy2.Path || ev[1].Kind != Rewritten || ev[1].File.Path != orig.Path {
		t.Fatalf("got %+v", ev)
	}
	// invariato: nessun evento
	prev[orig.Path] = FileState{Size: 10, ModTime: now}
	prev[copy2.Path] = FileState{Size: 10, ModTime: now}
	if ev := Diff([]File{copy2, orig}, prev); len(ev) != 0 {
		t.Fatalf("got %+v", ev)
	}
}

func TestBacklog(t *testing.T) {
	taken := time.Date(2026, 9, 13, 16, 23, 29, 255e6, time.UTC)
	c := mk("PXL_20260913_162329255~2.jpg", taken)
	o2 := mk("PXL_20260913_162329255.jpg", taken.Add(2*time.Hour))
	o3 := mk("PXL_20260916_162329255.jpg", time.Date(2026, 9, 19, 16, 23, 29, 255e6, time.UTC))
	ev := Backlog([]File{c, o2, o3})
	if len(ev) != 2 || ev[0].Kind != CopyAppeared || ev[0].File.Path != c.Path || ev[1].Kind != Rewritten || ev[1].File.Path != o3.Path {
		t.Fatalf("got %+v", ev)
	}
}
