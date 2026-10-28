# flickr-sync Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Agente locale su eboshi che rileva le foto modificate in Google Foto (via file Syncthing in `~/Inbox/Pixello DCIM`) e allinea Flickr secondo la tabella decisionale, in modo reversibile, con coda di decisioni risolta via Claude.

**Architecture:** CLI Go unica (`flickr-sync`) con sottocomandi; un timer systemd orario lancia `flickr-sync scan`. Il cuore è una funzione pura `decide.Decide` (tabella decisionale) separata da rilevamento locale, client Flickr ed esecutore. Ogni azione è una sequenza di passi registrati in un log append-only con lo stato precedente, così `undo` li inverte. Store solo file JSON/JSONL (niente DB), come flickr-guard.

**Tech Stack:** Go 1.22, solo standard library (`image/jpeg` per il confronto visivo), `notify-send`, systemd utente.

**Spec:** `docs/superpowers/specs/2026-10-28-flickr-sync-design.md`

## Global Constraints

- Modulo Go `flickrsync`, go 1.22, nessuna dipendenza esterna.
- Credenziali da env: `FLICKRGO_API_KEY`, `FLICKRGO_API_SECRET`, `FLICKR_OAUTH_TOKEN`, `FLICKR_OAUTH_TOKEN_SECRET` (le `FLICKR_API_KEY/SECRET` di guard non esistono su eboshi). Token attuale: perms `write` (verificato 2026-10-28) — niente `delete`.
- Sorgente locale: `~/Inbox/Pixello DCIM` (ricorsivo), solo `PXL_*.jpg`; ignorare `.stversions/`, `.syncthing.*.tmp`, `~syncthing~*.tmp`, qualsiasi altra estensione.
- Stato e backup: `~/.local/share/flickr-sync/` (mai in git, mai in cartelle Syncthing). Journal: `~/Documenti/Logseq/journals/YYYY_MM_DD.md`, solo append.
- Titolo Flickr = nome file senza `.jpg` (es. `PXL_20260913_162329255.MP~2`); base = titolo senza `~N`.
- "Statistiche non zero" = views>0 || faves>0 || comments>0 || notes>0 || people>0 || albums>0 || groups>0.
- Statistiche rilette dal vivo subito prima di ogni passo distruttivo (replace, trash).
- Mai cancellare: `trash` = privata + tag `flickrsync:trash=YYYY-MM-DD`; cancellazione solo con `purge` manuale.
- Mai rendere pubblica una foto con tag `guard:hidden` (o `guard:review`): in quel caso Ask.
- Periodo di grazia copia non caricata: 24h dalla mtime del file locale.
- Modalità: `dry-run` (default) | `manual` | `auto`. Il timer esegue azioni solo in `auto`, e solo le non-Ask.
- Claude/LLM non vedono mai pixel: la skill legge solo l'output testuale della CLI.
- Testi utente (notifiche, journal, CLI) in italiano.
- Journal come lista attività dell'agente (richiesta utente): ogni cosa da fare per l'utente è un blocco Logseq `TODO`, il lavoro in corso `DOING`, le azioni eseguite `DONE`; ogni blocco porta il comando da lanciare e la proprietà `flickr-sync:: <case o purge>` per riconoscerlo. L'agente modifica **solo** il marcatore (`TODO`/`DOING`→`DONE`) dei propri blocchi identificati da quella proprietà, mai altre righe; un blocco segnato `DONE` a mano dall'utente non vale come approvazione.

## Review Focus

1. **Titolo ambiguo su Flickr** (stesso titolo su 2+ foto, i 47 doppi upload): mai sceglierne una; il caso va in Ask. → test in Task 3 (`TestDecideAmbiguousOriginal`) e Task 2 (`TestFindByTitleReturnsAll`).
2. **Statistiche cambiate tra scan ed esecuzione** (arriva un preferito nel frattempo): l'esecutore ri-decide con dati vivi; se la decisione cambia, non esegue e mette in Ask. → Task 6 `TestExecuteRedecidesOnLiveStats`.
3. **Fallimento a metà azione** (replace ok, setPerms fallisce): i passi completati restano nel log, l'azione è `partial`, `undo` inverte solo quelli; il prossimo scan non rifà il replace. → Task 6 `TestExecutePartialFailureIsUndoable`.
4. **File locali strani** (JPEG troncato in sync, `.webp`, `IMG-…`, nomi `~N` senza originale noto, `.MP` vs non-`.MP`): ignorati o gestiti senza crash. → Task 1 `TestScanIgnoresJunk`, Task 4 `TestVisualSameCorruptJPEG`.
5. **Undo seguito da nuovo scan**: un caso annullato non viene mai riproposto in automatico (resta `undone` finché l'utente non fa `retry <case>`). → Task 7 `TestScanSkipsUndoneCase`.

---

## File Structure

```
cmd/flickr-sync/main.go          sottocomandi CLI, wiring
internal/local/scan.go           parsing nomi PXL, scansione cartella, eventi vs stato
internal/flickr/client.go        copia del client di flickr-guard (OAuth, retry, BaseURL iniettabile)
internal/flickr/photos.go        Snapshot, FindByTitle, DownloadOriginal
internal/flickr/write.go         Replace, SetPerms, SetMeta, tag, date, geo, persone, Delete
internal/decide/decide.go        tabella decisionale pura
internal/visual/visual.go        confronto dimensioni + dHash
internal/store/store.go          stato file, casi, log azioni, modalità (JSON/JSONL)
internal/execute/execute.go      esecuzione passi con backup, re-decisione live, undo
internal/report/report.go        notify-send + journal Logseq
.claude/skills/flickr-decisioni/SKILL.md
deploy/flickr-sync.service, .timer, flickr-sync-failed.service, Makefile
```

---

### Task 1: Scaffolding + scansione locale

**Files:**
- Create: `go.mod`, `internal/local/scan.go`, `internal/local/scan_test.go`, `.gitignore` (`/flickr-sync`, `*.jpg` in testdata generati)

**Interfaces:**
- Produces:
  - `type Name struct { Title, Base string; Copy int; Taken time.Time }` — `Copy` 0 per l'originale; `Taken` dal nome (UTC).
  - `func ParseName(filename string) (Name, bool)`
  - `type File struct { Path string; Name Name; Size int64; ModTime time.Time }`
  - `func Scan(root string) ([]File, error)`
  - `type FileState struct { Size int64; ModTime time.Time }`
  - `type Event struct { Kind EventKind; File File }`, `EventKind` = `CopyAppeared | Rewritten`
  - `func Diff(files []File, prev map[string]FileState) []Event` — `prev` per path; path assente da `prev` e `Copy>0` → `CopyAppeared`; path presente con ModTime/Size diversi → `Rewritten`; path nuovo con `Copy==0` → nessun evento.
  - `func Backlog(files []File) []Event` — primo avvio: ogni `Copy>0` → `CopyAppeared`; `Copy==0` con `ModTime > Taken+24h` → `Rewritten`.

- [ ] **Step 1: Test**

```go
func TestParseName(t *testing.T) {
	n, ok := ParseName("PXL_20260913_162329255.MP~2.jpg")
	// ok; n.Title=="PXL_20260913_162329255.MP~2"; n.Base=="PXL_20260913_162329255.MP"; n.Copy==2
	// n.Taken == time.Date(2026,9,13,16,23,29,255e6,time.UTC)
	_, ok = ParseName("PXL_20260913_162329255.jpg")      // ok, Copy 0, Base == Title
	_, ok = ParseName("IMG-20260101-WA0001.jpg")         // !ok
	_, ok = ParseName("PXL_20260913_162329255.mp4")      // !ok
}
func TestScanIgnoresJunk(t *testing.T)   // tmpdir con .stversions/PXL_x.jpg, .syncthing.PXL_y.jpg.tmp, a.webp, Camera/PXL_…jpg → solo l'ultimo
func TestDiffEvents(t *testing.T)        // nuovo ~2 → CopyAppeared; mtime cambiata su originale → Rewritten; nuovo originale → nulla
func TestBacklog(t *testing.T)           // ~2 → CopyAppeared; originale con mtime = Taken+2h → nulla; Taken+3gg → Rewritten
```

- [ ] **Step 2:** `go test ./internal/local/` → FAIL (undefined)
- [ ] **Step 3:** implementare in `scan.go` (regex `^(PXL_(\d{8})_(\d{9})(?:\.[A-Z]+)?)(?:~(\d+))?\.jpg$`, case-sensitive su `PXL_`, `.jpg`/`.JPG` accettati).
- [ ] **Step 4:** `go test ./internal/local/` → PASS
- [ ] **Step 5:** `git commit -m "feat(local): parse PXL names and detect edit events"`

---

### Task 2: Client Flickr (letture)

**Files:**
- Create: `internal/flickr/client.go` (copiato da `~/src/flickr/flickr-guard/internal/flickr/client.go`: OAuth, `call`, retry, `APIError`, `PermanentError`, `New(Config)`; togliere `ListNew/ListPublicOldest/thumb*` non usati; `NewFromEnv` legge le 4 variabili delle Global Constraints), `internal/flickr/photos.go`, test con `httptest.Server`.

**Interfaces:**
- Produces:
  - `type Privacy struct { Public, Friend, Family bool }`
  - `type Stats struct { Views, Faves, Comments, Notes, People, Albums, Groups int }` + `func (s Stats) Any() bool`
  - `type Snapshot struct { ID, Title, Description string; Tags []Tag; Privacy Privacy; Taken time.Time; TakenGranularity string; Geo *Geo; People []string /*nsid*/; Stats Stats; Uploaded, LastUpdate time.Time; OriginalURL, OriginalFormat string }`
  - `type Tag struct { ID, Raw string; MachineTag bool }`, `type Geo struct { Lat, Lon string; Accuracy int }`
  - `type Photo struct { ID, Title string; Uploaded time.Time }`
  - `func (c *Client) FindByTitle(ctx context.Context, title string, taken time.Time) ([]Photo, error)` — `flickr.photos.search` `user_id=me`, `min_taken_date=taken-36h`, `max_taken_date=taken+36h`, extras `date_upload`, filtro titolo **esatto**, tutte le pagine; ritorna **tutte** le corrispondenze.
  - `func (c *Client) Snapshot(ctx context.Context, id string) (Snapshot, error)` — getInfo (titolo, descrizione, tag con id, privacy, date, notes, people flag, views, comments) + `photos.getFavorites` (total) + `photos.getAllContexts` (sets, pools) + `photos.people.getList` + `photos.geo.getLocation` (errore 2 = nessun geo).
  - `func (c *Client) DownloadOriginal(ctx context.Context, s Snapshot) ([]byte, error)` — URL originale da `photos.getSizes` label `Original`.
  - `func (c *Client) CheckPerms(ctx context.Context) (string, error)` — `flickr.auth.oauth.checkToken`.

- [ ] **Step 1: Test** (fake server che risponde JSON per metodo)

```go
func TestFindByTitleReturnsAll(t *testing.T)   // 3 foto in finestra: "X", "X", "X~2" → FindByTitle("X") len 2; "X~2" len 1; "Xa" mai
func TestFindByTitleWindow(t *testing.T)       // params min/max_taken_date = taken∓36h formattati "2006-01-02 15:04:05"
func TestSnapshotStats(t *testing.T)           // views 3, 1 fave, 0 comm, in 1 album → Stats{Views:3,Faves:1,Albums:1}, Any()==true
func TestSnapshotNoGeo(t *testing.T)           // geo.getLocation errore code 2 → Geo nil, err nil
func TestStatsZeroAny(t *testing.T)            // Stats{} .Any()==false
```

- [ ] **Step 2:** `go test ./internal/flickr/` → FAIL
- [ ] **Step 3:** implementare `photos.go`
- [ ] **Step 4:** `go test ./internal/flickr/` → PASS
- [ ] **Step 5:** `git commit -m "feat(flickr): read client with exact title search and full snapshot"`

---

### Task 3: Tabella decisionale

**Files:**
- Create: `internal/decide/decide.go`, `internal/decide/decide_test.go`

**Interfaces:**
- Consumes: `flickr.Snapshot`, `flickr.Stats`, `local.Event`
- Produces:
  - `type Case struct { Event local.Event; Originals []flickr.Snapshot /*titolo == Base*/; Copies map[int][]flickr.Snapshot /*per numero ~N*/; LocalCopyMTime time.Time; Now time.Time }`
  - `type Kind int` = `Nothing | Wait | ReplaceOriginal | KeepCopyTrashOriginal | ReplaceOriginalTrashCopy | Ask`
  - `type Decision struct { Kind Kind; Row int /*1..7 riga della tabella spec, 0 se n/a*/; Reason string; Keep, Trash []string /*photo id*/; ReplaceTarget string; CopyMetaFrom string }`
  - `func Decide(c Case) Decision`

Regole (spec "Tabella decisionale" + estensioni):
- Più di una foto con lo stesso titolo (originale o stessa copia) → `Ask` ("titolo ambiguo").
- Copia considerata = numero `~N` più alto presente su Flickr; copie inferiori: in `Trash` se `!Stats.Any()`, altrimenti `Ask`.
- `CopyAppeared`, originale ∅, copia presente → `Nothing` (riga 6).
- originale presente, copia ∅: `Now-LocalCopyMTime < 24h` → `Wait`; altrimenti `ReplaceOriginal` (riga 5).
- orig zero & copia zero → `KeepCopyTrashOriginal`, `CopyMetaFrom=orig` (riga 1); orig zero & copia stats → idem (riga 2).
- orig stats & copia zero → `ReplaceOriginalTrashCopy` (riga 3); entrambe stats → `Ask` (riga 4).
- `KeepCopyTrashOriginal` con privacy orig più pubblica della copia **e** copia con tag `guard:hidden`/`guard:review` → `Ask`.
- `Rewritten`, originale unico → `ReplaceOriginal` (riga 7); ∅ → `Nothing`.

- [ ] **Step 1: Test** — tabella con un caso per riga + i casi limite:

```go
func TestDecideRows(t *testing.T) {
	// row1: orig{} copy2{} → KeepCopyTrashOriginal, Row 1, Trash [orig.ID], CopyMetaFrom orig.ID
	// row2: orig{} copy2{Views:5} → KeepCopyTrashOriginal, Row 2
	// row3: orig{Faves:1} copy2{} → ReplaceOriginalTrashCopy, Row 3, ReplaceTarget orig.ID, Trash [copy.ID]
	// row4: orig{Comments:1} copy2{Views:2} → Ask, Row 4
	// row5: orig{Views:9}, no copy, mtime Now-25h → ReplaceOriginal, Row 5
	// row6: no orig, copy2 → Nothing, Row 6
	// row7: Rewritten, orig{Views:9} → ReplaceOriginal, Row 7
}
func TestDecideGracePeriod(t *testing.T)        // orig, no copy, mtime Now-23h → Wait
func TestDecideAmbiguousOriginal(t *testing.T)   // 2 originali stesso titolo → Ask
func TestDecideHighestCopyWins(t *testing.T)     // ~2{} e ~3{} con orig{} → Keep ~3, Trash [orig, ~2]; se ~2{Views:1} → Ask
func TestDecideGuardHiddenCopy(t *testing.T)     // orig public, copy private con tag guard:hidden → Ask
```

- [ ] **Step 2:** `go test ./internal/decide/` → FAIL
- [ ] **Step 3:** implementare `Decide`
- [ ] **Step 4:** PASS
- [ ] **Step 5:** `git commit -m "feat(decide): decision table from spec"`

---

### Task 4: Confronto visivo

**Files:**
- Create: `internal/visual/visual.go`, `internal/visual/visual_test.go` (immagini sintetiche generate nel test con `image.NewRGBA`, mai foto reali)

**Interfaces:**
- Produces: `func Same(a, b []byte) (bool, error)` — decode JPEG (applicando EXIF Orientation non serve: confronto su dimensioni normalizzate w/h e w/h invertite), dimensioni uguali (±2px) e dHash 64 bit con distanza di Hamming ≤ 4.

- [ ] **Step 1: Test**

```go
func TestVisualSameReencoded(t *testing.T)  // stessa immagine q=95 vs q=70 → true
func TestVisualCropDiffers(t *testing.T)    // crop 10% → false
func TestVisualFilterDiffers(t *testing.T)  // gradiente vs gradiente con contrasto forte → false
func TestVisualSameCorruptJPEG(t *testing.T) // bytes troncati → err != nil (il chiamante logga e salta il caso fino allo scan successivo)
```

- [ ] **Step 2–4:** FAIL → implementare → PASS
- [ ] **Step 5:** `git commit -m "feat(visual): dimension + dHash comparison"`

Uso: solo per eventi `Rewritten` (spec "Riscrittura senza cambio visibile"): `Same(locale, originaleFlickr)` true → nessun replace, solo log.

---

### Task 5: Scritture Flickr + store

**Files:**
- Create: `internal/flickr/write.go`, `internal/flickr/write_test.go`, `internal/store/store.go`, `internal/store/store_test.go`

**Interfaces:**
- Produces (flickr, tutte con `write=true` nel `call`):
  - `func (c *Client) Replace(ctx context.Context, id string, jpeg []byte) error` — POST multipart a `https://up.flickr.com/services/replace/` (host iniettabile come `UploadBaseURL` in `Config`), firma OAuth sui soli parametri non-file (`photo_id`, `async=0`); risposta XML `<rsp stat="ok">`.
  - `SetPerms(ctx, id string, p Privacy) error`, `SetMeta(ctx, id, title, desc string) error`, `AddTags(ctx, id string, raw []string) error`, `RemoveTag(ctx, tagID string) error`, `SetDates(ctx, id string, taken time.Time, granularity string) error`, `SetGeo(ctx, id string, g Geo) error`, `RemoveGeo(ctx, id string) error`, `AddPerson(ctx, id, nsid string) error`, `RemovePerson(ctx, id, nsid string) error`, `Delete(ctx, id string) error`.
- Produces (store, root = `~/.local/share/flickr-sync`):
  - `type Store struct{...}`; `func Open(root string) (*Store, error)`
  - `Files() map[string]local.FileState`, `SaveFiles(map[string]local.FileState) error` (`files.json`, scrittura atomica tmp+rename)
  - `type CaseRec struct { ID, Base string; Status string /*pending|wait|ask|done|partial|undone|skipped*/; Decision decide.Decision; ActionID string; Updated time.Time }`; `Cases() []CaseRec`, `PutCase(CaseRec) error` (`cases.json`). `CaseRec.ID` = `Base` (un caso per foto base).
  - `type Step struct { Op string; PhotoID string; Before, After json.RawMessage; Done bool }`, `type Action struct { ID string /*a0001…*/; CaseID string; Steps []Step; Status string; At time.Time; MotionNote bool }`; `AppendAction(Action) error` (`actions.jsonl`, append-only; l'ultima riga per ID vince), `Action(id) (Action, error)`
  - `BackupDir(actionID string) string` (`backup/<actionID>/`)
  - `Mode() string`, `SetMode(string) error` (`mode.json`, default `dry-run`)

- [ ] **Step 1: Test**

```go
func TestReplaceMultipart(t *testing.T)   // fake up-server: metodo POST, campo file "photo", photo_id presente, oauth_signature presente; rsp ok → nil; rsp fail code 2 → APIError
func TestRemoveGeoAndPerson(t *testing.T) // metodo flickr.photos.geo.removeLocation / people.delete con parametri corretti
func TestStoreActionLastWins(t *testing.T) // Append a0001 status running, poi done → Action("a0001").Status=="done"; file ha 2 righe
func TestStoreModeDefault(t *testing.T)    // dir vuota → "dry-run"
func TestStoreAtomicFiles(t *testing.T)    // SaveFiles poi Open nuovo → stessi dati
```

- [ ] **Step 2–4:** FAIL → implementare → PASS
- [ ] **Step 5:** `git commit -m "feat: flickr write ops and local store"`

---

### Task 6: Esecutore con backup, re-decisione live e undo

**Files:**
- Create: `internal/execute/execute.go`, `internal/execute/execute_test.go`

**Interfaces:**
- Consumes: Task 2/3/4/5.
- Produces:
  - `type Flickr interface` con i metodi di Task 2 e 5 usati (per fake nei test).
  - `type Executor struct { F Flickr; S *store.Store; R Reporter; Now func() time.Time }`, `type Reporter interface { Done(a store.Action, c store.CaseRec); }`
  - `func (e *Executor) Execute(ctx context.Context, c store.CaseRec, live decide.Case) (store.Action, error)`
  - `func (e *Executor) Undo(ctx context.Context, actionID string) (store.Action, error)`
  - `func (e *Executor) Purge(ctx context.Context, olderThan time.Duration, confirm bool) ([]string, error)`

Comportamento:
1. Ricostruire `live` con `Snapshot` freschi; `d := decide.Decide(live)`; se `d.Kind != c.Decision.Kind` o stessi id diversi → niente scritture, caso `ask` con Reason "decisione cambiata con dati aggiornati".
2. Prima di ogni passo: `AppendAction` con lo step `Done=false` e `Before` (snapshot JSON del campo toccato); dopo: `Done=true`.
3. Passi per `KeepCopyTrashOriginal`: (a) metadati da originale a copia — titolo solo se l'originale non è uguale al suo nome file, descrizione, tag (unione; esclusi tag `flickrsync:*` e `guard:*`), geo, persone, privacy = originale; (b) trash originale = `SetPerms` tutto false + `AddTags flickrsync:trash=YYYY-MM-DD`.
4. `ReplaceOriginal`: `DownloadOriginal` → `BackupDir/original.<fmt>` + `meta.json` (Snapshot); `Replace`; nuovo `Snapshot`: se `Taken` o `Geo` cambiati → `SetDates`/`SetGeo` ai valori precedenti. Se la descrizione contiene un link di flickr-motion-scanner (tag `flickrmp:status`), `Action` porta `MotionNote=true` per il journal. `ReplaceOriginalTrashCopy` = questo + trash copia (con stats copia rilette dal vivo subito prima).
5. Errore su un passo → `Action.Status="partial"`, caso `partial`, nessun altro passo; ritorna errore.
6. `Undo`: passi `Done` in ordine inverso con l'operazione inversa (`Replace` col file di backup, `SetPerms(Before)`, `SetMeta(Before)`, `RemoveTag` per tag aggiunti (id da Snapshot fresco), `SetDates/SetGeo/RemoveGeo`, `RemovePerson`); caso → `undone`.
7. `Purge`: foto con tag `flickrsync:trash=<data>` più vecchie di `olderThan`, escluse quelle con tag `guard:*`; con `confirm=false` solo elenco; `confirm=true` richiede `CheckPerms=="delete"`, altrimenti errore "serve token con permesso delete: rilanciare authorize con perms=delete".

- [ ] **Step 1: Test** (fake Flickr in memoria che registra le chiamate)

```go
func TestExecuteKeepCopyCopiesMetaAndPrivacy(t *testing.T) // orig public, desc "mare", tag "sardegna", person N1; copia private → copia: public, desc, tag, N1; orig private + tag flickrsync:trash=2026-10-28
func TestExecuteReplaceBacksUpAndRestoresDateGeo(t *testing.T) // dopo Replace il fake cambia Taken → SetDates col valore vecchio; backup/original.jpg esiste
func TestExecuteRedecidesOnLiveStats(t *testing.T) // CaseRec dice row1, ma copia live ha Faves=1 e orig Comments=1 → nessuna scrittura, caso ask
func TestExecutePartialFailureIsUndoable(t *testing.T) // SetPerms fallisce dopo Replace → status partial; Undo → Replace col backup chiamato, caso undone
func TestUndoKeepCopyRestoresBoth(t *testing.T) // dopo Undo: orig privacy e tag originali, copia com'era
func TestPurgeSkipsGuardAndNeedsDelete(t *testing.T) // foto con guard:hidden esclusa; confirm con perms write → errore
```

- [ ] **Step 2–4:** FAIL → implementare → PASS
- [ ] **Step 5:** `git commit -m "feat(execute): reversible actions with live re-decision"`

---

### Task 7: Report (notifiche + journal) e CLI

**Files:**
- Create: `internal/report/report.go`, `internal/report/report_test.go`, `cmd/flickr-sync/main.go`, `cmd/flickr-sync/main_test.go`

**Interfaces:**
- Produces (report):
  - `type Report struct { JournalDir string; Notify func(title, body string) error; Now func() time.Time }` — `Notify` default = `exec notify-send -i image-x-generic`.
  - `func (r *Report) Done(a store.Action, c store.CaseRec)` — riga in coda a `JournalDir/YYYY_MM_DD.md`: `- flickr-sync: <descrizione azione> [<titolo>](https://www.flickr.com/photos/lorello/<id>) (azione #<a.ID>, undo: \`flickr-sync undo <a.ID>\`)`; crea il file se manca; se il file non termina con `\n` lo aggiunge prima.
  - `func (r *Report) Batch(n int)` — a fine `scan`/`approve` con n>0 azioni eseguite: notifica "flickr-sync: N foto aggiornate su Flickr".
  - Se `a.MotionNote`, la riga di journal aggiunge "— era una Motion Photo con link del motion-scanner, controllare".
  - `func (r *Report) Task(key, marker, text, cmd string) error` — se nel journal di oggi o in quelli degli ultimi 14 giorni esiste già un blocco con `flickr-sync:: <key>`, aggiorna solo il marcatore; altrimenti appende in coda al journal di oggi:
    ```
    - TODO flickr-sync: decidere su [PXL_…](link) — originale e copia hanno entrambe statistiche (riga 4)
      flickr-sync:: PXL_20260913_162329255.MP
      comando:: `flickr-sync show PXL_20260913_162329255.MP` oppure /flickr-decisioni
    ```
  - Usi: caso `ask` → `TODO` (key = case ID); caso `wait` o `partial` → `DOING` (partial con comando `flickr-sync undo <a>` / `retry`); caso eseguito/risolto/undone → `DONE` sul blocco esistente (se c'era) + riga `Done`; foto nel cestino da più di 30 giorni → un solo `TODO` (key `purge`) "cancellare definitivamente N foto dal cestino" con comando `flickr-sync purge --older-than 30d` (elenco) e `--yes` (esecuzione, lanciata dall'utente).
  - `func (r *Report) Pending(n int)` — notifica "flickr-sync: N decisioni in attesa — apri claude e usa /flickr-decisioni"; solo se `n` > numero dell'ultima notifica (memorizzato nello store).
- Produces (CLI, output testuale stabile, una riga per caso, leggibile da Claude):
  - `scan [--backlog]` — Scan → Diff (o Backlog al primo avvio / con flag) → per ogni evento costruisce `decide.Case` (FindByTitle base e copie, Snapshot) → `PutCase`; in `auto` esegue i casi non-Ask/non-Wait; casi `Wait` rivalutati a ogni scan; `Rewritten` passa da `visual.Same` prima; casi `undone`/`done` non rivalutati; salva `files.json`; notifica `Pending`.
  - `plan` — elenco casi `pending|wait|ask` con riga tabella, azione proposta, titoli, statistiche, privacy, link.
  - `pending` — solo `ask`.
  - `show <case>` — dettaglio completo di un caso (snapshot di tutte le foto coinvolte).
  - `approve <case>... | approve --next N` — esegue (consentito in `manual` e `auto`; in `dry-run` rifiuta con messaggio).
  - `decide <case> keep-copy|replace-original|skip` — risoluzione manuale di un Ask (sempre con backup/undo).
  - `undo <action>`, `retry <case>`, `log [N]`, `mode [dry-run|manual|auto]`, `purge [--older-than 30d] [--yes]`, `status` (modalità, conteggi per stato, perms token).

- [ ] **Step 1: Test**

```go
func TestJournalAppendsLine(t *testing.T)   // file senza \n finale → riga aggiunta su nuova linea; contenuto preesistente intatto
func TestPendingNotifiesOnlyOnIncrease(t *testing.T)
func TestTaskAppendThenMarkDone(t *testing.T) // Task("X","TODO",…) appende blocco con flickr-sync:: X; Task("X","DONE",…) cambia solo "TODO"→"DONE" su quella riga, resto del file byte-identico
func TestTaskFindsBlockInOlderJournal(t *testing.T) // blocco in journal di 3 giorni fa → aggiornato lì, niente duplicato oggi
func TestTaskIgnoresUserLines(t *testing.T) // riga utente "- TODO flickr-sync" senza proprietà → non toccata
func TestApproveRefusedInDryRun(t *testing.T) // exit code != 0, nessuna chiamata di scrittura
func TestScanSkipsUndoneCase(t *testing.T)  // caso undone + file ancora presente → nessuna nuova azione anche in auto
func TestScanWaitBecomesReplace(t *testing.T) // Wait a T, scan a T+25h senza copia su Flickr → caso pending ReplaceOriginal (row 5)
```

- [ ] **Step 2–4:** FAIL → implementare → PASS
- [ ] **Step 5:** `git commit -m "feat: CLI, desktop notifications and Logseq journal"`

---

### Task 8: Skill Claude, deploy systemd, registro agenti

**Files:**
- Create: `.claude/skills/flickr-decisioni/SKILL.md`, `deploy/flickr-sync.service`, `deploy/flickr-sync.timer`, `deploy/flickr-sync-failed.service`, `Makefile`, `README.md`
- Create/Modify (fuori repo): `~/Documenti/Logseq/pages/Agente flickr-sync.md`, append in `~/Documenti/Logseq/pages/Agenti.md`

**Contenuti decisi:**
- SKILL.md: lancia `flickr-sync status` e `flickr-sync pending` / `plan`; per ogni caso usa `show <case>`; presenta titoli, statistiche, privacy, link e la riga di tabella; **mai** scaricare o aprire immagini (né via URL né da disco): l'utente guarda dal link; esegue solo `decide`/`approve`/`undo`/`retry`/`mode` su richiesta esplicita; dopo ogni esecuzione mostra `log 5`. Descrizione frontmatter in modo che triggeri su "decisioni flickr", "flickr-sync", "/flickr-decisioni".
- `flickr-sync.service`: `Type=oneshot`, `ExecStart=%h/bin/flickr-sync scan`, `EnvironmentFile=/run/user/%U/env_secrets` (tmpfs scritto da `personal-secrets-load`; formato `export VAR=…`: verificare che systemd lo legga, altrimenti wrapper `bash -c 'source …; exec …'`), `OnFailure=flickr-sync-failed.service` (notify-send come motion-scanner).
- `.timer`: `OnBootSec=15min`, `OnUnitActiveSec=1h`, `Persistent=true`.
- `Makefile`: `test`, `build` (`go build -o ~/bin/flickr-sync ./cmd/flickr-sync`), `install-units` (copia + `systemctl --user daemon-reload`). **Non** abilitare il timer: lo abilita l'utente dopo la palestra.
- Pagina Logseq: in testa una query delle attività aperte `{{query (and (property flickr-sync) (task TODO DOING))}}`; proprietà `tipo:: agente`, `descrizione::`, `stato:: palestra (dry-run)`, `macchine:: eboshi`, `repo:: ~/src/flickr/flickr-sync`, `regole-dure::` (mai cancellare dati con statistiche, cestino reversibile, nessun pixel a LLM).

- [ ] **Step 1:** scrivere i file; `make test` → PASS; `make build` → `~/bin/flickr-sync status` stampa `modalità: dry-run` e perms `write`.
- [ ] **Step 2:** `systemd-analyze --user verify deploy/flickr-sync.service deploy/flickr-sync.timer` → nessun errore.
- [ ] **Step 3:** `git commit -m "feat: claude skill, systemd units, docs"`

---

### Task 9: Palestra sull'arretrato (con l'utente)

Nessun codice nuovo salvo fix. Si fa **insieme all'utente**, mostrando solo testo/metadati.

- [ ] **Step 1:** `flickr-sync scan --backlog` in `dry-run`; `flickr-sync plan` → riportare all'utente i conteggi per riga di tabella (atteso ordine di grandezza: ~33 casi con doppione su Flickr, pochi `Rewritten`) e qualche caso esempio per riga.
- [ ] **Step 2:** l'utente controlla i link e conferma la logica; `mode manual`.
- [ ] **Step 3:** `approve --next 3` (lotto piccolo, preferibilmente una riga diversa per caso) → l'utente verifica su Flickr → prova di `undo` su uno → `retry` + `approve`.
- [ ] **Step 4:** lotti successivi su richiesta; Ask risolti via `/flickr-decisioni`.
- [ ] **Step 5:** solo su via libera esplicito: `mode auto`, `systemctl --user enable --now flickr-sync.timer`; aggiornare pagina Logseq `stato:: attivo`.
