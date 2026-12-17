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
	"flickrsync/internal/flickr"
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

// agent: l'intestazione sotto cui flickr-sync scrive; ind: righe di un blocco
// indentate due TAB (figlio di [[Agente flickr-sync]]).
const agent = "- [[Agenti]]\n\t- [[Agente flickr-sync]]\n"

func ind(s string) string {
	var out strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if l != "" {
			out.WriteString("\t\t" + l)
		}
	}
	return out.String()
}

func TestJournalAppendsLine(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	pre := "- nota mia\n\t- figlio senza a capo"
	os.WriteFile(p, []byte(pre), 0o644)
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.ReplaceOriginal, ReplaceTarget: "123"}}
	r.Done(store.Action{ID: "a0012", CaseID: base, Status: "done", MotionNote: true}, c)
	got := read(t, p)
	want := pre + "\n" + agent + "\t\t- flickr-sync: sostituito il file con la versione modificata di [" + base +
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
	if !strings.HasPrefix(got, agent+"\t\t- flickr-sync: tenuta la copia [9](https://www.flickr.com/photos/lorello/9) (azione #a0001") || strings.Count(got, "\n") != 3 {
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

const block = "- TODO flickr-sync: decidere su [X](l) — riga 4\n\t- chiave `X` · comando: `flickr-sync show X` oppure /flickr-decisioni\n"

func TestTaskAppendThenMarkDone(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	os.WriteFile(p, []byte("- mia nota\n- TODO comprare il pane"), 0o644)
	if err := r.Task("X", "TODO", "decidere su [X](l) — riga 4", "`flickr-sync show X` oppure /flickr-decisioni"); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	want := "- mia nota\n- TODO comprare il pane\n" + agent + ind(block)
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
	want2 := "- mia nota\n- TODO comprare il pane\n" + agent + ind(strings.Replace(block, "- TODO", "- DONE", 1)) + "- dopo, mia riga\n"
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
	if !strings.Contains(read(t, filepath.Join(dir, "2026_10_28.md")), "- chiave `Y` · comando: c") {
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
	if got := read(t, p); got != user+agent+ind(block) {
		t.Fatalf("%q", got)
	}
	r.Task("X", "DONE", "", "")
	if got := read(t, p); got != user+agent+ind(strings.Replace(block, "- TODO", "- DONE", 1)) {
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
	if read(t, filepath.Join(dir, "2026_10_28.md")) != agent+ind(block) {
		t.Fatal("nuovo blocco non appeso")
	}
	// e il DONE successivo chiude quello nuovo
	r.Task("X", "DONE", "", "")
	if read(t, filepath.Join(dir, "2026_10_28.md")) != agent+ind(done) {
		t.Fatal("nuovo blocco non chiuso")
	}
}

func TestDoneMarksTaskDoneAndPartialDoing(t *testing.T) {
	r, _, dir := setup(t)
	r.Task(base, "TODO", "decidere", "cmd")
	c := store.CaseRec{ID: base, Base: base, Decision: decide.Decision{Kind: decide.ReplaceOriginal, ReplaceTarget: "1"}}
	r.Done(store.Action{ID: "a0002", CaseID: base, Status: "partial"}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	if !strings.HasPrefix(got, agent+"\t\t- DONE flickr-sync: decidere") || !strings.Contains(got, "\t\t- DOING flickr-sync: azione interrotta a metà") {
		t.Fatalf("%q", got)
	}
	r.Done(store.Action{ID: "a0002", CaseID: base, Status: "undone"}, c)
	got = read(t, filepath.Join(dir, "2026_10_28.md"))
	if strings.Contains(got, "- DOING") || !strings.Contains(got, "- DONE flickr-sync: azione interrotta") || !strings.Contains(got, "annullata l'azione su") {
		t.Fatalf("%q", got)
	}
}

func TestTaskSkipsLogbookLinesNewFormat(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	content := "- DOING flickr-sync: x\n\t:LOGBOOK:\n\tCLOCK: [2026-10-28 Wed 09:00:00]\n\t:END:\n\t- chiave `X` · comando: c\n"
	os.WriteFile(p, []byte(content), 0o644)
	if err := r.Task("X", "DONE", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != strings.Replace(content, "- DOING", "- DONE", 1) {
		t.Fatalf("%q", got)
	}
}

// Ogni riga scritta da flickr-sync e' un blocco col pallino.
func TestWrittenLinesAllBullets(t *testing.T) {
	r, _, dir := setup(t)
	r.RetaskTree("approve", "TODO", "2 casi", "`flickr-sync plan`", []string{"A", "B"})
	r.Task("X", "TODO", "t", "c")
	for _, l := range strings.Split(strings.TrimRight(read(t, filepath.Join(dir, "2026_10_28.md")), "\n"), "\n") {
		if !strings.HasPrefix(strings.TrimLeft(l, "\t"), "- ") {
			t.Fatalf("riga senza pallino: %q", l)
		}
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

func liveCase() *decide.Case {
	return &decide.Case{
		Originals: []flickr.Snapshot{{ID: "100", Title: base}},
		Copies:    map[int][]flickr.Snapshot{1: {{ID: "150", Title: base + "~1"}}, 2: {{ID: "200", Title: base + "~2"}}},
	}
}

func TestJournalKeepCopyLinksEveryPhoto(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: base, Base: base, Live: liveCase(), Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal,
		Keep: []string{"200"}, Trash: []string{"100", "150"}, CopyMetaFrom: "100"}}
	r.Done(store.Action{ID: "a0001", CaseID: base, Status: "done"}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	want := agent + "\t\t- flickr-sync: tenuta la copia [" + base + "~2](https://www.flickr.com/photos/lorello/200), cestinati l'originale [" + base +
		"](https://www.flickr.com/photos/lorello/100), la copia [" + base + "~1](https://www.flickr.com/photos/lorello/150)" +
		" (azione #a0001, undo: `flickr-sync undo a0001`)\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestJournalReplaceTrashCopyLinksBoth(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: base, Base: base, Live: liveCase(), Decision: decide.Decision{Kind: decide.ReplaceOriginalTrashCopy,
		ReplaceTarget: "100", Keep: []string{"100"}, Trash: []string{"200"}}}
	r.Done(store.Action{ID: "a0002", CaseID: base, Status: "done"}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	want := agent + "\t\t- flickr-sync: sostituito il file dell'originale [" + base + "](https://www.flickr.com/photos/lorello/100) con la copia modificata, cestinata la copia [" +
		base + "~2](https://www.flickr.com/photos/lorello/200) (azione #a0002, undo: `flickr-sync undo a0002`)\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestJournalUndoneLinksEveryPhoto(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: base, Base: base, Live: liveCase(), Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal,
		Keep: []string{"200"}, Trash: []string{"100"}, CopyMetaFrom: "100"}}
	r.Done(store.Action{ID: "a0003", CaseID: base, Status: "undone"}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	want := agent + "\t\t- flickr-sync: annullata l'azione su [" + base + "~2](https://www.flickr.com/photos/lorello/200), [" + base +
		"](https://www.flickr.com/photos/lorello/100) (azione #a0003)\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestJournalAlbumsCleanupLine(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: base, Base: base, Live: liveCase(), Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal, Keep: []string{"200"}}}
	r.Done(store.Action{ID: "a0030", CaseID: base, Status: "done", Kind: store.KindAlbumsCleanup, Steps: []store.Step{
		{Op: "remove_from_album", PhotoID: "100", Done: true}, {Op: "add_to_trash_album", PhotoID: "100", Done: true},
		{Op: "add_to_trash_album", PhotoID: "150", Done: true}}}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	want := agent + "\t\t- flickr-sync: sistemate negli album le foto cestinate [" + base + "](https://www.flickr.com/photos/lorello/100), [" + base +
		"~1](https://www.flickr.com/photos/lorello/150) (azione #a0030, undo: `flickr-sync undo a0030`)\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

// The approve block text carries a count: when it changes the old block is
// closed (marker only) and a fresh one appended; same text: nothing.
func TestRetaskReplacesBlockWhenTextChanges(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	if err := r.Retask("approve", "TODO", "26 casi pronti da approvare", "cmd"); err != nil {
		t.Fatal(err)
	}
	r.Retask("approve", "TODO", "26 casi pronti da approvare", "cmd")
	one := ind("- TODO flickr-sync: 26 casi pronti da approvare\n\t- chiave `approve` · comando: cmd\n")
	if got := read(t, p); got != agent+one {
		t.Fatalf("%q", got)
	}
	r.Retask("approve", "TODO", "3 casi pronti da approvare", "cmd")
	want := agent + strings.Replace(one, "TODO", "DONE", 1) + ind("- TODO flickr-sync: 3 casi pronti da approvare\n\t- chiave `approve` · comando: cmd\n")
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

const (
	tAgentHead = "\t- [[Agente flickr-sync]]\n"
	other      = "- [[Agenti]]\n\t- [[Agente foto]]\n\t\t- TODO altro agente\n\t\t\tfoo:: bar\n"
)

func TestNestedStructureOnEmptyJournal(t *testing.T) {
	r, _, dir := setup(t)
	if err := r.Task("X", "TODO", "t", "c"); err != nil {
		t.Fatal(err)
	}
	want := "- [[Agenti]]\n\t- [[Agente flickr-sync]]\n\t\t- TODO flickr-sync: t\n\t\t\t- chiave `X` · comando: c\n"
	if got := read(t, filepath.Join(dir, "2026_10_28.md")); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestNestedAppendsAfterOtherAgent(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	pre := "- prima\n" + other + "- dopo\n"
	os.WriteFile(p, []byte(pre), 0o644)
	if err := r.Task("X", "TODO", "t", "c"); err != nil {
		t.Fatal(err)
	}
	want := "- prima\n" + other + tAgentHead + ind("- TODO flickr-sync: t\n\t- chiave `X` · comando: c\n") + "- dopo\n"
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	// seconda scrittura: in coda ai figli di flickr-sync, ordine preservato
	r.Task("Y", "TODO", "u", "d")
	want = "- prima\n" + other + tAgentHead + ind("- TODO flickr-sync: t\n\t- chiave `X` · comando: c\n") +
		ind("- TODO flickr-sync: u\n\t- chiave `Y` · comando: d\n") + "- dopo\n"
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestNestedAcceptsPlainAgentiAndKeepsOtherAgentAfter(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	// flickr-sync gia' presente e seguito da un altro agente: si inserisce prima di quello
	pre := "-  agenti \n" + tAgentHead + ind("- DONE flickr-sync: vecchio\n\tflickr-sync:: Z\n") + "\t- [[Agente foto]]\n\t\t- x\n"
	os.WriteFile(p, []byte(pre), 0o644)
	r.Task("X", "TODO", "t", "c")
	want := "-  agenti \n" + tAgentHead + ind("- DONE flickr-sync: vecchio\n\tflickr-sync:: Z\n") +
		ind("- TODO flickr-sync: t\n\t- chiave `X` · comando: c\n") + "\t- [[Agente foto]]\n\t\t- x\n"
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestNestedMarkerFlipAndLegacyFlat(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	flat := "- TODO flickr-sync: vecchio\n\tflickr-sync:: OLD\n\tcomando:: c\n"
	os.WriteFile(p, []byte(flat), 0o644)
	r.Task("X", "TODO", "t", "c")
	if err := r.Task("OLD", "DONE", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.Task("X", "DOING", "t", "c"); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(flat, "- TODO", "- DONE", 1) + agent + ind("- DOING flickr-sync: t\n\t- chiave `X` · comando: c\n")
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestApproveTaskTreePropertiesFirstThenChildren(t *testing.T) {
	r, _, dir := setup(t)
	p := filepath.Join(dir, "2026_10_28.md")
	kids := []string{"A — tengo [a](u1), cestino [b](u2)", "B — tengo [c](u3)"}
	head := "N foto modificate in Google Foto da allineare su Flickr (da approvare)"
	if err := r.RetaskTree("approve", "TODO", head, "cmd", kids); err != nil {
		t.Fatal(err)
	}
	r.RetaskTree("approve", "TODO", head, "cmd", kids) // identico: nulla
	one := ind("- TODO flickr-sync: " + head + "\n\t- chiave `approve` · comando: cmd\n\t- A — tengo [a](u1), cestino [b](u2)\n\t- B — tengo [c](u3)\n")
	if got := read(t, p); got != agent+one {
		t.Fatalf("got\n%q", got)
	}
	// stesso conteggio ma casi diversi: blocco nuovo; la lista del vecchio non si tocca
	kids2 := []string{"A — tengo [a](u1), cestino [b](u2)", "C — tengo [d](u4)"}
	r.RetaskTree("approve", "TODO", head, "cmd", kids2)
	want := agent + strings.Replace(one, "- TODO", "- DONE", 1) +
		ind("- TODO flickr-sync: "+head+"\n\t- chiave `approve` · comando: cmd\n\t- A — tengo [a](u1), cestino [b](u2)\n\t- C — tengo [d](u4)\n")
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	// DONE (marcatore) trova il blocco anche con figli dopo le proprieta'
	r.Task("approve", "DONE", "", "")
	if got := read(t, p); strings.Count(got, "- DONE flickr-sync") != 2 || strings.Contains(got, "- TODO") {
		t.Fatalf("got\n%q", got)
	}
}

func TestProposalLine(t *testing.T) {
	c := store.CaseRec{ID: base, Base: base, Live: liveCase(), Decision: decide.Decision{Kind: decide.KeepCopyTrashOriginal,
		Keep: []string{"200"}, Trash: []string{"100"}, CopyMetaFrom: "100"}}
	want := base + " — tengo la versione ritoccata [" + base + "~2](https://www.flickr.com/photos/lorello/200), cestino l'originale [" +
		base + "](https://www.flickr.com/photos/lorello/100)"
	if got := ProposalLine(c); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	c.Decision = decide.Decision{Kind: decide.ReplaceOriginalTrashCopy, ReplaceTarget: "100", Keep: []string{"100"}, Trash: []string{"200"}}
	want = base + " — sostituisco il file dell'originale [" + base + "](https://www.flickr.com/photos/lorello/100) con la copia ritoccata, cestino la copia [" +
		base + "~2](https://www.flickr.com/photos/lorello/200)"
	if got := ProposalLine(c); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestJournalAutoAlbumsSummary(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: "auto-albums", Base: "auto-albums"}
	st := func(id string) store.Step {
		return store.Step{Op: "remove_from_album", PhotoID: id, Done: true, Before: []byte(`{"album_id":"A","title":"Auto caricamento"}`)}
	}
	r.Done(store.Action{ID: "a0031", CaseID: "auto-albums", Status: "done", Kind: store.KindAutoAlbums, Steps: []store.Step{st("1"), st("2")}}, c)
	p := filepath.Join(dir, "2026_10_28.md")
	want := agent + "\t\t- flickr-sync: album automatici: oggi tolte 2 foto in 1 giro (azione #a0031, undo di un giro: `flickr-sync undo <azione>`)\n"
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	// un'altra riga in mezzo: il riepilogo si aggiorna sul posto
	r.Done(store.Action{ID: "a0032", CaseID: "x", Status: "done", Kind: store.KindAutoAlbums}, c) // 0 foto: niente
	r.Done(store.Action{ID: "a0033", CaseID: "auto-albums", Status: "partial", Kind: store.KindAutoAlbums, Steps: []store.Step{st("3"), {Op: "remove_from_album", PhotoID: "4"}}}, c)
	r.Done(store.Action{ID: "a0034", CaseID: "auto-albums", Status: "done", Kind: store.KindAutoAlbums, Steps: []store.Step{st("5"), st("6"), st("7")}}, c)
	want = agent + "\t\t- flickr-sync: album automatici: oggi tolte 6 foto in 3 giri (azioni #a0031–#a0034, undo di un giro: `flickr-sync undo <azione>`)\n"
	if got := read(t, p); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestJournalAutoAlbumsUndone(t *testing.T) {
	r, _, dir := setup(t)
	c := store.CaseRec{ID: "auto-albums", Base: "auto-albums"}
	steps := []store.Step{
		{Op: "remove_from_album", PhotoID: "1", Before: []byte(`{"album_id":"A","title":"Auto caricamento"}`)},
		{Op: "remove_from_album", PhotoID: "2", Done: true, Before: []byte(`{"album_id":"B","title":"Auto Upload"}`)}}
	r.Done(store.Action{ID: "a0032", CaseID: "auto-albums", Status: "undone", Kind: store.KindAutoAlbums, Steps: []store.Step{steps[0], steps[0]}}, c)
	r.Done(store.Action{ID: "a0033", CaseID: "auto-albums", Status: "undo_partial", Kind: store.KindAutoAlbums, Steps: steps}, c)
	got := read(t, filepath.Join(dir, "2026_10_28.md"))
	want := agent +
		"\t\t- flickr-sync: album automatici: rimesse 2 foto (annullata azione #a0032)\n" +
		"\t\t- flickr-sync: album automatici: annullamento interrotto a metà, 1 foto ancora da rimettere (azione #a0033, `flickr-sync undo a0033`)\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}
