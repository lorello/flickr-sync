package store

import (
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
	if got := s2.Files()["a.jpg"]; got.Size != 5 || !got.ModTime.Equal(m["a.jpg"].ModTime) {
		t.Errorf("%+v", got)
	}
	if cs := s2.Cases(); len(cs) != 1 || cs[0].Status != "done" {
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
