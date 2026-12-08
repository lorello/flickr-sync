// Package store e' lo stato locale di flickr-sync: file visti, casi, log
// azioni (JSONL append-only), modalita' e contatore notifiche. Tutto sotto
// una root (di norma ~/.local/share/flickr-sync), dir 0700, file 0600.
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"flickrsync/internal/decide"
	"flickrsync/internal/local"
)

const (
	dirPerm  = 0o700
	filePerm = 0o600

	ModeDryRun        = "dry-run"
	ModeManual        = "manual"
	ModeAuto          = "auto"
	KindAlbumsCleanup = "albums-cleanup"
	KindAutoAlbums    = "auto-albums"
)

// CaseRec e' lo stato di un caso (uno per foto base; ID == Base).
// Status: pending|wait|ask|done|partial|undone|skipped.
type CaseRec struct {
	ID, Base string
	Status   string
	Decision decide.Decision
	ActionID string
	Updated  time.Time
	// Live e' la fotografia del caso all'ultima valutazione (evento locale e
	// snapshot Flickr): la usano plan/show e approve (l'esecutore la rilegge).
	Live *decide.Case `json:",omitempty"`
	// AfterUndo: dopo un'azione annullata (o interrotta) e' arrivata una
	// modifica nuova. Finche' e' true ogni valutazione del caso da' "ask"
	// (mai eseguito in automatico); lo azzerano solo `retry` e `decide`.
	AfterUndo bool `json:",omitempty"`
}

// Step e' un passo di un'azione, con stato prima/dopo per l'undo.
type Step struct {
	Op, PhotoID   string
	Before, After json.RawMessage
	Done          bool
}

// Action e' un'azione eseguita (o in corso) su un caso.
type Action struct {
	ID         string // a0001...
	CaseID     string
	Steps      []Step
	Status     string
	At         time.Time
	MotionNote bool
	Kind       string `json:",omitempty"`
}

// Store gestisce i file di stato. Sicuro per uso concorrente nel processo.
type Store struct {
	root string
	mu   sync.Mutex
}

// Open crea la root se manca.
func Open(root string) (*Store, error) {
	if err := os.MkdirAll(root, dirPerm); err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

func (s *Store) path(name string) string { return filepath.Join(s.root, name) }

// writeAtomic: tmp nella stessa dir + fsync + rename.
func (s *Store) writeAtomic(name string, data []byte) error {
	f, err := os.CreateTemp(s.root, name+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(filePerm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(name))
}

func (s *Store) saveJSON(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.writeAtomic(name, b)
}

// loadJSON: file mancante = valore zero.
func (s *Store) loadJSON(name string, v any) error {
	b, err := os.ReadFile(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// ---- files.json ----

// Files ritorna lo stato dei file; file mancante = mappa vuota, file
// corrotto = errore.
func (s *Store) Files() (map[string]local.FileState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]local.FileState{}
	if err := s.loadJSON("files.json", &m); err != nil {
		return nil, fmt.Errorf("files.json: %w", err)
	}
	if m == nil {
		m = map[string]local.FileState{}
	}
	return m, nil
}

func (s *Store) SaveFiles(m map[string]local.FileState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveJSON("files.json", m)
}

// ---- cases.json ----

func (s *Store) loadCases() (map[string]CaseRec, error) {
	m := map[string]CaseRec{}
	if err := s.loadJSON("cases.json", &m); err != nil {
		return nil, fmt.Errorf("cases.json: %w", err)
	}
	if m == nil {
		m = map[string]CaseRec{}
	}
	return m, nil
}

// Cases ritorna i casi ordinati per ID.
// Un cases.json corrotto e' un errore (mai trattato come vuoto).
func (s *Store) Cases() ([]CaseRec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadCases()
	if err != nil {
		return nil, err
	}
	out := make([]CaseRec, 0, len(m))
	for _, c := range m {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// PutCase inserisce o sostituisce il caso con quell'ID.
func (s *Store) PutCase(c CaseRec) error {
	if c.ID == "" {
		return errors.New("store: empty case id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadCases()
	if err != nil {
		return err // non sovrascrivere un file illeggibile
	}
	m[c.ID] = c
	return s.saveJSON("cases.json", m)
}

// ---- actions.jsonl ----

// readActions legge il log. Un'ultima riga malformata (coda troncata da un
// crash) e' ignorata e contata in corrupt; una riga malformata nel mezzo e'
// un errore.
func (s *Store) readActions() (out map[string]Action, corrupt int, err error) {
	out = map[string]Action{}
	f, err := os.Open(s.path("actions.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return out, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	badLine := 0 // numero (1-based) della prima riga malformata
	n := 0
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		n++
		if badLine != 0 {
			return nil, 0, fmt.Errorf("actions.jsonl: riga %d malformata nel mezzo del file", badLine)
		}
		var a Action
		if err := json.Unmarshal(line, &a); err != nil {
			badLine = n
			continue
		}
		out[a.ID] = a // l'ultima riga vince
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	if badLine != 0 {
		corrupt = 1
	}
	return out, corrupt, nil
}

// ActionsCorrupt dice quante righe di coda malformate (0 o 1) sono state
// ignorate leggendo actions.jsonl.
func (s *Store) ActionsCorrupt() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, c, err := s.readActions()
	return c, err
}

// ErrLocked: un'altra istanza detiene il lock della root.
var ErrLocked = errors.New("store: un'altra istanza di flickr-sync e' in esecuzione")

// Lock prende un flock esclusivo non bloccante su root/lock. Il CLI lo tiene
// per l'intero comando; ritorna ErrLocked se gia' preso.
func (s *Store) Lock() (func() error, error) {
	f, err := os.OpenFile(s.path("lock"), os.O_CREATE|os.O_RDWR, filePerm)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() error {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return f.Close()
	}, nil
}

// AppendAction aggiunge una riga al log (O_APPEND, fsync).
func (s *Store) AppendAction(a Action) error {
	if a.ID == "" {
		return errors.New("store: empty action id")
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.path("actions.jsonl"), os.O_APPEND|os.O_CREATE|os.O_RDWR, filePerm)
	if err != nil {
		return err
	}
	// Coda troncata (senza '\n' finale, crash a meta' scrittura): il frammento
	// non e' parsabile, quindi lo si scarta troncando all'ultimo '\n'. Scrivere
	// solo '\n' lo trasformerebbe in una riga malformata "nel mezzo", che
	// renderebbe illeggibile il log per sempre.
	if st, err := f.Stat(); err == nil && st.Size() > 0 {
		if data, err := os.ReadFile(s.path("actions.jsonl")); err == nil && data[len(data)-1] != '\n' {
			if err := f.Truncate(int64(bytes.LastIndexByte(data, '\n') + 1)); err != nil {
				f.Close()
				return err
			}
		}
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Action ritorna l'ultima versione dell'azione id.
func (s *Store) Action(id string) (Action, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, _, err := s.readActions()
	if err != nil {
		return Action{}, err
	}
	a, ok := m[id]
	if !ok {
		return Action{}, fmt.Errorf("azione %s non trovata", id)
	}
	return a, nil
}

// Actions ritorna l'ultima versione di ogni azione, ordinate per ID.
func (s *Store) Actions() ([]Action, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, _, err := s.readActions()
	if err != nil {
		return nil, err
	}
	out := make([]Action, 0, len(m))
	for _, a := range m {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return actionNum(out[i].ID) < actionNum(out[j].ID) })
	return out, nil
}

func actionNum(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "a"))
	return n
}

// NextActionID non prende lock propri: il CLI tiene Lock() per tutto il
// comando, quindi NextActionID+AppendAction non possono correre in parallelo.
// "a" + (max numero nel log + 1), almeno 4 cifre.
func (s *Store) NextActionID() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, _, err := s.readActions()
	if err != nil {
		return "", err
	}
	max := 0
	for id := range m {
		if n, err := strconv.Atoi(strings.TrimPrefix(id, "a")); err == nil && n > max {
			max = n
		}
	}
	return fmt.Sprintf("a%04d", max+1), nil
}

// BackupDir e' la cartella dei backup di un'azione (non la crea).
func (s *Store) BackupDir(actionID string) string {
	return filepath.Join(s.root, "backup", actionID)
}

// ---- mode.json / notify.json ----

func (s *Store) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v struct{ Mode string }
	if err := s.loadJSON("mode.json", &v); err != nil {
		return ModeDryRun
	}
	switch v.Mode {
	case ModeManual, ModeAuto:
		return v.Mode
	}
	return ModeDryRun
}

func (s *Store) SetMode(m string) error {
	switch m {
	case ModeDryRun, ModeManual, ModeAuto:
	default:
		return fmt.Errorf("modalita' %q non valida (dry-run|manual|auto)", m)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveJSON("mode.json", struct{ Mode string }{m})
}

func (s *Store) NotifyCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v struct{ Count int }
	_ = s.loadJSON("notify.json", &v)
	return v.Count
}

func (s *Store) SetNotifyCount(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveJSON("notify.json", struct{ Count int }{n})
}

// ---- purge.json ----

// PurgeSkips ritorna le foto che l'ultimo purge ha escluso (id -> motivo):
// il promemoria del cestino non le conta.
func (s *Store) PurgeSkips() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v struct{ Skips map[string]string }
	_ = s.loadJSON("purge.json", &v)
	if v.Skips == nil {
		v.Skips = map[string]string{}
	}
	return v.Skips
}

func (s *Store) SetPurgeSkips(m map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveJSON("purge.json", struct{ Skips map[string]string }{m})
}

// ---- trash-album.json ----

// TrashAlbum: id dell'album "Cestino flickr-sync" ("" se non ancora noto).
func (s *Store) TrashAlbum() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v struct{ AlbumID string }
	_ = s.loadJSON("trash-album.json", &v)
	return v.AlbumID
}

func (s *Store) SetTrashAlbum(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveJSON("trash-album.json", struct{ AlbumID string }{id})
}

// ---- thumbs.json ----

// Thumbs: cache id foto -> URL miniatura (pagina del cestino).
func (s *Store) Thumbs() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v struct{ Thumbs map[string]string }
	_ = s.loadJSON("thumbs.json", &v)
	if v.Thumbs == nil {
		v.Thumbs = map[string]string{}
	}
	return v.Thumbs
}

func (s *Store) SetThumbs(m map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveJSON("thumbs.json", struct{ Thumbs map[string]string }{m})
}

// WriteFile scrive un file nella cartella di stato (atomico).
func (s *Store) WriteFile(name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeAtomic(name, data)
}
