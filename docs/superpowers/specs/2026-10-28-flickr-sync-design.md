# flickr-sync — design

Data: 2026-10-28. Stato: bozza da approvare.

## Perché

Le foto del Pixel arrivano su Flickr dall'app Flickr (upload automatico) e su eboshi via
Syncthing (`~/Inbox/Pixello DCIM`). Quando l'utente modifica una foto nell'app Google Foto
sul telefono (crop, raddrizza, filtri) **dopo** che è già su Flickr, Flickr resta con la
versione vecchia: l'app Flickr non si accorge delle modifiche. `flickr-sync` colma il buco:
rileva la modifica dai file locali e porta su Flickr la versione modificata, conservando il
più possibile la storia della foto su Flickr (ID, URL, viste, preferiti, commenti, album,
gruppi).

Nome scelto dall'utente: `flickr-sync`, perché in futuro coprirà anche il verso opposto
(modifiche fatte su Flickr riportate a casa). In v1 solo Google Foto → Flickr.

## Come si modifica sul telefono (verificato sui file, 2026-10-28)

Due modi di salvare nell'editor di Google Foto, entrambi da gestire:

1. **"Salva"** — il file viene riscritto sul posto: stesso nome, mtime nuovo, Syncthing lo
   aggiorna su eboshi (la versione precedente finisce in `.stversions`, versioning trashcan,
   30 giorni). Raro: 8 file attuali in `Camera/`. Su Flickr il titolo resta uguale, quindi
   **è visibile solo dal lato file**.
2. **"Salva come copia"** — nasce `PXL_…~2.jpg` (`~3`, … per modifiche successive),
   l'originale resta finché l'utente non lo cancella a mano dall'app. 136 file `~N` in
   `Camera/`, 126 senza più l'originale accanto.

## Cosa c'è su Flickr (sondaggio in sola lettura sulle ultime 3000 di 54.380 foto)

- Il titolo assegnato dall'app Flickr è il nome file senza estensione
  (es. `PXL_20260913_162329255.MP~2`). È la chiave di aggancio file ↔ foto Flickr.
- L'app Flickr carica anche le copie `~N`: 560 nelle ultime 3000. Solo in 33 casi c'è su
  Flickr anche l'originale; negli altri Flickr ha già solo la versione modificata (nulla da
  fare).
- I 33 doppioni: 21 entrambi a statistiche zero, 7 originale zero / copia con statistiche,
  3 originale con statistiche / copia zero, 2 entrambi con statistiche.
- Fuori ambito ma notato: 47 coppie con titolo identico (doppio upload dell'app). Non
  vanno toccate da v1.

## Obiettivi

- Rilevare i due casi sopra e allineare Flickr secondo la tabella decisionale.
- Smaltire l'arretrato (i doppioni esistenti e i file "Salva" già presenti) come
  **palestra**: è il banco di prova per confermare la logica con l'utente prima
  dell'automatico.
- Ogni azione visibile (notifica desktop + riga nel journal Logseq) e **reversibile**.
- Casi dubbi mai decisi dall'agente: messi in coda e risolti in conversazione con Claude.

## Non obiettivi (v1)

- Verso Flickr → locale (arriverà dopo, il nome lo prevede).
- Gateway Flickr condiviso / cache metadati condivisa (idea [[Flickr gateway]], dopo).
  L'agente può essere "sprecone" di chiamate come gli altri.
- Modifiche fatte da photos.google.com (non toccano il file sul telefono).
- Cartelle diverse da `Pixello DCIM` (WhatsApp, Privacy Safe, ecc.).
- Video: v1 solo JPEG. *Scelta dell'autore del design.*
- Doppioni a titolo identico (i 47 sopra).

## Anti-obiettivi (fallimento anche se "funziona")

- Perdere dati pubblicati: viste, preferiti, commenti, album, gruppi, persone, note.
- Un'azione che non si può annullare.
- Contenuto delle immagini mandato a un LLM esterno (Claude incluso): Claude vede solo
  metadati, statistiche e link; la foto la guarda l'utente nel browser. Regola dura comune
  agli agenti foto (cfr. `.M`), anche se queste foto non vengono da `.M`.
- Cambiare la privacy di una foto fuori dai due casi previsti (cestino, e copia che
  eredita la privacy dell'originale — sotto). Mai rendere pubblica una foto che
  flickr-guard ha nascosto.

## Regola dura

**Mai buttare via contenuto pubblicato con statistiche non zero.** "Statistiche" = viste,
preferiti, commenti, appartenenza a gruppi, note. Se un'azione le farebbe perdere,
l'agente non agisce e chiede. Non contano come statistiche (decisioni utente 2026-10-29):
le persone taggate e gli album, automatici o no, perché li imposta il proprietario o l'app
stessa. **Gli album si copiano, non contano**: prima di cestinare una foto, i suoi album
non automatici vengono aggiunti alla foto che resta (album automatici: "Auto caricamento",
"Auto Upload"; elenco modificabile con `FLICKRSYNC_AUTO_ALBUMS`, titoli separati da virgola;
li riempie già l'app). `purge` rifiuta comunque una foto ancora in un album non automatico
("ancora in un album"): cancellarla la toglierebbe dall'album.

Le statistiche si **rileggono dal vivo** subito prima di ogni azione distruttiva
(replace o cancellazione), mai da dati vecchi della scansione.

## Tabella decisionale (decisa con l'utente)

Per una foto modificata localmente (`X~N.jpg` nuova, o `X.jpg` riscritta):

| Originale `X` su Flickr | Copia `X~N` su Flickr | Azione |
|---|---|---|
| zero statistiche | zero statistiche | tieni la copia, cestina l'originale |
| zero statistiche | con statistiche | tieni la copia, cestina l'originale |
| con statistiche | zero statistiche | replace del file dell'originale con la copia, cestina la copia |
| con statistiche | con statistiche | **chiedi** |
| presente (qualsiasi) | non caricata | replace del file dell'originale |
| non caricato | presente | nulla |
| `X` riscritta sul posto, presente | — | replace del file di `X` |

Principio: si tiene la versione modificata ("sarà migliore"); il replace chirurgico
sull'originale si fa per salvarne la storia quando ce l'ha. Il replace usa l'API Flickr
`replace` (stesso photo ID: restano titolo, descrizione, tag, commenti, preferiti, album).

**Riga "copia non caricata": periodo di grazia.** L'app Flickr carica da sola le copie
`~N` (560 nelle ultime 3000), ma con ritardo. Il caso resta in attesa per 24 ore dalla
comparsa del file locale; solo se dopo 24 ore la copia non è su Flickr si fa il replace
dell'originale. Se nel frattempo arriva, si applica la riga corrispondente. *Scelta
dell'autore del design.*

**Data di scatto e geo dopo un replace.** Flickr può rileggerle dal file nuovo (Google Foto
può alterare l'EXIF; l'utente può averle corrette a mano su Flickr). Dopo ogni replace,
se data di scatto o geo su Flickr sono cambiate, si rimettono i valori salvati prima.
L'undo ripristina anche questi. *Scelta dell'autore del design*, coerente con "conservare
i dati già su Flickr".

**Quando si tiene la copia e si cestina l'originale** (righe 1 e 2), prima del cestino si
copiano dall'originale alla copia (decisione dell'utente):
- titolo, se scritto a mano (diverso dal nome file);
- descrizione;
- tag (unione con quelli della copia);
- geo;
- persone taggate;
- album non automatici dell'originale (e delle copie inferiori cestinate) a cui la copia non
  appartiene (decisione utente 2026-10-29); con il replace e il cestino della copia (riga 3)
  sono gli album della copia a passare all'originale;
- **privacy: la copia prende la privacy dell'originale.**

Eccezione: se la copia è stata resa privata da flickr-guard, non la si rende pubblica;
il caso va in coda "chiedi". *Scelta dell'autore del design*, per non annullare una
decisione di guard. Tutto ciò che si copia viene salvato prima nel registro azioni, così
l'undo rimette la copia com'era.

**Stesso titolo: modifica "Salva" di Google Foto** (decisione utente 2026-10-29, palestra).
Una modifica sul posto in Google Foto riscrive `X.jpg`; l'app Flickr la ricarica come foto
NUOVA con lo stesso titolo `X`. Con esattamente 2 foto `X` (non cestinate), nessuna copia
`~N` su Flickr ed evento sul file locale originale (non una `~N`), il CLI scarica
l'originale di entrambe e ne confronta l'md5 con quello del file locale: se ne combacia
esattamente una, quella è la "copia" (modificata) e l'altra l'"originale", e si applicano
le righe 1-4 (il titolo, uguale, non si copia; il replace usa il file locale, che ha gli
stessi byte della copia). Con 0 o 2 corrispondenze, o 3+ foto con lo stesso titolo (md5 non
confrontato), resta "chiedi" (titolo ambiguo, il motivo cita l'esito md5). L'md5 si calcola
solo per questi casi; `decide.Decide` resta puro (riceve `Case.DupCopyID`, salvato nel caso,
così la ri-decisione dal vivo dell'esecutore riproduce la stessa divisione).

Con più copie (`~2`, `~3`): conta la più recente come versione modificata; le altre copie
seguono la stessa regola (cestinabili solo se a zero, altrimenti chiedi). *Scelta
dell'autore del design.*

## Reversibilità

- **Prima di ogni replace**: scaricare l'originale Flickr (il file, non una miniatura) e
  salvare i metadati completi (titolo, descrizione, tag, privacy, date, geo, album, gruppi)
  in uno store locale. Undo = replace di ritorno con il file salvato.
- **Cestino invece di cancellazione**: "cestinare" in v1 = rendere privata la foto, tag
  macchina `flickrsync:trash=<data>` e registrare la privacy precedente. Undo = ripristino
  privacy e rimozione tag. La cancellazione definitiva è un comando separato
  (`purge`) lanciato dall'utente (o da Claude su sua richiesta), mai dal timer. *Scelta
  dell'autore del design*: l'utente ha chiesto di poter "tornare sempre indietro", e su
  Flickr una cancellazione non si annulla.
- Foto già privata da cestinare (es. nascosta da guard): il cestino è il solo tag. `purge`
  mostra sempre l'elenco e chiede conferma; le foto con tracce di guard (tag/stato),
  con statistiche o ancora in un album non automatico vengono escluse da `purge` e
  segnalate. *Scelta dell'autore del design.*
- **Registro azioni** locale, append-only: ogni azione ha un id, cosa ha fatto, perché
  (riga della tabella), stato prima/dopo. `undo <id>` la annulla.
- Backup e registro vivono in locale su eboshi (es. `~/.local/share/flickr-sync/`), mai in
  git, mai in cartelle Syncthing.

## Modalità e palestra

1. **dry-run** (default): l'agente rileva e scrive il piano, non tocca Flickr.
2. **palestra sull'arretrato**: un comando produce il piano completo dell'arretrato
   (i 33 doppioni + i file "Salva" + eventuali altri trovati), leggibile caso per caso con
   link Flickr. L'utente lo rivede (anche via Claude), poi si esegue **a piccoli lotti**
   approvati esplicitamente; dopo ogni lotto l'utente controlla su Flickr e può fare undo.
3. **automatico**: solo dopo esplicito via libera dell'utente (stile `guardctl
   enable-auto`), l'agente col timer esegue da solo le righe chiare della tabella. Le
   righe "chiedi" restano sempre in coda.

## Rilevamento

- **Caso "Salva come copia"**: nuovo file `X~N.jpg` in `Pixello DCIM`; cercare su Flickr
  le foto con titolo `X` e `X~N`.
- **Caso "Salva"**: file `X.jpg` con mtime cambiato rispetto all'ultimo visto. Per
  l'arretrato (nessuno stato precedente): candidato se l'mtime del file è successivo alla
  data di upload della foto Flickr con titolo `X`. Conferma consigliata: confrontare il
  file locale con l'originale Flickr (hash o dimensione) per evitare replace inutili — il
  builder verifica se Flickr conserva l'originale byte per byte.
- **Riscrittura senza cambio visibile** (Google Foto riscrive il file anche quando si
  cambia solo data o luogo): se dimensioni e impronta percettiva dei pixel (calcolata in
  locale, nessun LLM) coincidono con l'originale Flickr, niente replace; solo riga di log.
  *Scelta dell'autore del design.*
- Lo stato locale (file visti, mtime/hash) serve a non riprocessare; primo avvio = foto
  di riferimento + arretrato come sopra.
- File ancora in scrittura da Syncthing (`.syncthing.*.tmp`) e file in `.stversions` si
  ignorano.
- Ricerca su Flickr: libera al builder. Suggerimento: il nome `PXL_YYYYMMDD_HHMMSSmmm`
  contiene data/ora di scatto (UTC) → `people.getPhotos`/`photos.search` con finestra su
  `date_taken` e confronto esatto del titolo.

## Interfaccia per le decisioni (decisa con l'utente)

- Le richieste vanno in una coda locale; notifica desktop "flickr-sync: N decisioni in
  attesa".
- L'utente apre `claude` e usa una skill (es. `/flickr-decisioni`): Claude legge la coda,
  presenta ogni caso (titoli, statistiche, privacy, link Flickr), l'utente risponde a
  parole, Claude esegue con i comandi della CLI.
- Gli stessi comandi funzionano a mano senza Claude (`pending`, `plan`, `approve <id>`,
  `undo <id>`, `purge`…; nomi liberi al builder).
- La skill sta nel repo (`.claude/skills/`), versionata. *Scelta dell'autore del design*,
  coerente con la preferenza dell'utente per config condivise nel repo.

## Notifiche e journal

- Notifica desktop (`notify-send`) per: lotto di azioni eseguito, decisioni in attesa,
  errore del servizio (OnFailure come flickr-motion-scanner).
- Journal Logseq del giorno (`~/Documenti/Logseq/journals/YYYY_MM_DD.md`): una riga per
  azione eseguita, in coda al file, mai riscrivendo righe esistenti. Es.
  `- flickr-sync: sostituito file di [PXL_…](link) con la versione modificata (azione #12)`.
- Pagina `Agente flickr-sync` nel registro agenti (`pages/Agenti.md`), con proprietà
  `tipo:: agente`, `descrizione::`, `stato::` come le altre.

## Vincoli tecnici

- Macchina: eboshi (dove arriva `Pixello DCIM`). Timer systemd utente, ogni ora come
  flickr-motion-scanner. *Scelta dell'autore del design.*
- Go, come flickr-guard e flickr-motion-photos; client OAuth stdlib in
  `flickr-motion-photos/internal/flickrclient` da riusare (è `internal`: va copiato o
  estratto). Credenziali già in "Personal Secrets": `FLICKRGO_API_KEY`,
  `FLICKRGO_API_SECRET`, `FLICKR_OAUTH_TOKEN`, `FLICKR_OAUTH_TOKEN_SECRET` (il token deve
  avere permesso `delete`/`write` per replace e privacy: verificare).
- Repo nuovo `~/src/flickr/flickr-sync` (il vecchio `~/src/flickr/flickrsync`, PHP 2014,
  non c'entra).
- Disco di sistema eboshi quasi pieno: backup degli originali su `/home`.

## Interazioni con gli altri agenti

- **flickr-guard** (Calcifer): verificato nel codice (`internal/guard/guard.go`): guard
  riesamina ogni foto pubblica il cui `lastupdate` cambia, quindi una foto pubblica
  sostituita viene riclassificata da sola. Guard ignora le foto private: il cestino non
  lo confonde.
- **flickr-motion-scanner**: una Motion Photo modificata può perdere il video in coda;
  se la foto sostituita aveva il link del motion-scanner in descrizione, segnalarlo nel
  journal. Nessuna modifica automatica alla descrizione in v1.

## Lasciato al builder

Struttura del codice, formato dello store locale (SQLite o file), nomi dei comandi,
strategia di ricerca su Flickr, gestione rate limit/ritentativi, dimensione dei lotti
della palestra, testo esatto di notifiche e righe di journal.
