package report

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/store"
)

var today = time.Date(2026, 10, 28, 10, 0, 0, 0, time.Local)

type notes struct{ got []string }

func (n *notes) notify(title, body string) error {
	n.got = append(n.got, title+": "+body)
	return nil
}

func setup(t *testing.T) (*Report, *notes, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	n := &notes{}
	var log bytes.Buffer
	return &Report{JournalDir: dir, Notify: n.notify, Now: func() time.Time { return today }, Store: s, Log: &log}, n, dir
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const base = "PXL_20260913_162329255.MP"

func TestJournalAppendsLine(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	pre := "- nota mia\n\t- figlio senza a capo"
	os.WriteFile(p, []byte(pre), 0o644)
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.ReplaceOriginal, ReplaceTarget: "123"}}
	r.Done(store.Action{ID: "a0012", CaseID: base, Status: "done", MotionNote: true}, c)
	got := read(t, p)
	want := pre + "\n- flickr-sync: sostituito il file con la versione modificata di [" + base +
		"](https://www.flickr.com/photos/lorello/123) (azione #a0012, undo: `flickr-sync undo a0012`)" +
		" — era una Motion Photo con link del motion-scanner, controllare\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestJournalCreatesFile(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal, Keep: []string{"9"}}}
	r.Done(store.Action{ID: "a0001", CaseID: base, Status: "done"}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	if !strings.HasPrefix(got, "- flickr-sync: tenuta la copia modificata e cestinato l'originale di ["+base+"](https://www.flickr.com/photos/lorello/9) (azione #a0001") || strings.Count(got, "\n") != 1 {
		t.Fatalf("%q", got)
	}
}

func TestPendingNotifiesOnlyOnIncrease(t *testing.T) {
	r, n, _ := setup(t)
	for _, k := range []int{3, 3, 2, 5, 5, 0, 1} {
		r.Pending(k)
	}
	want := []string{
		"flickr-sync: 3 decisioni in attesa — apri claude e usa /flickr-decisioni",
		"flickr-sync: 5 decisioni in attesa — apri claude e usa /flickr-decisioni",
		"flickr-sync: 1 decisioni in attesa — apri claude e usa /flickr-decisioni",
	}
	if strings.Join(n.got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q", n.got)
	}
	if r.Store.NotifyCount() != 1 {
		t.Fatalf("count %d", r.Store.NotifyCount())
	}
}

func TestPendingAfterDecreaseThenIncrease(t *testing.T) {
	r, n, _ := setup(t)
	r.Pending(5)
	r.Pending(2) // decisioni risolte: il contatore scende
	r.Pending(3) // una nuova: si notifica
	if len(n.got) != 2 {
		t.Fatalf("%q", n.got)
	}
}

func TestBatchAndNotifyFailureNotFatal(t *testing.T) {
	r, n, _ := setup(t)
	r.Batch(0)
	r.Batch(4)
	if len(n.got) != 1 || n.got[0] != "flickr-sync: 4 foto aggiornate su Flickr" {
		t.Fatalf("%q", n.got)
	}
	r.Notify = func(string, string) error { return errors.New("no dbus") }
	r.Batch(1) // non panica, logga
	if !strings.Contains(r.Log.(*bytes.Buffer).String(), "no dbus") {
		t.Fatalf("log %q", r.Log.(*bytes.Buffer).String())
	}
}

const block = "- TODO flickr-sync: decidere su [X](l) — riga 4\n\tflickr-sync:: X\n\tcomando:: `flickr-sync show X` oppure /flickr-decisioni\n"

func TestTaskAppendThenMarkDone(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	os.WriteFile(p, []byte("- mia nota\n- TODO comprare il pane"), 0o644)
	if err := r.Task("X", "TODO", "decidere su [X](l) — riga 4", "`flickr-sync show X` oppure /flickr-decisioni"); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	want := "- mia nota\n- TODO comprare il pane\n" + block
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	os.WriteFile(p, []byte(got+"- dopo, mia riga\n"), 0o644)
	if err := r.Task("X", "TODO", "altro testo", "altro"); err != nil { // gia' TODO: nulla
		t.Fatal(err)
	}
	if read(t, p) != want+"- dopo, mia riga\n" {
		t.Fatalf("duplicato: %q", read(t, p))
	}
	if err := r.Task("X", "DONE", "", ""); err != nil {
		t.Fatal(err)
	}
	want2 := "- mia nota\n- TODO comprare il pane\n" + strings.Replace(block, "- TODO", "- DONE", 1) + "- dopo, mia riga\n"
	if got := read(t, p); got != want2 {
		t.Fatalf("got\n%q\nwant\n%q", got, want2)
	}
}

func TestTaskDoneWithoutBlockAppendsNothing(t *testing.T) {
	r, _, dir := setup(t)
	if err := r.Task("X", "DONE", "x", "y"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026_10_28.md")); !os.IsNotExist(err) {
		t.Fatalf("journal creato: %v", err)
	}
}

func TestTaskFindsBlockInOlderJournal(t *testing.T) {
	r, _, dir := setup(t)
	old := filepath.Join(dir, "2026_10_25.md")
	content := "- roba\n" + block + "- altro"
	os.WriteFile(old, []byte(content), 0o644)
	if err := r.Task("X", "DOING", "t", "c"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, old); got != strings.Replace(content, "- TODO flickr", "- DOING flickr", 1) {
		t.Fatalf("%q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026_10_28.md")); !os.IsNotExist(err) {
		t.Fatal("duplicato oggi")
	}
	// oltre 14 giorni: non trovato, si appende oggi
	os.WriteFile(filepath.Join(dir, "2026_10_13.md"), []byte(strings.Replace(block, "X", "Y", -1)), 0o644)
	r.Task("Y", "TODO", "t", "c")
	if !strings.Contains(read(t, filepath.Join(dir, "2026_10_28.md")), "flickr-sync:: Y") {
		t.Fatal("Y non appeso oggi")
	}
}

func TestTaskIgnoresUserLines(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	user := "- TODO flickr-sync: decidere su X\n\tnota:: flickr-sync:: X\n- TODO X\n  flickr-sync:: XY\n"
	os.WriteFile(p, []byte(user), 0o644)
	if err := r.Task("X", "TODO", "decidere su [X](l) — riga 4", "`flickr-sync show X` oppure /flickr-decisioni"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != user+block {
		t.Fatalf("%q", got)
	}
	r.Task("X", "DONE", "", "")
	if got := read(t, p); got != user+strings.Replace(block, "- TODO", "- DONE", 1) {
		t.Fatalf("%q", got)
	}
}

func TestTaskClosedBlockStartsNewOne(t *testing.T) {
	// blocco DONE (anche segnato a mano): non lo si riapre, se ne appende uno nuovo
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_27.md")
	done := strings.Replace(block, "- TODO", "- DONE", 1)
	os.WriteFile(p, []byte(done), 0o644)
	r.Task("X", "TODO", "decidere su [X](l) — riga 4", "`flickr-sync show X` oppure /flickr-decisioni")
	if read(t, p) != done {
		t.Fatal("blocco DONE modificato")
	}
	if read(t, filepath.Join(dir, "2026_10_28.md")) != block {
		t.Fatal("nuovo blocco non appeso")
	}
	// e il DONE successivo chiude quello nuovo
	r.Task("X", "DONE", "", "")
	if read(t, filepath.Join(dir, "2026_10_28.md")) != done {
		t.Fatal("nuovo blocco non chiuso")
	}
}

func TestDoneMarksTaskDoneAndPartialDoing(t *testing.T) {
	r, _, dir := setup(t)
	r.Task(base, "TODO", "decidere", "cmd")
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.ReplaceOriginal, ReplaceTarget: "1"}}
	r.Done(store.Action{ID: "a0002", CaseID: base, Status: "partial"}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	if !strings.HasPrefix(got, "- DONE flickr-sync: decidere") || !strings.Contains(got, "- DOING flickr-sync: azione interrotta a metà") {
		t.Fatalf("%q", got)
	}
	r.Done(store.Action{ID: "a0002", CaseID: base, Status: "undone"}, c)
	got = read(t, filepath.Join(dir, "2026_10_28.md"))
	if strings.Contains(got, "- DOING") || !strings.Contains(got, "- DONE flickr-sync: azione interrotta") || !strings.Contains(got, "annullata l'azione su") {
		t.Fatalf("%q", got)
	}
}

func TestTaskSkipsLogbookLines(t *testing.T) {
	// Logseq, quando l'utente fa partire il timer su un blocco, puo'
	// inserire :LOGBOOK: ... :END: fra la prima riga e le proprieta'.
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	content := "- DOING flickr-sync: x\n\t:LOGBOOK:\n\tCLOCK: [2026-10-28 Wed 09:00:00]\n\t:END:\n\tflickr-sync:: X\n\tcomando:: c\n"
	os.WriteFile(p, []byte(content), 0o644)
	if err := r.Task("X", "DONE", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != strings.Replace(content, "- DOING", "- DONE", 1) {
		t.Fatalf("%q", got)
	}
}

func TestJournalAlbumsCleanupLine(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal, Keep: []string{"9"}}}
	r.Done(store.Action{ID: "a0030", CaseID: base, Status: "done", Kind: store.KindAlbumsCleanup}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	if !strings.HasPrefix(got, "- flickr-sync: tolte dagli album le foto cestinate di ["+base+"](https://www.flickr.com/photos/lorello/9) (azione #a0030, undo: `flickr-sync undo a0030`)") {
		t.Fatalf("%q", got)
	}
}
