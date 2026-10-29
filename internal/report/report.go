// Package report porta all'utente cio' che flickr-sync fa: notifiche desktop
// (notify-send) e journal Logseq del giorno. Il journal e' la lista attivita'
// dell'agente: righe per le azioni eseguite e blocchi TODO/DOING/DONE
// riconoscibili dalla proprieta' "flickr-sync:: <chiave>". Del journal si
// modifica solo il marcatore dei propri blocchi; tutto il resto e' append.
package report

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/store"
)

// PhotoURL e' il link pubblico di una foto Flickr dell'utente.
func PhotoURL(id string) string { return "https://www.flickr.com/photos/lorello/" + id }

// lookback: giorni di journal (oltre oggi) in cui cercare un blocco esistente.
const lookback = 14

// Report scrive journal e notifiche. Gli errori non sono mai fatali: vanno su Log.
type Report struct {
	JournalDir string
	Notify     func(title, body string) error // nil = notify-send
	Now        func() time.Time               // nil = time.Now
	Store      *store.Store                   // contatore dell'ultima notifica Pending
	Log        io.Writer                      // nil = os.Stderr
}

// NotifySend e' il Notify di default.
func NotifySend(title, body string) error {
	return exec.Command("notify-send", "-i", "image-x-generic", title, body).Run()
}

func (r *Report) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Report) logf(format string, args ...any) {
	w := r.Log
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, "flickr-sync: "+format+"\n", args...)
}

func (r *Report) notify(body string) {
	fn := r.Notify
	if fn == nil {
		fn = NotifySend
	}
	if err := fn("flickr-sync", body); err != nil {
		r.logf("notifica non inviata (%s): %v", body, err)
	}
}

// Batch: notifica a fine scan/approve se sono state eseguite n>0 azioni.
func (r *Report) Batch(n int) {
	if n > 0 {
		r.notify(fmt.Sprintf("%d foto aggiornate su Flickr", n))
	}
}

// AuthError notifica un errore di autenticazione Flickr.
func (r *Report) AuthError() { r.notify("errore di autenticazione Flickr") }

// Pending notifica le decisioni in attesa solo se n supera il numero
// dell'ultima notifica (nello store). Se n scende il contatore scende con
// lui (cosi' una nuova decisione dopo che alcune sono state risolte viene
// notificata); n == 0 lo azzera.
func (r *Report) Pending(n int) {
	last := 0
	if r.Store != nil {
		last = r.Store.NotifyCount()
	}
	if n > last {
		r.notify(fmt.Sprintf("%d decisioni in attesa — apri claude e usa /flickr-decisioni", n))
	}
	if n != last && r.Store != nil {
		if err := r.Store.SetNotifyCount(n); err != nil {
			r.logf("contatore notifiche: %v", err)
		}
	}
}

// Done registra nel journal un'azione conclusa (done, partial, undone,
// undo_partial) e aggiorna il blocco attivita' del caso: DONE se eseguita o
// annullata, DOING se interrotta a meta'.
func (r *Report) Done(a store.Action, c store.CaseRec) {
	title := c.Base
	if title == "" {
		title = c.ID
	}
	// link del caso (blocchi DOING): la foto principale
	photo := targetPhoto(c.Decision)
	link := "[" + title + "]"
	if photo != "" {
		link += "(" + PhotoURL(photo) + ")"
	}
	line := fmt.Sprintf("- flickr-sync: %s (azione #%s", actionText(a, c), a.ID)
	if a.Status != "undone" {
		line += fmt.Sprintf(", undo: `flickr-sync undo %s`", a.ID)
	}
	line += ")"
	if a.MotionNote {
		line += " — era una Motion Photo con link del motion-scanner, controllare"
	}
	if err := r.appendToday(line + "\n"); err != nil {
		r.logf("journal: %v", err)
	}
	var err error
	switch a.Status {
	case "done", "undone":
		err = r.Task(c.ID, "DONE", "", "")
	case "partial":
		err = r.SwitchTo(c.ID, "DOING", fmt.Sprintf("azione interrotta a metà su %s (azione #%s)", link, a.ID),
			fmt.Sprintf("`flickr-sync undo %s` oppure `flickr-sync retry %s`", a.ID, c.ID))
	case "undo_partial":
		err = r.SwitchTo(c.ID, "DOING", fmt.Sprintf("annullamento interrotto a metà su %s (azione #%s)", link, a.ID),
			fmt.Sprintf("`flickr-sync undo %s`", a.ID))
	}
	if err != nil {
		r.logf("journal: %v", err)
	}
}

// photoLink: [titolo](url) della foto id; titolo dai dati live del caso, se
// assente il titolo del caso per l'originale sostituito, altrimenti l'id.
func photoLink(c store.CaseRec, id string) string {
	t := ""
	if c.Live != nil {
		for _, s := range c.Live.Originals {
			if s.ID == id {
				t = s.Title
			}
		}
		for _, ss := range c.Live.Copies {
			for _, s := range ss {
				if s.ID == id {
					t = s.Title
				}
			}
		}
	}
	if t == "" && id == c.Decision.ReplaceTarget {
		t = c.Base
		if t == "" {
			t = c.ID
		}
	}
	if t == "" {
		t = id
	}
	return "[" + t + "](" + PhotoURL(id) + ")"
}

func links(c store.CaseRec, ids []string) string {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, photoLink(c, id))
		}
	}
	return strings.Join(out, ", ")
}

// trashedList: "l'originale [..], la copia [..]" per le foto cestinate.
func trashedList(c store.CaseRec, ids []string) string {
	var out []string
	for _, id := range ids {
		label := "la copia "
		if id == c.Decision.CopyMetaFrom {
			label = "l'originale "
		}
		out = append(out, label+photoLink(c, id))
	}
	return strings.Join(out, ", ")
}

// actionPhotos: tutte le foto coinvolte (tenuta prima, poi le cestinate).
func actionPhotos(a store.Action, c store.CaseRec) []string {
	if a.Kind == store.KindAlbumsCleanup {
		var ids []string
		for _, st := range a.Steps {
			ids = append(ids, st.PhotoID)
		}
		return ids
	}
	d := c.Decision
	ids := []string{targetPhoto(d)}
	return append(ids, d.Trash...)
}

// actionText descrive l'azione linkando ogni foto coinvolta (titolo come
// testo del link), su una sola riga.
func actionText(a store.Action, c store.CaseRec) string {
	if a.Status != "done" {
		return describe(a.Status, c.Decision.Kind) + " " + links(c, actionPhotos(a, c))
	}
	if a.Kind == store.KindAlbumsCleanup {
		return "sistemate negli album le foto cestinate " + links(c, actionPhotos(a, c))
	}
	d := c.Decision
	switch d.Kind {
	case decide.KeepCopyTrashOriginal:
		txt := "tenuta la copia " + photoLink(c, targetPhoto(d))
		switch len(d.Trash) {
		case 0:
		case 1:
			txt += ", cestinato " + trashedList(c, d.Trash)
		default:
			txt += ", cestinati " + trashedList(c, d.Trash)
		}
		return txt
	case decide.ReplaceOriginalTrashCopy:
		txt := "sostituito il file dell'originale " + photoLink(c, d.ReplaceTarget) + " con la copia modificata"
		switch len(d.Trash) {
		case 0:
		case 1:
			txt += ", cestinata la copia " + links(c, d.Trash)
		default:
			txt += ", cestinate le copie " + links(c, d.Trash)
		}
		return txt
	}
	return describe(a.Status, d.Kind) + " " + links(c, actionPhotos(a, c))
}

func targetPhoto(d decide.Decision) string {
	if d.Kind == decide.KeepCopyTrashOriginal && len(d.Keep) > 0 {
		return d.Keep[0]
	}
	if d.ReplaceTarget != "" {
		return d.ReplaceTarget
	}
	if len(d.Keep) > 0 {
		return d.Keep[0]
	}
	return ""
}

func describe(status string, k decide.Kind) string {
	switch status {
	case "partial":
		return "azione interrotta a metà su"
	case "undone":
		return "annullata l'azione su"
	case "undo_partial":
		return "annullamento parziale dell'azione su"
	}
	switch k {
	case decide.ReplaceOriginal:
		return "sostituito il file con la versione modificata di"
	case decide.KeepCopyTrashOriginal:
		return "tenuta la copia modificata e cestinato l'originale di"
	case decide.ReplaceOriginalTrashCopy:
		return "sostituito il file dell'originale con la copia modificata (copia nel cestino) di"
	}
	return "azione eseguita su"
}

func (r *Report) journalPath(t time.Time) string {
	return filepath.Join(r.JournalDir, t.Format("2006_01_02")+".md")
}

// appendToday aggiunge text in coda al journal di oggi (creandolo), con un
// '\n' prima se il file non termina gia' con un a capo.
func (r *Report) appendToday(text string) error {
	if err := os.MkdirAll(r.JournalDir, 0o755); err != nil {
		return err
	}
	p := r.journalPath(r.now())
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if n := st.Size(); n > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, n-1); err != nil {
			f.Close()
			return err
		}
		if last[0] != '\n' {
			text = "\n" + text
		}
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

var (
	propLine = regexp.MustCompile(`^[ \t]+[^\s:]+:: `)
	// Righe di :LOGBOOK: che Logseq aggiunge quando si usa il timer su un
	// blocco (":LOGBOOK:", "CLOCK: [...]", ":END:"): di norma stanno dopo le
	// proprieta', ma possono trovarsi fra la prima riga e le proprieta'.
	logbookLine = regexp.MustCompile(`^[ \t]+(:LOGBOOK:|:END:|CLOCK: )`)
	headLine    = regexp.MustCompile(`^([ \t]*- )(TODO|DOING|DONE) `)
)

// found e' un blocco attivita' esistente.
type found struct {
	path   string
	lines  []string // con i '\n'
	head   int      // indice della prima riga del blocco
	marker string
}

// find cerca il blocco piu' recente con "flickr-sync:: key" (oggi, poi a
// ritroso per lookback giorni; nel file vince l'ultimo). La proprieta' deve
// essere indentata e far parte di un blocco "- TODO|DOING|DONE ...": risalendo
// si saltano altre proprieta' e le righe :LOGBOOK: di Logseq (vedi logbookLine).
func (r *Report) find(key string) (*found, error) {
	want := "flickr-sync:: " + key
	day := r.now()
	for i := 0; i <= lookback; i++ {
		p := r.journalPath(day.AddDate(0, 0, -i))
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		lines := strings.SplitAfter(string(b), "\n")
		for j := len(lines) - 1; j >= 0; j-- {
			l := strings.TrimRight(lines[j], "\r\n")
			if l == strings.TrimLeft(l, " \t") || strings.TrimSpace(l) != want {
				continue
			}
			h := j - 1
			for h >= 0 && (propLine.MatchString(strings.TrimRight(lines[h], "\r\n")) ||
				logbookLine.MatchString(lines[h])) {
				h--
			}
			if h < 0 {
				continue
			}
			m := headLine.FindStringSubmatch(lines[h])
			if m == nil {
				continue
			}
			return &found{path: p, lines: lines, head: h, marker: m[2]}, nil
		}
	}
	return nil, nil
}

// Task gestisce il blocco attivita' con chiave key. Se ne esiste uno aperto
// (TODO/DOING) negli ultimi giorni ne cambia solo il marcatore; un blocco
// gia' DONE (anche segnato a mano) e' chiuso: per TODO/DOING se ne appende
// uno nuovo in coda al journal di oggi, per DONE non si fa nulla. Senza
// blocco, DONE non scrive nulla.
func (r *Report) Task(key, marker, text, cmd string) error {
	switch marker {
	case "TODO", "DOING", "DONE":
	default:
		return fmt.Errorf("marcatore %q non valido", marker)
	}
	f, err := r.find(key)
	if err != nil {
		return err
	}
	if f != nil && f.marker != "DONE" {
		if f.marker == marker {
			return nil
		}
		m := headLine.FindStringSubmatchIndex(f.lines[f.head])
		f.lines[f.head] = f.lines[f.head][:m[4]] + marker + f.lines[f.head][m[5]:]
		return rewrite(f.path, strings.Join(f.lines, ""))
	}
	if marker == "DONE" {
		return nil
	}
	return r.appendToday(fmt.Sprintf("- %s flickr-sync: %s\n\tflickr-sync:: %s\n\tcomando:: %s\n", marker, text, key, cmd))
}

// Retask: come Task, ma se il blocco aperto di key ha un testo diverso (es.
// il conteggio dei casi da approvare) lo chiude (DONE, solo il marcatore) e
// ne appende uno nuovo col testo aggiornato.
func (r *Report) Retask(key, marker, text, cmd string) error {
	f, err := r.find(key)
	if err != nil {
		return err
	}
	if f != nil && f.marker != "DONE" {
		head := strings.TrimRight(f.lines[f.head], "\r\n")
		m := headLine.FindStringSubmatchIndex(head)
		if f.marker != marker || head[m[1]:] != "flickr-sync: "+text {
			if err := r.Task(key, "DONE", "", ""); err != nil {
				return err
			}
		}
	}
	return r.Task(key, marker, text, cmd)
}

// SwitchTo: se il blocco aperto di key ha un altro marcatore (es. TODO
// "decidere su" e ora l'azione e' interrotta) lo chiude (DONE) e ne appende
// uno nuovo col testo giusto; con lo stesso marcatore non fa nulla.
func (r *Report) SwitchTo(key, marker, text, cmd string) error {
	f, err := r.find(key)
	if err != nil {
		return err
	}
	if f != nil && f.marker != "DONE" && f.marker != marker {
		if err := r.Task(key, "DONE", "", ""); err != nil {
			return err
		}
	}
	return r.Task(key, marker, text, cmd)
}

// rewrite sostituisce il file atomicamente mantenendone i permessi.
func rewrite(path, content string) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
