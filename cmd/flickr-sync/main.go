// Command flickr-sync allinea Flickr alle foto modificate in Google Foto
// (file Syncthing in ~/Inbox/Pixello DCIM), in modo reversibile, con una coda
// di decisioni che l'utente risolve (anche tramite Claude) dalla CLI.
//
// Output testuale stabile, una riga per caso, campi separati da due spazi.
// Codici di uscita: 0 ok, 1 errore, 2 autenticazione Flickr, 3 altra istanza.
package main

import (
	"context"
	"crypto/md5"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/execute"
	"flickrsync/internal/exifdate"
	"flickrsync/internal/flickr"
	"flickrsync/internal/local"
	"flickrsync/internal/report"
	"flickrsync/internal/store"
	"flickrsync/internal/visual"
)

const (
	exitErr    = 1
	exitAuth   = 2
	exitLocked = 3

	msgLocked = "un'altra istanza di flickr-sync è in esecuzione"
	purgeKey  = "purge"
	purgeAge  = 30 * 24 * time.Hour

	approveKey       = "approve"
	statusNothingYet = "nothing-yet"
	// L'app Flickr puo' caricare le foto con mesi di ritardo: un caso senza
	// foto su Flickr resta nothing-yet per nothingYetDays giorni dalla mtime
	// del file (FLICKRSYNC_NOTHING_YET_DAYS per cambiarlo). Nella prima
	// settimana si ricontrolla a ogni scan, poi una volta al giorno: ogni
	// controllo e' una ricerca su Flickr.
	nothingYetDays   = 120
	nothingYetEnv    = "FLICKRSYNC_NOTHING_YET_DAYS"
	nothingYetFresh  = 7 * 24 * time.Hour
	nothingYetEvery  = 24 * time.Hour
	reasonExpiredTag = " (nessun caricamento entro "
	reasonUserSkip   = "saltato dall'utente"
	reasonVanished   = "file locale sparito"
)

const usage = `uso: flickr-sync [--root DIR] [--source DIR] [--journal-dir DIR] <comando> [argomenti]

comandi:
  scan [--backlog] [--limit N]          rileva le modifiche locali e valuta i casi
                                        (--limit: al massimo N foto con eventi per run)
  plan                                  casi pending, wait, nothing-yet e ask
  pending                               solo i casi ask (decisioni in attesa)
  show <caso>                           dettaglio di un caso
  approve <caso>... | approve --next N  esegue casi pending (manual/auto)
  decide <caso> keep-copy|replace-original|skip
  undo <azione>                         annulla un'azione
  retry <caso>                          rivaluta un caso (anche done/undone/skipped)
  log [N]                               ultime N azioni (default 20)
  mode [dry-run|manual|auto]            mostra o imposta la modalità
  purge [--older-than 30d] [--yes]      elenca (o cancella) le foto nel cestino
  albums-cleanup [--yes]                elenca (o esegue) le foto cestinate da togliere
  auto-albums [--yes] [--limit N]       elenca (o toglie) le foto negli album dell'app
                                        ("Auto caricamento", "Auto Upload"); in mode auto
                                        lo fa anche ogni scan, al massimo 100 per giro
                                        dagli album della foto che resta e da mettere
                                        nell'album "Cestino flickr-sync" (azioni già fatte)
  trash-page                            rigenera cestino.html (cestino: perché, cosa si è tenuto, undo)
  status                                modalità, conteggi, permessi del token
`

type app struct {
	stdout, stderr io.Writer
	now            func() time.Time
	newClient      func() (*flickr.Client, error)
	notify         func(title, body string) error
	home           string

	root, source, journalDir string
	st                       *store.Store
	rep                      *report.Report
	fc                       *flickr.Client
	nothingYetMax            time.Duration
}

// nothingYetWindow: finestra di attesa dei casi nothing-yet, da
// FLICKRSYNC_NOTHING_YET_DAYS (giorni interi > 0) o nothingYetDays.
func nothingYetWindow() (time.Duration, error) {
	days := nothingYetDays
	if v := os.Getenv(nothingYetEnv); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("%s=%q: servono giorni interi maggiori di 0", nothingYetEnv, v)
		}
		days = n
	}
	return time.Duration(days) * 24 * time.Hour, nil
}

// expiredNothing: caso chiuso perche' nessuna foto e' arrivata su Flickr in
// tempo, ma il file e' ancora dentro la finestra attuale (che e' stata
// allungata): torna a essere ricontrollato.
func (a *app) expiredNothing(c store.CaseRec) bool {
	return c.Status == "skipped" && c.Decision.Kind == decide.Nothing && c.Decision.Row == 0 &&
		strings.Contains(c.Decision.Reason, reasonExpiredTag) &&
		c.Live != nil && a.now().Sub(c.Live.Event.File.ModTime) < a.nothingYetMax
}

// nothingYetDue: nella prima settimana dalla mtime sempre; dopo, solo se
// l'ultima valutazione ha almeno 24 ore.
func (a *app) nothingYetDue(c store.CaseRec) bool {
	if c.Live == nil || a.now().Sub(c.Live.Event.File.ModTime) < nothingYetFresh {
		return true
	}
	return a.now().Sub(c.Updated) >= nothingYetEvery
}

func main() {
	home, _ := os.UserHomeDir()
	// notify nil: lo sceglie run dopo --env-file (Telegram se configurato)
	a := &app{stdout: os.Stdout, stderr: os.Stderr, now: time.Now, newClient: flickr.NewFromEnv, home: home}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := a.run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

// codeErr porta un codice di uscita specifico.
type codeErr struct {
	code int
	msg  string
}

func (e *codeErr) Error() string { return e.msg }

func fail(format string, args ...any) error {
	return &codeErr{exitErr, fmt.Sprintf(format, args...)}
}

// isAuth: errore di autenticazione Flickr (codici 95-100), anche dentro
// PermanentError o altri wrap.
func isAuth(err error) bool {
	var ae *flickr.APIError
	return errors.As(err, &ae) && ae.Code >= 95 && ae.Code <= 100
}

func (a *app) run(ctx context.Context, args []string) int {
	gf := flag.NewFlagSet("flickr-sync", flag.ContinueOnError)
	gf.SetOutput(a.stderr)
	gf.Usage = func() { fmt.Fprint(a.stderr, usage) }
	gf.StringVar(&a.root, "root", filepath.Join(a.home, ".local/share/flickr-sync"), "cartella di stato")
	gf.StringVar(&a.source, "source", filepath.Join(a.home, "Inbox/Pixello DCIM"), "cartella Syncthing delle foto")
	gf.StringVar(&a.journalDir, "journal-dir", filepath.Join(a.home, "Documenti/Logseq/journals"), "cartella journal Logseq")
	envFile := gf.String("env-file", "", "file KEY=valore da caricare nell'ambiente (secret swarm)")
	if err := gf.Parse(args); err != nil {
		return exitErr
	}
	if *envFile != "" {
		if err := loadEnvFile(*envFile); err != nil {
			fmt.Fprintf(a.stderr, "flickr-sync: %v\n", err)
			return exitErr
		}
	}
	if a.notify == nil {
		a.notify = report.NotifySend
		if tok, chat := os.Getenv("TELEGRAM_BOT_TOKEN"), os.Getenv("TELEGRAM_CHAT_ID"); tok != "" && chat != "" {
			a.notify = report.Telegram(report.TelegramAPI, tok, chat, nil)
		}
	}
	rest := gf.Args()
	if len(rest) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitErr
	}
	cmd, cargs := rest[0], rest[1:]

	type command struct {
		fn   func(context.Context, []string) error
		lock bool
	}
	cmds := map[string]command{
		"status":  {a.cmdStatus, false},
		"plan":    {a.cmdPlan, false},
		"pending": {a.cmdPending, false},
		"show":    {a.cmdShow, false},
		"log":     {a.cmdLog, false},
		"scan":    {a.cmdScan, true},
		"approve": {a.cmdApprove, true},
		"decide":  {a.cmdDecide, true},
		"undo":    {a.cmdUndo, true},
		"retry":   {a.cmdRetry, true},
		"mode":    {a.cmdMode, true},
		"purge":   {a.cmdPurge, true},

		"albums-cleanup": {a.cmdAlbumsCleanup, true},
		"auto-albums":    {a.cmdAutoAlbums, true},
		"trash-page":     {a.cmdTrashPage, true},
	}
	c, ok := cmds[cmd]
	if !ok {
		fmt.Fprintf(a.stderr, "flickr-sync: comando sconosciuto %q\n%s", cmd, usage)
		return exitErr
	}

	w, err := nothingYetWindow()
	if err != nil {
		fmt.Fprintf(a.stderr, "flickr-sync: %v\n", err)
		return exitErr
	}
	a.nothingYetMax = w
	st, err := store.Open(a.root)
	if err != nil {
		fmt.Fprintf(a.stderr, "flickr-sync: %v\n", err)
		return exitErr
	}
	a.st = st
	a.rep = &report.Report{JournalDir: a.journalDir, Notify: a.notify, Now: a.now, Store: st, Log: a.stderr}
	if c.lock {
		unlock, err := st.Lock()
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintln(a.stderr, msgLocked)
			return exitLocked
		}
		if err != nil {
			fmt.Fprintf(a.stderr, "flickr-sync: lock: %v\n", err)
			return exitErr
		}
		defer unlock()
	}
	if err := c.fn(ctx, cargs); err != nil {
		if isAuth(err) {
			a.rep.AuthError()
			fmt.Fprintf(a.stderr, "flickr-sync: errore di autenticazione Flickr: %v\n", err)
			return exitAuth
		}
		fmt.Fprintf(a.stderr, "flickr-sync: %v\n", err)
		if cmd == "scan" { // giro automatico: nessuno guarda l'uscita
			a.rep.Error(err.Error())
		}
		var ce *codeErr
		if errors.As(err, &ce) {
			return ce.code
		}
		return exitErr
	}
	return 0
}

func (a *app) client() (*flickr.Client, error) {
	if a.fc != nil {
		return a.fc, nil
	}
	c, err := a.newClient()
	if err != nil {
		return nil, fail("credenziali Flickr: %v", err)
	}
	a.fc = c
	return c, nil
}

func (a *app) executor() (*execute.Executor, error) {
	fc, err := a.client()
	if err != nil {
		return nil, err
	}
	return &execute.Executor{F: fc, S: a.st, R: a.rep, Now: a.now}, nil
}

func (a *app) out(format string, args ...any) { fmt.Fprintf(a.stdout, format+"\n", args...) }
func (a *app) warn(format string, args ...any) {
	fmt.Fprintf(a.stderr, "flickr-sync: "+format+"\n", args...)
}

func (a *app) findCase(id string) (store.CaseRec, error) {
	cs, err := a.st.Cases()
	if err != nil {
		return store.CaseRec{}, err
	}
	for _, c := range cs {
		if c.ID == id {
			return c, nil
		}
	}
	return store.CaseRec{}, fail("caso %s non trovato", id)
}

// ---- formattazione ----

func kindSlug(k decide.Kind) string {
	switch k {
	case decide.Nothing:
		return "nulla"
	case decide.Wait:
		return "attesa"
	case decide.ReplaceOriginal:
		return "sostituisci-originale"
	case decide.KeepCopyTrashOriginal:
		return "tieni-copia"
	case decide.ReplaceOriginalTrashCopy:
		return "sostituisci-originale-cestina-copia"
	case decide.Ask:
		return "chiedi"
	}
	return "?"
}

func rowStr(r int) string {
	if r == 0 {
		return "riga -"
	}
	return "riga " + strconv.Itoa(r)
}

func privacyStr(p flickr.Privacy) string {
	switch {
	case p.Public:
		return "pubblica"
	case p.Friend && p.Family:
		return "amici+famiglia"
	case p.Friend:
		return "amici"
	case p.Family:
		return "famiglia"
	}
	return "privata"
}

func hasTagPrefix(s flickr.Snapshot, prefix string) bool {
	for _, t := range s.Tags {
		if strings.HasPrefix(strings.ToLower(t.Raw), prefix) {
			return true
		}
	}
	return false
}

// photoBrief: "<id> (v12 f1 c0, pubblica)"; statistiche extra e flag solo se presenti.
func photoBrief(s flickr.Snapshot) string {
	if s.Partial {
		return s.ID + " (non letta)"
	}
	st := s.Stats
	b := fmt.Sprintf("v%d f%d c%d", st.Views, st.Faves, st.Comments)
	for _, x := range []struct {
		k string
		n int
	}{{"n", st.Notes}, {"p", st.People}, {"a", st.Albums}, {"g", st.Groups}} {
		if x.n > 0 {
			b += fmt.Sprintf(" %s%d", x.k, x.n)
		}
	}
	b += ", " + privacyStr(s.Privacy)
	if hasTagPrefix(s, "guard:") {
		b += ", guard"
	}
	if hasTagPrefix(s, "flickrsync:trash=") {
		b += ", cestino"
	}
	return s.ID + " (" + b + ")"
}

func copyNums(live *decide.Case) []int {
	var nums []int
	for n := range live.Copies {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	return nums
}

// caseLine: una riga stabile per caso.
func caseLine(c store.CaseRec) string {
	reason := strings.Join(strings.Fields(c.Decision.Reason), " ")
	if reason == "" {
		reason = "-"
	}
	parts := []string{c.ID, c.Status, rowStr(c.Decision.Row), kindSlug(c.Decision.Kind), reason}
	if c.Live != nil {
		for _, o := range c.Live.Originals {
			parts = append(parts, "orig="+photoBrief(o))
		}
		for _, n := range copyNums(c.Live) {
			for _, s := range c.Live.Copies[n] {
				parts = append(parts, fmt.Sprintf("copia~%d=%s", n, photoBrief(s)))
			}
		}
	}
	return strings.Join(parts, "  ")
}

// mainPhoto: la foto da linkare per il caso (originale, se no la copia piu' alta).
func mainPhoto(live *decide.Case) string {
	if live == nil {
		return ""
	}
	if len(live.Originals) > 0 {
		return live.Originals[0].ID
	}
	nums := copyNums(live)
	for i := len(nums) - 1; i >= 0; i-- {
		if ss := live.Copies[nums[i]]; len(ss) > 0 {
			return ss[0].ID
		}
	}
	return ""
}

func caseLink(c store.CaseRec) string {
	if id := mainPhoto(c.Live); id != "" {
		return "[" + c.Base + "](" + report.PhotoURL(id) + ")"
	}
	return "[" + c.Base + "]"
}

// ---- comandi di lettura ----

func (a *app) cmdStatus(ctx context.Context, args []string) error {
	cs, err := a.st.Cases()
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, c := range cs {
		counts[c.Status]++
	}
	a.out("modalità: %s", a.st.Mode())
	var parts []string
	for _, s := range []string{"pending", "wait", statusNothingYet, "ask", "done", "partial", "undone", "undo_partial", "skipped"} {
		parts = append(parts, fmt.Sprintf("%s=%d", s, counts[s]))
	}
	a.out("casi: %s", strings.Join(parts, " "))
	acts, err := a.st.Actions()
	if err != nil {
		a.out("azioni: illeggibili (%v)", err)
	} else {
		a.out("azioni: %d", len(acts))
	}
	if n, _ := a.st.ActionsCorrupt(); n > 0 {
		a.out("attenzione: ultima riga del log azioni troncata e ignorata")
	}
	fc, err := a.client()
	if err != nil {
		a.out("permessi token: non disponibili (%v)", err)
		return nil
	}
	perms, err := fc.CheckPerms(ctx)
	if err != nil {
		a.out("permessi token: non disponibili (%v)", err)
		return nil
	}
	a.out("permessi token: %s", perms)
	return nil
}

func (a *app) listCases(statuses ...string) error {
	cs, err := a.st.Cases()
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, s := range statuses {
		want[s] = true
	}
	n := 0
	for _, c := range cs {
		if want[c.Status] {
			a.out("%s", caseLine(c))
			n++
		}
	}
	if n == 0 {
		a.out("nessun caso")
	}
	return nil
}

func (a *app) cmdPlan(_ context.Context, args []string) error {
	return a.listCases("pending", "wait", statusNothingYet, "ask")
}

func (a *app) cmdPending(_ context.Context, args []string) error {
	return a.listCases("ask")
}

func (a *app) cmdShow(_ context.Context, args []string) error {
	if len(args) != 1 {
		return fail("uso: show <caso>")
	}
	c, err := a.findCase(args[0])
	if err != nil {
		return err
	}
	a.out("caso: %s", c.ID)
	a.out("stato: %s", c.Status)
	a.out("decisione: %s  %s  %s", rowStr(c.Decision.Row), kindSlug(c.Decision.Kind), c.Decision.Reason)
	if c.ActionID != "" {
		line := "azione: " + c.ActionID
		if x, err := a.st.Action(c.ActionID); err == nil {
			line += " (" + x.Status + ")"
			if interruptedStatus(x.Status) {
				line += fmt.Sprintf(" — interrotta a metà: annullarla con `flickr-sync undo %s`", x.ID)
			}
		}
		a.out("%s", line)
	}
	if c.AfterUndo {
		a.out("dopo annullamento: sì — resta da decidere a mano (`flickr-sync retry %s` per rivalutarlo)", c.ID)
	}
	if !c.Updated.IsZero() {
		a.out("aggiornato: %s", c.Updated.Local().Format("2006-01-02 15:04"))
	}
	if c.Live == nil {
		return nil
	}
	f := c.Live.Event.File
	a.out("evento: %s  file: %s  mtime: %s", c.Live.Event.Kind, f.Path, f.ModTime.Local().Format("2006-01-02 15:04"))
	if c.Live.DupCheck != "" {
		a.out("titolo doppio: %s", c.Live.DupCheck)
	}
	show := func(label string, s flickr.Snapshot) {
		if s.Partial {
			a.out("%s  %s  %q  non letta (solo ricerca)  %s", label, s.ID, s.Title, report.PhotoURL(s.ID))
			return
		}
		var tags []string
		for _, t := range s.Tags {
			tags = append(tags, t.Raw)
		}
		geo := "no"
		if s.Geo != nil {
			geo = "sì"
		}
		st := s.Stats
		albums := fmt.Sprint(st.Albums)
		if auto := len(s.Albums) - st.Albums; auto > 0 {
			albums += " (+auto)"
		}
		a.out("%s  %s  %q  %s  viste=%d preferiti=%d commenti=%d note=%d persone=%d album=%s gruppi=%d  geo=%s  tag=%s  %s",
			label, s.ID, s.Title, privacyStr(s.Privacy), st.Views, st.Faves, st.Comments, st.Notes, st.People,
			albums, st.Groups, geo, strings.Join(tags, ","), report.PhotoURL(s.ID))
	}
	if len(c.Live.Originals) == 0 {
		a.out("orig  nessuna foto su Flickr")
	}
	for _, o := range c.Live.Originals {
		show("orig", o)
	}
	for _, n := range copyNums(c.Live) {
		for _, s := range c.Live.Copies[n] {
			show(fmt.Sprintf("copia~%d", n), s)
		}
	}
	return nil
}

func (a *app) cmdLog(_ context.Context, args []string) error {
	n := 20
	if len(args) > 1 {
		return fail("uso: log [N]")
	}
	if len(args) == 1 {
		v, err := strconv.Atoi(args[0])
		if err != nil || v < 1 {
			return fail("N non valido: %q", args[0])
		}
		n = v
	}
	acts, err := a.st.Actions()
	if err != nil {
		return err
	}
	if len(acts) > n {
		acts = acts[len(acts)-n:]
	}
	if len(acts) == 0 {
		a.out("nessuna azione")
	}
	for _, x := range acts {
		var steps []string
		for _, s := range x.Steps {
			mark := "ok"
			if !s.Done {
				mark = "--"
			}
			steps = append(steps, fmt.Sprintf("%s:%s(%s)", s.Op, s.PhotoID, mark))
		}
		line := fmt.Sprintf("%s  %s  %s  %s  %s", x.ID, x.CaseID, x.Status, x.At.Local().Format("2006-01-02 15:04"), strings.Join(steps, " "))
		if x.MotionNote {
			line += "  motion-photo"
		}
		a.out("%s", line)
	}
	return nil
}

// ---- valutazione dei casi ----

func statusFor(k decide.Kind) string {
	switch k {
	case decide.Ask:
		return "ask"
	case decide.Wait:
		return "wait"
	case decide.Nothing:
		return "skipped"
	}
	return "pending"
}

// userSkipped: caso saltato con `decide skip` (mai riaperto da scan); gli
// altri skipped sono decisioni dell'agente e una modifica nuova li riapre.
func userSkipped(c store.CaseRec) bool {
	return c.Status == "skipped" && c.Decision.Reason == reasonUserSkip
}

// eventFor: evento per un file locale; una ~N e' sempre una copia comparsa
// (mai "originale riscritto"), anche quando e' il file a essere riscritto.
func eventFor(f local.File) local.Event {
	if f.Name.Copy > 0 {
		return local.Event{Kind: local.CopyAppeared, File: f}
	}
	return local.Event{Kind: local.Rewritten, File: f}
}

// isNewEvent: ev e' una modifica successiva a quella gia' trattata nel caso
// c (copia ~N piu' alta, stesso file con size/mtime diversi, o altro file
// noto in files.json che e' cambiato).
func isNewEvent(ev local.Event, c store.CaseRec, prev map[string]local.FileState) bool {
	if c.Live == nil {
		return true
	}
	rec := c.Live.Event.File
	if ev.File.Name.Copy > rec.Name.Copy {
		return true
	}
	if ev.File.Path == rec.Path {
		return ev.File.Size != rec.Size || !ev.File.ModTime.Equal(rec.ModTime)
	}
	p, ok := prev[ev.File.Path]
	return ok && (p.Size != ev.File.Size || !p.ModTime.Equal(ev.File.ModTime))
}

// buildLive legge da Flickr originali e copie del caso (una ricerca + uno
// Snapshot per foto).
func (a *app) buildLive(ctx context.Context, base string, ev local.Event) (decide.Case, error) {
	fc, err := a.client()
	if err != nil {
		return decide.Case{}, err
	}
	origs, copies, err := fc.FindByBase(ctx, base, ev.File.Name.Taken)
	if err != nil {
		return decide.Case{}, fmt.Errorf("ricerca su Flickr: %w", err)
	}
	live := decide.Case{Event: ev, LocalCopyMTime: ev.File.ModTime, Now: a.now(), Copies: map[int][]flickr.Snapshot{}}
	if len(origs) == 0 {
		// Senza originale Decide guarda solo se le copie ci sono (riga 6 o
		// "niente ancora"): nessuno Snapshot, la chiave API e' condivisa.
		for n, ps := range copies {
			for _, p := range ps {
				live.Copies[n] = append(live.Copies[n], flickr.Snapshot{ID: p.ID, Title: p.Title, Uploaded: p.Uploaded, Partial: true})
			}
		}
		return live, nil
	}
	for _, p := range origs {
		s, err := fc.Snapshot(ctx, p.ID)
		if err != nil {
			return decide.Case{}, fmt.Errorf("lettura foto %s: %w", p.ID, err)
		}
		live.Originals = append(live.Originals, s)
	}
	for n, ps := range copies {
		for _, p := range ps {
			s, err := fc.Snapshot(ctx, p.ID)
			if err != nil {
				return decide.Case{}, fmt.Errorf("lettura foto %s: %w", p.ID, err)
			}
			live.Copies[n] = append(live.Copies[n], s)
		}
	}
	if err := a.dupCheck(ctx, fc, &live); err != nil {
		return decide.Case{}, err
	}
	return live, nil
}

// dupCheck: con 2 foto con lo stesso titolo (Google Foto "Salva" ricaricato
// come foto nuova) confronta l'md5 dell'originale scaricato di ognuna con
// quello del file locale e, se ne combacia esattamente una, la candida a
// live.DupCopyID (la copia modificata). La candidata diventa DupCopyID solo
// se passano anche i controlli sulle date EXIF (dupDates); altrimenti il
// caso va in ask col motivo in live.DupCheck. Solo per i titoli doppi
// (decide.DupCandidates): nessun download negli altri casi.
func (a *app) dupCheck(ctx context.Context, fc *flickr.Client, live *decide.Case) error {
	cands, note := decide.DupCandidates(*live)
	live.DupCopyID, live.DupCheck = "", note
	if len(cands) == 0 {
		return nil
	}
	locBytes, err := os.ReadFile(live.Event.File.Path)
	if err != nil {
		return fmt.Errorf("md5 file locale: %w", err)
	}
	loc := md5.Sum(locBytes)
	var match []string
	files := map[string][]byte{}
	for _, s := range cands {
		b, err := fc.DownloadOriginal(ctx, s)
		if err != nil {
			return fmt.Errorf("download originale %s per md5: %w", s.ID, err)
		}
		files[s.ID] = b
		if md5.Sum(b) == loc {
			match = append(match, s.ID)
		}
	}
	switch len(match) {
	case 0:
		live.DupCheck = "md5: nessuna foto uguale al file locale"
	case 1:
		keep := match[0]
		other := cands[0].ID
		if other == keep {
			other = cands[1].ID
		}
		dk, do, dl := exifdate.Read(files[keep]), exifdate.Read(files[other]), exifdate.Read(locBytes)
		ok, why := dupDates(dk, do, dl)
		live.DupCheck = fmt.Sprintf("md5: %s uguale al file locale; %s [copia %s: %s; altra %s: %s; locale: %s]",
			keep, why, keep, fmtDates(dk), other, fmtDates(do), fmtDates(dl))
		if ok {
			live.DupCopyID = keep
		}
	default:
		live.DupCheck = fmt.Sprintf("md5: %d foto uguali al file locale", len(match))
	}
	return nil
}

func fmtDates(d exifdate.Dates) string {
	f := func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.Format("2006-01-02 15:04:05")
	}
	return "scatto " + f(d.Original) + " modifica " + f(d.Modify)
}

// dupDates: controlli EXIF sulla coppia (keeper = la foto con md5 uguale al
// locale, other = l'altra). Passa solo se (1) stesso scatto: DateTimeOriginal
// uguale al secondo fra keeper, altra e file locale; (2) il keeper e' stato
// modificato dopo lo scatto (ModifyDate > DateTimeOriginal); (3) l'altra non
// e' stata modificata dopo il keeper (ModifyDate other <= keeper). Date
// mancanti = fallimento. Si usano apposta le date EXIF e NON `lastupdate` di
// Flickr: quello cambia a ogni modifica di metadati o tag (es. i tag del
// motion-scanner) e non dice se l'immagine e' stata editata.
func dupDates(keep, other, loc exifdate.Dates) (bool, string) {
	if keep.Original.IsZero() || other.Original.IsZero() || loc.Original.IsZero() ||
		keep.Modify.IsZero() || other.Modify.IsZero() {
		return false, "data EXIF mancante (DateTimeOriginal o ModifyDate)"
	}
	if !keep.Original.Equal(other.Original) || !keep.Original.Equal(loc.Original) {
		return false, "DateTimeOriginal diverso fra le foto o il file locale"
	}
	if !keep.Modify.After(keep.Original) {
		return false, "ModifyDate non successiva allo scatto: la copia non risulta modificata"
	}
	if other.Modify.After(keep.Modify) {
		return false, "ModifyDate dell'altra foto piu' recente della copia: qualcuno l'ha modificata dopo"
	}
	return true, "date EXIF ok"
}

func md5File(path string) ([md5.Size]byte, error) {
	var sum [md5.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// evaluate valuta (o rivaluta) il caso base per l'evento ev, lo salva e
// aggiorna il blocco attivita' nel journal. forceAsk: modifica nuova dopo
// un'azione annullata o parziale, il caso va comunque in ask (mai eseguito
// in automatico).
func (a *app) evaluate(ctx context.Context, base string, ev local.Event, old *store.CaseRec, forceAsk bool) (store.CaseRec, error) {
	live, err := a.buildLive(ctx, base, ev)
	if err != nil {
		return store.CaseRec{}, err
	}
	d := decide.Decide(live)
	if ev.Kind == local.Rewritten && d.Kind == decide.ReplaceOriginal {
		d, err = a.checkRewritten(ctx, ev, live, d)
		if err != nil {
			return store.CaseRec{}, err
		}
	}
	status := statusFor(d.Kind)
	if d.Kind == decide.Nothing && d.Row == 0 {
		// ne' originale ne' copia (o originale riscritto non presente) su
		// Flickr: forse non ancora caricati, si riprova per a.nothingYetMax.
		if a.now().Sub(ev.File.ModTime) < a.nothingYetMax {
			status = statusNothingYet
		} else {
			d.Reason += fmt.Sprintf("%s%d giorni)", reasonExpiredTag, int(a.nothingYetMax/(24*time.Hour)))
		}
	}
	afterUndo := false
	if old != nil && (forceAsk || old.AfterUndo) {
		actStatus := old.Status
		if x, err := a.st.Action(old.ActionID); err == nil {
			actStatus = x.Status
		}
		d.Reason = fmt.Sprintf("nuova modifica dopo l'azione %s (%s): serve una decisione; proposta: %s — %s",
			old.ActionID, actStatus, kindSlug(d.Kind), d.Reason)
		if interruptedStatus(actStatus) {
			d.Reason += fmt.Sprintf(" — azione %s interrotta a metà: annullarla con `flickr-sync undo %s`, poi `flickr-sync retry %s`",
				old.ActionID, old.ActionID, base)
		}
		d.Kind, status = decide.Ask, "ask"
		afterUndo = true
	}
	rec := store.CaseRec{ID: base, Base: base, Status: status, Decision: d, Live: &live, Updated: a.now(), AfterUndo: afterUndo}
	prevStatus := ""
	if old != nil {
		rec.ActionID, prevStatus = old.ActionID, old.Status
	}
	if err := a.st.PutCase(rec); err != nil {
		return rec, err
	}
	a.caseTask(rec, prevStatus)
	return rec, nil
}

// checkRewritten: un originale riscritto non modificato dopo il caricamento
// (arretrato) o senza cambio visibile non si sostituisce.
func (a *app) checkRewritten(ctx context.Context, ev local.Event, live decide.Case, d decide.Decision) (decide.Decision, error) {
	for _, o := range live.Originals {
		if o.ID == d.ReplaceTarget && !o.Uploaded.IsZero() && !ev.File.ModTime.After(o.Uploaded) {
			return decide.Decision{Kind: decide.Nothing, Row: 7,
				Reason: "file locale non modificato dopo il caricamento su Flickr: nessun replace"}, nil
		}
	}
	same, err := a.sameAsFlickr(ctx, ev.File.Path, live, d.ReplaceTarget)
	if err != nil {
		return d, err
	}
	if same {
		return decide.Decision{Kind: decide.Nothing, Row: 7, Reason: "riscrittura senza cambio visibile: nessun replace"}, nil
	}
	return d, nil
}

// caseTask aggiorna il blocco attivita' del caso secondo lo stato. Se lo
// stato e' cambiato rispetto a prevStatus il blocco vecchio si chiude (DONE)
// e se ne apre uno nuovo col testo giusto.
func (a *app) caseTask(c store.CaseRec, prevStatus string) {
	var err error
	if x, ok := a.interruptedAction(c); ok && c.Status != "done" && c.Status != "undone" {
		// azione interrotta ancora da annullare: il blocco DOING resta aperto
		// (si chiude con undo o con un'esecuzione riuscita) e dice cosa fare.
		text := fmt.Sprintf("azione interrotta a metà su %s (azione #%s)", caseLink(c), x.ID)
		cmd := fmt.Sprintf("`flickr-sync undo %s` oppure `flickr-sync retry %s`", x.ID, c.ID)
		if x.Status == "undo_partial" || x.Status == "undoing" {
			text = fmt.Sprintf("annullamento interrotto a metà su %s (azione #%s)", caseLink(c), x.ID)
			cmd = fmt.Sprintf("`flickr-sync undo %s`", x.ID)
		}
		if c.Status == "ask" {
			text += " — poi decidere: " + c.Decision.Reason
		}
		if err := a.rep.SwitchTo(c.ID, "DOING", text, cmd); err != nil {
			a.warn("journal: %v", err)
		}
		return
	}
	if prevStatus != "" && prevStatus != c.Status {
		err = a.rep.Task(c.ID, "DONE", "", "")
	}
	cmd := fmt.Sprintf("`flickr-sync show %s` oppure /flickr-decisioni", c.ID)
	switch c.Status {
	case "ask":
		text := fmt.Sprintf("decidere su %s — %s", caseLink(c), c.Decision.Reason)
		if c.Decision.Row > 0 {
			text += fmt.Sprintf(" (riga %d)", c.Decision.Row)
		}
		err = errors.Join(err, a.rep.Task(c.ID, "TODO", text, cmd))
	case "wait":
		err = errors.Join(err, a.rep.Task(c.ID, "DOING", fmt.Sprintf("in attesa della copia su Flickr per %s — %s", caseLink(c), c.Decision.Reason),
			fmt.Sprintf("`flickr-sync show %s`", c.ID)))
	case statusNothingYet:
		err = errors.Join(err, a.rep.Task(c.ID, "DOING", fmt.Sprintf("in attesa che %s arrivi su Flickr — %s", caseLink(c), c.Decision.Reason),
			fmt.Sprintf("`flickr-sync show %s`", c.ID)))
	case "skipped", "done", "undone":
		err = errors.Join(err, a.rep.Task(c.ID, "DONE", "", ""))
	}
	if err != nil {
		a.warn("journal: %v", err)
	}
}

// interruptedStatus: azione rimasta a meta' (da annullare o rilanciare).
func interruptedStatus(st string) bool {
	switch st {
	case "partial", "running", "undoing", "undo_partial":
		return true
	}
	return false
}

// interruptedAction: l'azione registrata nel caso, se e' rimasta a meta'.
func (a *app) interruptedAction(c store.CaseRec) (store.Action, bool) {
	if c.ActionID == "" {
		return store.Action{}, false
	}
	x, err := a.st.Action(c.ActionID)
	if err != nil || !interruptedStatus(x.Status) {
		return store.Action{}, false
	}
	return x, true
}

// latestAction: l'azione piu' recente del caso (ok=false se nessuna).
func (a *app) latestAction(caseID string) (store.Action, bool, error) {
	acts, err := a.st.Actions()
	if err != nil {
		return store.Action{}, false, err
	}
	var last store.Action
	found := false
	for _, x := range acts {
		if x.CaseID == caseID {
			last, found = x, true
		}
	}
	return last, found, nil
}

// blockedByRunning: errore se l'ultima azione del caso e' rimasta "running"
// (processo ucciso a meta') o "undoing" (undo ucciso a meta').
func (a *app) blockedByRunning(caseID string) error {
	x, ok, err := a.latestAction(caseID)
	if err != nil {
		return err
	}
	switch {
	case !ok:
	case x.Status == "running":
		return fail("azione %s interrotta: usare flickr-sync undo %s o retry", x.ID, x.ID)
	case x.Status == "undoing":
		return fail("annullamento dell'azione %s interrotto: rilanciare flickr-sync undo %s", x.ID, x.ID)
	}
	return nil
}

// approveTask: in manual un solo TODO "approve" con i casi pronti (se il
// conteggio cambia, il vecchio blocco va DONE e se ne appende uno nuovo);
// DONE a zero.
func (a *app) approveTask() {
	cs, err := a.st.Cases()
	if err != nil {
		return
	}
	n := 0
	var kids []string
	for _, c := range cs {
		if c.Status == "pending" {
			n++
			kids = append(kids, report.ProposalLine(c))
		}
	}
	switch {
	case n == 0:
		err = a.rep.Task(approveKey, "DONE", "", "")
	case a.st.Mode() == store.ModeManual:
		err = a.rep.RetaskTree(approveKey, "TODO",
			fmt.Sprintf("%d foto modificate in Google Foto da allineare su Flickr (da approvare)", n),
			"`flickr-sync approve <case>…` oppure /flickr-decisioni", kids)
	}
	if err != nil {
		a.warn("journal: %v", err)
	}
}

func (a *app) sameAsFlickr(ctx context.Context, path string, live decide.Case, target string) (bool, error) {
	loc, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("lettura file locale: %w", err)
	}
	var snap *flickr.Snapshot
	for i := range live.Originals {
		if live.Originals[i].ID == target {
			snap = &live.Originals[i]
		}
	}
	if snap == nil {
		return false, fmt.Errorf("foto %s non trovata", target)
	}
	fc, err := a.client()
	if err != nil {
		return false, err
	}
	remote, err := fc.DownloadOriginal(ctx, *snap)
	if err != nil {
		return false, fmt.Errorf("download originale %s: %w", target, err)
	}
	same, err := visual.Same(loc, remote)
	if err != nil {
		return false, fmt.Errorf("confronto visivo: %w", err)
	}
	return same, nil
}

// refreshEvent ricarica dal disco il file dell'evento salvato nel caso.
func refreshEvent(c store.CaseRec) (local.Event, error) {
	if c.Live == nil || c.Live.Event.File.Path == "" {
		return local.Event{}, fmt.Errorf("caso %s senza file locale registrato", c.ID)
	}
	ev := c.Live.Event
	info, err := os.Stat(ev.File.Path)
	if err != nil {
		return local.Event{}, fmt.Errorf("file locale del caso %s: %w", c.ID, err)
	}
	ev.File.Size, ev.File.ModTime = info.Size(), info.ModTime()
	return eventFor(ev.File), nil
}

// better: nell'evento rappresentativo di una foto la copia ~N piu' alta
// vince su una riscrittura dell'originale.
// A parita' di ~N (stesso file in due alberi, es. Camera/ e radice) vince
// la mtime piu' recente, poi il path lessicograficamente ultimo: scelta
// deterministica che favorisce la modifica piu' nuova.
func better(ev, cur local.Event) bool {
	if ev.Kind != cur.Kind {
		return ev.Kind == local.CopyAppeared
	}
	return newerFile(ev.File, cur.File)
}

// newerFile: f batte cur per ~N, poi mtime, poi path.
func newerFile(f, cur local.File) bool {
	if f.Name.Copy != cur.Name.Copy {
		return f.Name.Copy > cur.Name.Copy
	}
	if !f.ModTime.Equal(cur.ModTime) {
		return f.ModTime.After(cur.ModTime)
	}
	return f.Path > cur.Path
}

func (a *app) countAsk() int {
	cs, err := a.st.Cases()
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range cs {
		if c.Status == "ask" {
			n++
		}
	}
	return n
}

// ---- scan ----

func (a *app) cmdScan(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	backlog := fs.Bool("backlog", false, "tratta tutti i file come arretrato")
	limit := fs.Int("limit", 0, "al massimo N foto con eventi in questo run (le altre al prossimo scan)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return fail("uso: scan [--backlog] [--limit N]")
	}
	limitSet := false
	fs.Visit(func(f *flag.Flag) { limitSet = limitSet || f.Name == "limit" })
	if limitSet && *limit < 1 {
		return fail("--limit deve essere almeno 1")
	}
	files, err := local.Scan(a.source)
	if err != nil {
		return fmt.Errorf("scansione %s: %w", a.source, err)
	}
	prev, err := a.st.Files()
	if err != nil {
		return err
	}
	var events []local.Event
	if *backlog || len(prev) == 0 {
		events = local.Backlog(files)
	} else {
		events = local.Diff(files, prev)
	}
	cases, err := a.st.Cases()
	if err != nil {
		return err
	}
	byID := map[string]store.CaseRec{}
	for _, c := range cases {
		byID[c.ID] = c
	}

	evs := map[string][]local.Event{}
	for _, ev := range events {
		ev = eventFor(ev.File) // una ~N riscritta resta una copia
		evs[ev.File.Name.Base] = append(evs[ev.File.Name.Base], ev)
	}
	todo := map[string]bool{}
	for b := range evs {
		todo[b] = true
	}
	// wait si rivaluta a ogni scan; nothing-yet (e i casi scaduti con una
	// finestra piu' corta) secondo nothingYetDue
	for _, c := range cases {
		switch {
		case c.Status == "wait":
			todo[c.ID] = true
		case c.Status == statusNothingYet || a.expiredNothing(c):
			if a.nothingYetDue(c) {
				todo[c.ID] = true
			}
		}
	}

	state := map[string]local.FileState{}
	for _, f := range files {
		state[f.Path] = local.FileState{Size: f.Size, ModTime: f.ModTime}
	}
	// evento non processato: lo stato del file torna come prima, cosi' il
	// prossimo scan lo ripropone (copia -> di nuovo "nuova"; originale ->
	// stato fittizio che Diff vede come riscrittura).
	retryLater := func(base string) {
		for _, ev := range evs[base] {
			f := ev.File
			switch {
			case f.Name.Copy > 0:
				if p, ok := prev[f.Path]; ok && !*backlog {
					state[f.Path] = p
				} else {
					delete(state, f.Path)
				}
			default:
				state[f.Path] = local.FileState{Size: -1}
			}
		}
	}

	bases := make([]string, 0, len(todo))
	for b := range todo {
		bases = append(bases, b)
	}
	sort.Strings(bases)
	evaluated, withEvents, deferred := 0, 0, 0
	var runPending []string
	for _, b := range bases {
		old, exists := byID[b]
		var op *store.CaseRec
		if exists {
			op = &old
		}
		var ev local.Event
		forceAsk := false
		switch {
		case exists && (old.Status == "wait" || old.Status == statusNothingYet || a.expiredNothing(old)) && len(evs[b]) == 0:
			e, err := refreshEvent(old)
			if errors.Is(err, os.ErrNotExist) {
				old.Status, old.Updated = "skipped", a.now()
				old.Decision = decide.Decision{Kind: decide.Nothing, Reason: reasonVanished}
				if err := a.st.PutCase(old); err != nil {
					return err
				}
				a.caseTask(old, op.Status)
				a.out("%s", caseLine(old))
				continue
			}
			if err != nil {
				a.warn("%v", err)
				continue
			}
			ev = e
		case exists && handled(old):
			if userSkipped(old) {
				continue
			}
			var news []local.Event
			for _, e := range evs[b] {
				if isNewEvent(e, old, prev) {
					news = append(news, e)
				}
			}
			if len(news) == 0 {
				continue // stesso evento gia' trattato: retry <caso> per rivalutarlo
			}
			ev = best(news)
			forceAsk = old.Status == "undone" || old.Status == "undo_partial" || old.Status == "partial"
		default:
			ev = best(evs[b])
		}
		if len(evs[b]) > 0 {
			if *limit > 0 && withEvents >= *limit {
				// oltre il limite: stato file non salvato, si ripresenta dopo
				retryLater(b)
				deferred++
				continue
			}
			withEvents++
		}
		rec, err := a.evaluate(ctx, b, ev, op, forceAsk)
		if err != nil {
			if isAuth(err) || ctx.Err() != nil {
				return err // stato file non salvato: tutto si ripresenta
			}
			a.warn("caso %s saltato: %v", b, err)
			retryLater(b)
			continue
		}
		evaluated++
		a.out("%s", caseLine(rec))
		if rec.Status == "pending" {
			runPending = append(runPending, b)
		}
	}

	executed := 0
	if a.st.Mode() == store.ModeAuto && len(runPending) > 0 {
		// solo i casi valutati in questo scan: i pending di prima (palestra)
		// restano da approvare a mano.
		n, err := a.executePending(ctx, runPending)
		executed = n
		if err != nil {
			if isAuth(err) || ctx.Err() != nil {
				a.rep.Batch(executed)
				return err
			}
			a.warn("%v", err)
		}
	}
	if err := a.st.SaveFiles(state); err != nil {
		return fmt.Errorf("salvataggio stato file: %w", err)
	}
	if a.st.Mode() == store.ModeAuto {
		if err := a.autoAlbumsStep(ctx); err != nil {
			if isAuth(err) || ctx.Err() != nil {
				a.rep.Batch(executed)
				return err
			}
			a.warn("album automatici: %v", err)
		}
	}
	if err := a.writeTrashPage(ctx); err != nil {
		a.warn("pagina del cestino: %v", err)
	}
	a.purgeReminder()
	a.approveTask()
	a.rep.Pending(a.countAsk())
	a.rep.Batch(executed)
	summary := fmt.Sprintf("scan: %d eventi, %d casi valutati, %d azioni eseguite", len(events), evaluated, executed)
	if deferred > 0 {
		summary += fmt.Sprintf(", %d rimandati al prossimo scan (--limit)", deferred)
	}
	a.out("%s", summary)
	return nil
}

// handled: casi gia' trattati, riaperti da scan solo per una modifica nuova.
func handled(c store.CaseRec) bool {
	switch c.Status {
	case "done", "undone", "undo_partial", "partial", "skipped":
		return true
	}
	return false
}

func best(list []local.Event) local.Event {
	b := list[0]
	for _, e := range list[1:] {
		if better(e, b) {
			b = e
		}
	}
	return b
}

// newestLocal: evento per il file locale piu' recente della foto base (la
// ~N piu' alta, altrimenti l'originale).
func (a *app) newestLocal(base string) (local.Event, error) {
	files, err := local.Scan(a.source)
	if err != nil {
		return local.Event{}, fmt.Errorf("scansione %s: %w", a.source, err)
	}
	var pick *local.File
	for i := range files {
		f := &files[i]
		if f.Name.Base == base && (pick == nil || newerFile(*f, *pick)) {
			pick = f
		}
	}
	if pick == nil {
		return local.Event{}, fail("nessun file locale per %s in %s", base, a.source)
	}
	return eventFor(*pick), nil
}

// executePending esegue i casi pending ids, in ordine.
// Ritorna il numero di azioni concluse "done".
func (a *app) executePending(ctx context.Context, ids []string) (int, error) {
	ex, err := a.executor()
	if err != nil {
		return 0, err
	}
	cs, err := a.st.Cases()
	if err != nil {
		return 0, err
	}
	byID := map[string]store.CaseRec{}
	for _, c := range cs {
		byID[c.ID] = c
	}
	done := 0
	var errs []error
	for _, id := range ids {
		c, ok := byID[id]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("caso %s non trovato", id))
			continue
		case c.Status != "pending":
			errs = append(errs, fmt.Errorf("caso %s in stato %s: si eseguono solo i casi pending", id, c.Status))
			continue
		case c.Live == nil:
			errs = append(errs, fmt.Errorf("caso %s senza dati: rilanciare retry %s", id, id))
			continue
		}
		if err := a.blockedByRunning(id); err != nil {
			errs = append(errs, fmt.Errorf("caso %s: %w", id, err))
			continue
		}
		act, err := ex.Execute(ctx, c, *c.Live)
		if errors.Is(err, execute.ErrNeedsDecision) {
			nc, ferr := a.findCase(id)
			if ferr == nil {
				a.caseTask(nc, "pending")
				a.out("%s  ask  %s", id, nc.Decision.Reason)
			}
			continue
		}
		if err != nil {
			if isAuth(err) || ctx.Err() != nil {
				return done, err
			}
			if act.ID != "" {
				a.out("%s  %s  %s", id, act.Status, act.ID)
			}
			errs = append(errs, fmt.Errorf("caso %s: %w", id, err))
			continue
		}
		a.out("%s  %s  %s", id, act.Status, act.ID)
		done++
	}
	return done, errors.Join(errs...)
}

// trashedFromLog: foto cestinate da azioni (done/partial) piu' vecchie di
// cutoff e non ancora cancellate da purge (solo log, nessuna chiamata).
func (a *app) trashedFromLog(cutoff time.Time) map[string]bool {
	acts, err := a.st.Actions()
	if err != nil {
		return nil
	}
	deleted := map[string]bool{}
	for _, x := range acts {
		if x.CaseID != purgeKey {
			continue
		}
		for _, s := range x.Steps {
			if s.Op == "delete" && s.Done {
				deleted[s.PhotoID] = true
			}
		}
	}
	old := map[string]bool{}
	for _, x := range acts {
		if x.CaseID == purgeKey || (x.Status != "done" && x.Status != "partial") || !x.At.Before(cutoff) {
			continue
		}
		for _, s := range x.Steps {
			if s.Op == "trash" && s.Done && !deleted[s.PhotoID] {
				old[s.PhotoID] = true
			}
		}
	}
	return old
}

// purgeReminder: un solo TODO "purge" se ci sono foto cestinate da piu' di
// 30 giorni, escluse quelle che l'ultimo purge ha scartato (guard,
// ripristinate a mano, gia' cancellate); DONE se non ne resta nessuna.
func (a *app) purgeReminder() {
	old := a.trashedFromLog(a.now().Add(-purgeAge))
	skips := a.st.PurgeSkips()
	n := 0
	for id := range old {
		if _, skip := skips[id]; !skip {
			n++
		}
	}
	if n > 0 {
		a.purgeTask(n)
	} else if err := a.rep.Task(purgeKey, "DONE", "", ""); err != nil {
		a.warn("journal: %v", err)
	}
}

func (a *app) purgeTask(n int) {
	err := a.rep.Task(purgeKey, "TODO", fmt.Sprintf("cancellare definitivamente %d foto dal cestino", n),
		"`flickr-sync purge --older-than 30d` (elenco), poi `flickr-sync purge --older-than 30d --yes`")
	if err != nil {
		a.warn("journal: %v", err)
	}
}

// ---- comandi di scrittura ----

func (a *app) cmdApprove(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	next := fs.Int("next", 0, "esegue i primi N casi pending")
	if err := fs.Parse(args); err != nil {
		return fail("uso: approve <caso>... | approve --next N")
	}
	ids := fs.Args()
	if (*next > 0) == (len(ids) > 0) {
		return fail("uso: approve <caso>... | approve --next N")
	}
	if m := a.st.Mode(); m == store.ModeDryRun {
		return fail("modalità dry-run: approve rifiutato (passare a manual con `flickr-sync mode manual`)")
	}
	if *next > 0 {
		cs, err := a.st.Cases()
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.Status == "pending" && len(ids) < *next {
				ids = append(ids, c.ID)
			}
		}
		if len(ids) == 0 {
			a.out("nessun caso pending")
			return nil
		}
	}
	n, err := a.executePending(ctx, ids)
	a.approveTask()
	a.rep.Pending(a.countAsk())
	a.rep.Batch(n)
	return err
}

func (a *app) cmdDecide(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return fail("uso: decide <caso> keep-copy|replace-original|skip")
	}
	id, choice := args[0], args[1]
	switch choice {
	case "keep-copy", "replace-original", "skip":
	default:
		return fail("scelta %q sconosciuta (keep-copy|replace-original|skip)", choice)
	}
	c, err := a.findCase(id)
	if err != nil {
		return err
	}
	switch c.Status {
	case "ask", "pending", "wait", statusNothingYet:
	default:
		return fail("caso %s in stato %s: niente da decidere (usare undo o retry)", id, c.Status)
	}
	c.AfterUndo = false // decisione esplicita dell'utente
	if choice == "skip" {
		prevStatus := c.Status
		c.Status, c.Updated = "skipped", a.now()
		c.Decision.Reason = reasonUserSkip
		if err := a.st.PutCase(c); err != nil {
			return err
		}
		a.caseTask(c, prevStatus)
		a.out("%s  skipped", id)
		a.approveTask()
		a.rep.Pending(a.countAsk())
		return nil
	}
	if a.st.Mode() == store.ModeDryRun {
		return fail("modalità dry-run: decide %s rifiutato (passare a manual con `flickr-sync mode manual`)", choice)
	}
	if err := a.blockedByRunning(id); err != nil {
		return err
	}
	ev, err := refreshEvent(c)
	if err != nil {
		return err
	}
	live, err := a.buildLive(ctx, c.Base, ev)
	if err != nil {
		return err
	}
	d, err := execute.ManualDecision(live, choice)
	if err != nil {
		return fail("caso %s: %v", id, err)
	}
	ex, err := a.executor()
	if err != nil {
		return err
	}
	c.Live = &live
	act, err := ex.ExecuteDecision(ctx, c, live, d)
	if errors.Is(err, execute.ErrNeedsDecision) {
		if nc, ferr := a.findCase(id); ferr == nil {
			a.caseTask(nc, c.Status)
		}
		a.out("%s  ask  %v", id, err)
		return &codeErr{exitErr, err.Error()}
	}
	if act.ID != "" {
		a.out("%s  %s  %s", id, act.Status, act.ID)
	}
	if act.Status == "done" {
		a.rep.Batch(1)
	}
	a.approveTask()
	a.rep.Pending(a.countAsk())
	return err
}

func (a *app) cmdUndo(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fail("uso: undo <azione>")
	}
	ex, err := a.executor()
	if err != nil {
		return err
	}
	act, err := ex.Undo(ctx, args[0])
	if act.ID != "" {
		a.out("%s  %s", act.ID, act.Status)
	}
	a.approveTask()
	return err
}

func (a *app) cmdRetry(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return fail("uso: retry <caso>")
	}
	c, err := a.findCase(args[0])
	if err != nil {
		return err
	}
	ev, err := a.newestLocal(c.Base) // il file piu' recente, non quello registrato
	if err != nil {
		return err
	}
	// azione rimasta "running" (processo ucciso a meta'): la si chiude come
	// interrotta (partial), cosi' resta annullabile e il caso si rivaluta.
	if x, ok, err := a.latestAction(c.ID); err != nil {
		return err
	} else if ok && x.Status == "running" {
		x.Status = "partial"
		if err := a.st.AppendAction(x); err != nil {
			return err
		}
		c.ActionID = x.ID
		a.out("azione %s segnata come interrotta (partial): annullabile con `flickr-sync undo %s`", x.ID, x.ID)
	}
	c.AfterUndo = false // retry: rivalutazione esplicita chiesta dall'utente
	rec, err := a.evaluate(ctx, c.ID, ev, &c, false)
	if err != nil {
		return err
	}
	a.out("%s", caseLine(rec))
	a.approveTask()
	a.rep.Pending(a.countAsk())
	return nil
}

func (a *app) cmdMode(_ context.Context, args []string) error {
	switch len(args) {
	case 0:
	case 1:
		if err := a.st.SetMode(args[0]); err != nil {
			return fail("%v", err)
		}
	default:
		return fail("uso: mode [dry-run|manual|auto]")
	}
	a.out("modalità: %s", a.st.Mode())
	if len(args) == 1 && args[0] == store.ModeAuto {
		cs, err := a.st.Cases()
		if err != nil {
			return err
		}
		n := 0
		for _, c := range cs {
			if c.Status == "pending" {
				n++
			}
		}
		if n > 0 {
			a.out("attenzione: %d casi pending da prima non vengono eseguiti in automatico: approvarli con `flickr-sync approve`", n)
		}
	}
	a.approveTask()
	return nil
}

// parseDays: "30d" -> 30 giorni.
func parseDays(s string) (time.Duration, error) {
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if err != nil || !strings.HasSuffix(s, "d") || n < 1 {
		return 0, fmt.Errorf("durata %q non valida (es. 30d)", s)
	}
	return time.Duration(n) * 24 * time.Hour, nil
}

func (a *app) cmdPurge(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("purge", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	older := fs.String("older-than", "30d", "età minima nel cestino (es. 30d)")
	yes := fs.Bool("yes", false, "cancella davvero (serve token con permesso delete)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return fail("uso: purge [--older-than 30d] [--yes]")
	}
	age, err := parseDays(*older)
	if err != nil {
		return fail("%v", err)
	}
	ex, err := a.executor()
	if err != nil {
		return err
	}
	ids, err := ex.Purge(ctx, age, *yes)
	var skipped *execute.SkippedError
	if errors.As(err, &skipped) {
		for _, s := range skipped.Skips {
			a.out("esclusa: %s (%s)", s.PhotoID, s.Reason)
		}
		if _, only := err.(*execute.SkippedError); only {
			err = nil // solo esclusioni: non e' un errore
		}
	}
	label := "da cancellare"
	if *yes {
		label = "cancellata"
	}
	for _, id := range ids {
		a.out("%s: %s %s", label, id, report.PhotoURL(id))
	}
	if err == nil {
		// esclusioni da ricordare per il promemoria: guard/statistiche, gia'
		// cancellate, e candidate del log non piu' nel cestino (ripristinate
		// a mano). Le letture fallite si riprovano.
		excl := map[string]string{}
		if skipped != nil {
			for _, sk := range skipped.Skips {
				if !strings.HasPrefix(sk.Reason, "lettura fallita") {
					excl[sk.PhotoID] = sk.Reason
				}
			}
		}
		listed := map[string]bool{}
		for _, id := range ids {
			listed[id] = true
		}
		for id := range a.trashedFromLog(a.now().Add(-age)) {
			if _, ok := excl[id]; !ok && !listed[id] {
				excl[id] = "non più nel cestino"
			}
		}
		if serr := a.st.SetPurgeSkips(excl); serr != nil {
			a.warn("purge.json: %v", serr)
		}
	}
	if err == nil && !*yes {
		if len(ids) == 0 {
			a.out("nessuna foto da cancellare")
			if terr := a.rep.Task(purgeKey, "DONE", "", ""); terr != nil {
				a.warn("journal: %v", terr)
			}
		} else {
			a.purgeTask(len(ids))
		}
	}
	if err == nil && *yes && len(ids) > 0 {
		if terr := a.rep.Task(purgeKey, "DONE", "", ""); terr != nil {
			a.warn("journal: %v", terr)
		}
	}
	return err
}

// cmdAlbumsCleanup recupera le azioni eseguite prima di remove_from_album:
// toglie le foto cestinate dagli album non automatici della foto che resta.
// Senza --yes solo elenco; con --yes una nuova azione per caso (annullabile:
// e' l'azione piu' recente del caso, va annullata per prima).
func (a *app) cmdAlbumsCleanup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("albums-cleanup", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	yes := fs.Bool("yes", false, "esegue le rimozioni")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return fail("uso: albums-cleanup [--yes]")
	}
	if a.st.Mode() == store.ModeDryRun {
		return fail("modalità dry-run: albums-cleanup rifiutato (passare a manual con `flickr-sync mode manual`)")
	}
	ex, err := a.executor()
	if err != nil {
		return err
	}
	res, err := ex.AlbumsCleanup(ctx, *yes)
	verb := "tolgo"
	if *yes {
		verb = "tolta"
	}
	cases := map[string]bool{}
	for _, r := range res.Removals {
		cases[r.CaseID] = true
		a.out("%s: %s %s da '%s' (resta %s, caso %s)", r.ActionID, verb, r.PhotoID, r.Album.Title, r.KeptID, r.CaseID)
	}
	verb = "aggiungo"
	if *yes {
		verb = "aggiunta"
	}
	for _, r := range res.TrashAdds {
		cases[r.CaseID] = true
		a.out("%s: %s %s all'album '%s' (caso %s)", r.ActionID, verb, r.PhotoID, r.Album.Title, r.CaseID)
	}
	for _, x := range res.Actions {
		a.out("%s  %s  %s  (undo: `flickr-sync undo %s`)", x.ID, x.CaseID, x.Status, x.ID)
	}
	switch {
	case len(res.Removals)+len(res.TrashAdds) == 0:
		a.out("nessuna foto cestinata da sistemare negli album")
	case *yes:
		a.out("%d rimozioni e %d aggiunte al cestino in %d casi, %d azioni registrate",
			len(res.Removals), len(res.TrashAdds), len(cases), len(res.Actions))
	default:
		a.out("%d rimozioni e %d aggiunte al cestino in %d casi: rilanciare con --yes per eseguirle",
			len(res.Removals), len(res.TrashAdds), len(cases))
	}
	return err
}

// autoAlbumsPerRun: rimozioni massime dagli album automatici per ogni scan
// (lo scan e' orario: l'arretrato si smaltisce senza saturare l'API).
const autoAlbumsPerRun = 100

// autoAlbumsStep: in mode auto ogni scan toglie dagli album dell'app
// (execute.AutoAlbumTitles) fino a autoAlbumsPerRun foto.
func (a *app) autoAlbumsStep(ctx context.Context) error {
	ex, err := a.executor()
	if err != nil {
		return err
	}
	res, err := ex.EmptyAutoAlbums(ctx, true, autoAlbumsPerRun)
	if res.Action.ID != "" {
		msg := fmt.Sprintf("album automatici: tolte %d foto (azione %s, undo: `flickr-sync undo %s`)",
			doneSteps(res.Action), res.Action.ID, res.Action.ID)
		if res.Remaining > 0 {
			msg += fmt.Sprintf(", %d rimaste al prossimo giro", res.Remaining)
		}
		a.out("%s", msg)
	}
	return err
}

func doneSteps(x store.Action) int {
	n := 0
	for _, st := range x.Steps {
		if st.Done {
			n++
		}
	}
	return n
}

// cmdAutoAlbums elenca (o con --yes toglie) le foto degli album riempiti
// dall'app mobile Flickr. La foto non cambia; una sola azione annullabile.
func (a *app) cmdAutoAlbums(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("auto-albums", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	yes := fs.Bool("yes", false, "esegue le rimozioni")
	limit := fs.Int("limit", 0, "al massimo N rimozioni (0 = tutte)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *limit < 0 {
		return fail("uso: auto-albums [--yes] [--limit N]")
	}
	if *yes && a.st.Mode() == store.ModeDryRun {
		return fail("modalità dry-run: auto-albums --yes rifiutato (passare a manual con `flickr-sync mode manual`)")
	}
	ex, err := a.executor()
	if err != nil {
		return err
	}
	res, err := ex.EmptyAutoAlbums(ctx, *yes, *limit)
	verb := "tolgo"
	if *yes {
		verb = "tolta"
	}
	n := len(res.Removals)
	if *yes {
		n = doneSteps(res.Action)
	}
	for i, r := range res.Removals {
		if *yes && i >= n {
			break
		}
		a.out("%s %s da '%s' (%s)", verb, r.PhotoID, r.Album.Title, report.PhotoURL(r.PhotoID))
	}
	switch {
	case len(res.Removals) == 0:
		a.out("nessuna foto negli album automatici")
	case *yes:
		a.out("%d foto tolte dagli album automatici, azione %s (undo: `flickr-sync undo %s`)", n, res.Action.ID, res.Action.ID)
	default:
		a.out("%d foto da togliere dagli album automatici: rilanciare con --yes per eseguire", n)
	}
	if res.Remaining > 0 {
		a.out("%d rimaste al prossimo giro (--limit)", res.Remaining)
	}
	return err
}

// loadEnvFile carica righe KEY=valore (anche "export KEY=valore"; righe
// vuote e # ignorate) senza sovrascrivere variabili gia' presenti. Il valore
// e' preso cosi' com'e', fino a fine riga.
func loadEnvFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("file segreti: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			continue
		}
		if _, set := os.LookupEnv(k); !set {
			os.Setenv(k, v)
		}
	}
	return nil
}
