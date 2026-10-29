package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/local"
)

func open(t *testing.T) (*Store, string) {
	d := filepath.Join(t.TempDir(), "root")
	s, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	return s, d
}

func TestStoreActionLastWins(t *testing.T) {
	s, d := open(t)
	id, err := s.NextActionID()
	if err != nil || id != "a0001" {
		t.Fatalf("%q %v", id, err)
	}
	if err := s.AppendAction(Action{ID: id, CaseID: "c", Status: "running", Steps: []Step{{Op: "replace", PhotoID: "1"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendAction(Action{ID: id, CaseID: "c", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Action(id)
	if err != nil || a.Status != "done" {
		t.Fatalf("%+v %v", a, err)
	}
	b, _ := os.ReadFile(filepath.Join(d, "actions.jsonl"))
	if n := len(strings.Split(strings.TrimSpace(string(b)), "\n")); n != 2 {
		t.Errorf("lines %d", n)
	}
	if n, _ := s.NextActionID(); n != "a0002" {
		t.Errorf("next %s", n)
	}
	if _, err := s.Action("a9999"); err == nil {
		t.Error("want error for unknown id")
	}
	if s.BackupDir("a0001") != filepath.Join(d, "backup", "a0001") {
		t.Error(s.BackupDir("a0001"))
	}
}

func TestStoreModeDefault(t *testing.T) {
	s, _ := open(t)
	if s.Mode() != "dry-run" {
		t.Fatal(s.Mode())
	}
	if err := s.SetMode("bogus"); err == nil {
		t.Error("bogus accepted")
	}
	if err := s.SetMode("auto"); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(s.root)
	if s2.Mode() != "auto" {
		t.Error(s2.Mode())
	}
}

func TestStoreAtomicFiles(t *testing.T) {
	s, d := open(t)
	m := map[string]local.FileState{"a.jpg": {Size: 5, ModTime: time.Unix(1700000000, 0).UTC()}}
	if err := s.SaveFiles(m); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCase(CaseRec{ID: "PXL_1", Base: "PXL_1", Status: "wait", Decision: decide.Decision{Reason: "r"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCase(CaseRec{ID: "PXL_1", Base: "PXL_1", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNotifyCount(3); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	files2, _ := s2.Files()
	if got := files2["a.jpg"]; got.Size != 5 || !got.ModTime.Equal(m["a.jpg"].ModTime) {
		t.Errorf("%+v", got)
	}
	if cs, _ := s2.Cases(); len(cs) != 1 || cs[0].Status != "done" {
		t.Errorf("%+v", cs)
	}
	if s2.NotifyCount() != 3 {
		t.Error(s2.NotifyCount())
	}
	ents, _ := os.ReadDir(d)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("leftover %s", e.Name())
		}
		if i, _ := e.Info(); !e.IsDir() && i.Mode().Perm() != 0o600 {
			t.Errorf("%s perm %v", e.Name(), i.Mode().Perm())
		}
	}
	if i, _ := os.Stat(d); i.Mode().Perm() != 0o700 {
		t.Errorf("dir perm %v", i.Mode().Perm())
	}
}

func TestCorruptCasesNotOverwritten(t *testing.T) {
	s, d := open(t)
	p := filepath.Join(d, "cases.json")
	os.WriteFile(p, []byte("{corrupt"), 0o600)
	if _, err := s.Cases(); err == nil {
		t.Error("Cases: want error")
	}
	if err := s.PutCase(CaseRec{ID: "x", Base: "x"}); err == nil {
		t.Error("PutCase: want error")
	}
	if b, _ := os.ReadFile(p); string(b) != "{corrupt" {
		t.Errorf("overwritten: %q", b)
	}
	os.WriteFile(filepath.Join(d, "files.json"), []byte("{corrupt"), 0o600)
	if _, err := s.Files(); err == nil {
		t.Error("Files: want error")
	}
	s2, _ := open(t)
	if m, err := s2.Files(); err != nil || len(m) != 0 {
		t.Errorf("missing files.json: %v %v", m, err)
	}
}

func TestActionsTornTail(t *testing.T) {
	s, d := open(t)
	p := filepath.Join(d, "actions.jsonl")
	good := `{"ID":"a0001","Status":"done"}` + "\n"
	os.WriteFile(p, []byte(good+`{"ID":"a0002","Sta`), 0o600)
	if a, err := s.Action("a0001"); err != nil || a.Status != "done" {
		t.Fatalf("%+v %v", a, err)
	}
	if id, err := s.NextActionID(); err != nil || id != "a0002" {
		t.Fatalf("%q %v", id, err)
	}
	if n, err := s.ActionsCorrupt(); err != nil || n != 1 {
		t.Errorf("corrupt %d %v", n, err)
	}
	if err := s.AppendAction(Action{ID: "a0002", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if a, err := s.Action("a0002"); err != nil || a.Status != "running" {
		t.Fatalf("after append: %+v %v", a, err)
	}
	// malformed line in the middle is an error
	os.WriteFile(p, []byte("garbage\n"+good), 0o600)
	if _, err := s.Action("a0001"); err == nil {
		t.Error("mid-file corruption must error")
	}
}

func TestLock(t *testing.T) {
	s, d := open(t)
	unlock, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(d)
	if _, err := s2.Lock(); !errors.Is(err, ErrLocked) {
		t.Fatalf("want ErrLocked, got %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	u2, err := s2.Lock()
	if err != nil {
		t.Fatal(err)
	}
	u2()
}

func TestStoreActionsListsLatestSorted(t *testing.T) {
	s, _ := open(t)
	for _, a := range []Action{{ID: "a0002", Status: "running"}, {ID: "a0001", Status: "done"}, {ID: "a0002", Status: "undone"}} {
		if err := s.AppendAction(a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Actions()
	if err != nil || len(got) != 2 || got[0].ID != "a0001" || got[1].ID != "a0002" || got[1].Status != "undone" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestPurgeSkipsRoundTrip(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.PurgeSkips()) != 0 {
		t.Fatal("non vuoto")
	}
	if err := s.SetPurgeSkips(map[string]string{"1": "tag guard"}); err != nil {
		t.Fatal(err)
	}
	if s.PurgeSkips()["1"] != "tag guard" {
		t.Fatal(s.PurgeSkips())
	}
}

func TestTrashAlbumRoundTrip(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if s.TrashAlbum() != "" {
		t.Fatal("want empty")
	}
	if err := s.SetTrashAlbum("77"); err != nil {
		t.Fatal(err)
	}
	if s.TrashAlbum() != "77" {
		t.Fatalf("got %q", s.TrashAlbum())
	}
}
