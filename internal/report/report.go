// Package report porta all'utente cio' che flickr-sync fa: notifiche desktop
// (notify-send) e journal Logseq del giorno. Il journal e' la lista attivita'
// dell'agente: righe per le azioni eseguite e blocchi TODO/DOING/DONE
// riconoscibili dal primo figlio "- chiave `<chiave>` · comando: ..." (ogni
// riga e' un blocco col pallino; i vecchi blocchi con la proprieta'
// "flickr-sync:: <chiave>" sono ancora riconosciuti). Del journal si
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
	if a.Kind == store.KindAutoAlbums {
		if err := r.autoAlbumsJournal(a); err != nil {
			r.logf("journal: %v", err)
		}
		return // non e' un caso: niente task né blocchi DOING
	}
	line := fmt.Sprintf("- flickr-sync: %s (azione #%s", actionText(a, c), a.ID)
	if a.Status != "undone" {
		line += fmt.Sprintf(", undo: `flickr-sync undo %s`", a.ID)
	}
	line += ")"
	if a.MotionNote {
		line += " — era una Motion Photo con link del motion-scanner, controllare"
	}
	if err := r.appendBlock(line + "\n"); err != nil {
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

// ProposalLine: riga figlia del TODO "da approvare" per un caso pending:
// "<base> — azione proposta con link a ogni foto coinvolta".
func ProposalLine(c store.CaseRec) string {
	title := c.Base
	if title == "" {
		title = c.ID
	}
	d := c.Decision
	var act string
	switch d.Kind {
	case decide.KeepCopyTrashOriginal:
		act = "tengo la versione ritoccata " + photoLink(c, targetPhoto(d))
		if len(d.Trash) > 0 {
			act += ", cestino " + trashedList(c, d.Trash)
		}
	case decide.ReplaceOriginalTrashCopy:
		act = "sostituisco il file dell'originale " + photoLink(c, d.ReplaceTarget) + " con la copia ritoccata"
		switch len(d.Trash) {
		case 0:
		case 1:
			act += ", cestino la copia " + links(c, d.Trash)
		default:
			act += ", cestino le copie " + links(c, d.Trash)
		}
	case decide.ReplaceOriginal:
		act = "sostituisco il file con la versione ritoccata " + photoLink(c, d.ReplaceTarget)
	default:
		act = "azione proposta su " + links(c, append([]string{targetPhoto(d)}, d.Trash...))
	}
	return title + " — " + act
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

const (
	agentiHead = "[[Agenti]]"
	agentHead  = "[[Agente flickr-sync]]"
)

func indentOf(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }

// blockContent: testo di una riga "- testo" (senza indentazione ne' trattino),
// ok=false se la riga non e' un blocco.
func blockContent(l string) (string, bool) {
	t := strings.TrimLeft(strings.TrimRight(l, "\r\n"), " \t")
	if t == "-" {
		return "", true
	}
	if !strings.HasPrefix(t, "- ") {
		return "", false
	}
	return strings.TrimSpace(t[2:]), true
}

// subtreeEnd: indice (escluso) dell'ultima riga non vuota del sottoalbero del
// blocco in head: finisce alla prossima riga non vuota con indentazione <= a
// quella di head, o a fine file.
func subtreeEnd(lines []string, head int) int {
	base := indentOf(lines[head])
	end := head + 1
	for i := head + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if indentOf(lines[i]) <= base {
			break
		}
		end = i + 1
	}
	return end
}

// findChild: primo blocco con testo want (confronto senza maiuscole; per
// [[Agenti]] anche "Agenti") alla indentazione indent a partire da from fino a to.
func findChild(lines []string, from, to, indent int, want ...string) int {
	for i := from; i < to; i++ {
		if strings.TrimSpace(lines[i]) == "" || indentOf(lines[i]) != indent {
			continue
		}
		c, ok := blockContent(lines[i])
		if !ok {
			continue
		}
		for _, w := range want {
			if strings.EqualFold(c, w) {
				return i
			}
		}
	}
	return -1
}

// insertUnderAgent inserisce le righe del blocco (con '\n', indentazione
// relativa) come ultimi figli di [[Agenti]] > [[Agente flickr-sync]],
// creando le due intestazioni se mancano. Le righe esistenti non si toccano.
func insertUnderAgent(lines []string, block []string) []string {
	if n := len(lines); n > 0 && lines[n-1] == "" { // SplitAfter: coda vuota
		lines = lines[:n-1]
	}
	withNL := func(l string) string {
		if !strings.HasSuffix(l, "\n") {
			return l + "\n"
		}
		return l
	}
	pre := func(ind string, ls []string) []string {
		var out []string
		for _, l := range ls {
			out = append(out, ind+l)
		}
		return out
	}
	splice := func(at int, add []string) {
		if at > 0 {
			lines[at-1] = withNL(lines[at-1])
		}
		lines = append(lines[:at], append(add, lines[at:]...)...)
	}
	ag := findChild(lines, 0, len(lines), 0, agentiHead, "Agenti")
	if ag < 0 {
		add := append([]string{"- " + agentiHead + "\n", "\t- " + agentHead + "\n"}, pre("\t\t", block)...)
		splice(len(lines), add)
		return lines
	}
	end := subtreeEnd(lines, ag)
	me := findChild(lines, ag+1, end, indentOf(lines[ag])+1, agentHead)
	if me < 0 {
		add := append([]string{"\t- " + agentHead + "\n"}, pre("\t\t", block)...)
		splice(end, add)
		return lines
	}
	splice(subtreeEnd(lines, me), pre(lines[me][:indentOf(lines[me])]+"\t", block))
	return lines
}

// appendBlock scrive le righe del blocco nel journal di oggi (creandolo) sotto
// [[Agenti]] > [[Agente flickr-sync]].
func (r *Report) appendBlock(block ...string) error {
	if err := os.MkdirAll(r.JournalDir, 0o755); err != nil {
		return err
	}
	p := r.journalPath(r.now())
	var lines []string
	b, err := os.ReadFile(p)
	switch {
	case err == nil:
		lines = strings.SplitAfter(string(b), "\n")
	case !os.IsNotExist(err):
		return err
	}
	return rewrite(p, strings.Join(insertUnderAgent(lines, block), ""))
}

var (
	propLine = regexp.MustCompile(`^[ \t]+[^\s:]+:: `)
	// Righe di :LOGBOOK: che Logseq aggiunge quando si usa il timer su un
	// blocco (":LOGBOOK:", "CLOCK: [...]", ":END:"): di norma stanno dopo le
	// proprieta', ma possono trovarsi fra la prima riga e le proprieta'.
	logbookLine = regexp.MustCompile(`^[ \t]+(:LOGBOOK:|:END:|CLOCK: )`)
	headLine    = regexp.MustCompile(`^([ \t]*- )(TODO|DOING|DONE) `)
)

// keyLine e' il contenuto del figlio che porta la chiave del blocco attivita'.
func keyLine(key, cmd string) string {
	if cmd == "" {
		return "chiave `" + key + "`"
	}
	return "chiave `" + key + "` · comando: " + cmd
}

// isKeyLine: l (riga indentata) e' il figlio chiave di key.
func isKeyLine(l, key string) bool {
	c, ok := blockContent(l)
	if !ok || l == strings.TrimLeft(l, " \t") {
		return false
	}
	return c == keyLine(key, "") || strings.HasPrefix(c, keyLine(key, "")+" · ")
}

// isAnyKeyLine: l e' un figlio chiave (di qualunque chiave).
func isAnyKeyLine(l string) bool {
	c, ok := blockContent(l)
	return ok && strings.HasPrefix(c, "chiave `")
}

// found e' un blocco attivita' esistente.
type found struct {
	path   string
	lines  []string // con i '\n'
	head   int      // indice della prima riga del blocco
	marker string
}

// find cerca il blocco piu' recente con chiave key (oggi, poi a ritroso per
// lookback giorni; nel file vince l'ultimo). La chiave e' il figlio
// "- chiave `key` ..." (o, nei vecchi blocchi, la proprieta' "flickr-sync::
// key") di un blocco "- TODO|DOING|DONE ..." di un livello sopra; risalendo si
// saltano proprieta' e righe :LOGBOOK: di Logseq (vedi logbookLine).
func (r *Report) find(key string) (*found, error) {
	legacy := "flickr-sync:: " + key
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
			child := isKeyLine(l, key)
			if !child && (l == strings.TrimLeft(l, " \t") || strings.TrimSpace(l) != legacy) {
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
			if child && indentOf(lines[h]) != indentOf(l)-1 {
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
	return r.TaskTree(key, marker, text, cmd, nil)
}

// TaskTree: come Task, con blocchi figli (una riga di testo ciascuno) scritti
// dopo il figlio chiave.
func (r *Report) TaskTree(key, marker, text, cmd string, children []string) error {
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
	block := []string{
		fmt.Sprintf("- %s flickr-sync: %s\n", marker, text),
		"\t- " + keyLine(key, cmd) + "\n",
	}
	for _, c := range children {
		block = append(block, "\t- "+c+"\n")
	}
	return r.appendBlock(block...)
}

// Retask: come Task, ma se il blocco aperto di key ha un testo diverso (es.
// il conteggio dei casi da approvare) lo chiude (DONE, solo il marcatore) e
// ne appende uno nuovo col testo aggiornato.
func (r *Report) Retask(key, marker, text, cmd string) error {
	return r.RetaskTree(key, marker, text, cmd, nil)
}

// openChildren: testi dei blocchi figli diretti del blocco f, escluso il figlio chiave.
func (f *found) openChildren() []string {
	end := subtreeEnd(f.lines, f.head)
	var out []string
	for i := f.head + 1; i < end; i++ {
		if c, ok := blockContent(f.lines[i]); ok && indentOf(f.lines[i]) == indentOf(f.lines[f.head])+1 && !isAnyKeyLine(f.lines[i]) {
			out = append(out, c)
		}
	}
	return out
}

// RetaskTree: Retask con blocchi figli; anche una lista di figli diversa
// (stesso conteggio, casi diversi) chiude il blocco e ne apre uno nuovo. La
// lista di un blocco chiuso non si modifica mai.
func (r *Report) RetaskTree(key, marker, text, cmd string, children []string) error {
	f, err := r.find(key)
	if err != nil {
		return err
	}
	if f != nil && f.marker != "DONE" {
		head := strings.TrimRight(f.lines[f.head], "\r\n")
		m := headLine.FindStringSubmatchIndex(head)
		if f.marker != marker || head[m[1]:] != "flickr-sync: "+text ||
			strings.Join(f.openChildren(), "\n") != strings.Join(children, "\n") {
			if err := r.Task(key, "DONE", "", ""); err != nil {
				return err
			}
		}
	}
	return r.TaskTree(key, marker, text, cmd, children)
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

// autoAlbumsSummary: riga di riepilogo giornaliero degli album automatici
// (una sola riga al giorno, riscritta a ogni giro: senza link alle foto, che
// restano nel registro azioni, `flickr-sync log` e `flickr-sync undo`).
var autoAlbumsSummary = regexp.MustCompile("^([ \\t]*)- flickr-sync: album automatici: oggi tolte (\\d+) foto in (\\d+) gir[oi] \\(azion[ei] #([^ ,–]+)(?:–#([^ ,]+))?,")

func autoAlbumsSummaryLine(n, giri int, first, last string) string {
	g, az := "giri", "azioni #"+first+"–#"+last
	if giri == 1 {
		g, az = "giro", "azione #"+first
	}
	return fmt.Sprintf("- flickr-sync: album automatici: oggi tolte %d foto in %d %s (%s, undo di un giro: `flickr-sync undo <azione>`)", n, giri, g, az)
}

// autoAlbumsJournal: un giro eseguito (anche a meta') aggiorna il riepilogo
// del giorno; un annullamento scrive una riga breve, senza link.
func (r *Report) autoAlbumsJournal(a store.Action) error {
	n := doneCount(a)
	switch a.Status {
	case "undone", "undo_partial":
		txt := fmt.Sprintf("- flickr-sync: album automatici: rimesse %d foto (annullata azione #%s)", len(a.Steps)-n, a.ID)
		if a.Status == "undo_partial" {
			txt = fmt.Sprintf("- flickr-sync: album automatici: annullamento interrotto a metà, %d foto ancora da rimettere (azione #%s, `flickr-sync undo %s`)", n, a.ID, a.ID)
		}
		return r.appendBlock(txt + "\n")
	}
	if n == 0 {
		return nil
	}
	p := r.journalPath(r.now())
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := strings.SplitAfter(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		m := autoAlbumsSummary.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		var tot, giri int
		fmt.Sscan(m[2], &tot)
		fmt.Sscan(m[3], &giri)
		nl := ""
		if strings.HasSuffix(lines[i], "\n") {
			nl = "\n"
		}
		lines[i] = m[1] + autoAlbumsSummaryLine(tot+n, giri+1, m[4], a.ID) + nl
		return rewrite(p, strings.Join(lines, ""))
	}
	return r.appendBlock(autoAlbumsSummaryLine(n, 1, a.ID, a.ID) + "\n")
}

func doneCount(a store.Action) int {
	n := 0
	for _, st := range a.Steps {
		if st.Done {
			n++
		}
	}
	return n
}
