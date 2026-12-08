# flickr-sync

CLI Go (nessuna dipendenza esterna) che porta su Flickr le modifiche fatte in Google Foto alle foto Pixel (`PXL_*.jpg` in `~/Inbox/Pixello DCIM`, via Syncthing), in modo reversibile. Le decisioni dubbie finiscono in una coda risolta dall'utente (anche con la skill `/flickr-decisioni`).

## Come funziona

`scan` rileva i file locali (copia `X~N.jpg` nuova, oppure `X.jpg` riscritta sul posto), cerca su Flickr le foto con lo stesso titolo (nome file senza `.jpg`) e applica la tabella decisionale:

| Originale `X` su Flickr | Copia `X~N` su Flickr | Azione |
|---|---|---|
| zero statistiche | zero statistiche | tieni la copia, cestina l'originale |
| zero statistiche | con statistiche | tieni la copia, cestina l'originale |
| con statistiche | zero statistiche | sostituisci il file dell'originale con la copia, cestina la copia |
| con statistiche | con statistiche | chiedi (`ask`) |
| presente (qualsiasi) | non caricata (dopo 24 ore) | sostituisci il file dell'originale |
| non caricato | presente | nulla |
| `X` riscritta sul posto, presente | n/a | sostituisci il file di `X` (saltato se visivamente identico) |

Regole aggiuntive:

- Periodo di grazia: 24 ore dalla mtime del file locale (`wait`), sia quando la copia non è ancora su Flickr, sia quando una `~N` locale più recente non è ancora arrivata (con una `~N` più vecchia già su Flickr). Passate le 24 ore, nel secondo caso il caso va in `ask`.
- Se né originale né copia sono su Flickr il caso è `nothing-yet` per 120 giorni dalla mtime del file locale (l'app Flickr può caricare con mesi di ritardo; per cambiarlo `FLICKRSYNC_NOTHING_YET_DAYS=N`), poi resta "nulla". Nella prima settimana si ricontrolla a ogni scan, poi una volta al giorno (ogni controllo è una ricerca su Flickr). Un caso chiuso per scadenza con una finestra più corta torna `nothing-yet` se il file rientra nella finestra attuale.
- Stesso titolo (modifica "Salva" di Google Foto, ricaricata dall'app Flickr come foto nuova con lo stesso titolo): con esattamente 2 foto `X` e nessuna `~N` su Flickr, `scan` confronta l'md5 dell'originale di ognuna col file locale `X.jpg`; se ne combacia una sola, quella è la copia modificata e l'altra l'originale, e valgono le righe 1-4 (`show` mostra `titolo doppio: md5: ...`). Anche `decide keep-copy|replace-original` usa questa divisione.
- `ask` anche quando: un titolo è ambiguo (2+ foto con lo stesso titolo non risolte via md5: nessuna o entrambe uguali al file locale, 3+ foto, copie `~N` presenti), una copia inferiore ha statistiche, la copia ha tag `guard:hidden`/`guard:review` e la sua privacy differisce da quella dell'originale, una foto già nel cestino ha un tag guard.
- Le foto già nel cestino (tag `flickrsync:trash=` messo dal proprietario) sono ignorate.
- Quando si tiene la copia, questa eredita dall'originale titolo (se scritto a mano), descrizione, tag, geo, persone, album non automatici e privacy. In ogni azione gli album non automatici di ogni foto cestinata passano alla foto che resta (riga 3: dalla copia all'originale); subito prima del cestino la foto cestinata esce (passo `remove_from_album`) da ogni album non automatico in cui ora c'è la foto che resta, così nell'album resta una sola immagine. Mai da un album dove la foto che resta non c'è; gli album automatici non si toccano. L'undo la rimette negli album (`photosets.addPhoto`: torna in fondo all'ordine dell'album).
- Prima di eseguire un caso `pending` (`approve`, timer) l'esecutore rifà la ricerca per titolo e rilegge tutte le foto: una copia caricata dopo lo scan entra nel caso e, se cambia la decisione, il caso va in `ask` senza scrivere nulla.
- Se c'è una copia ma nessun originale su Flickr basta la presenza (riga 6 o `nothing-yet`): le foto non vengono lette (`show` le segna `non letta`).
- A parità di `~N` (stesso file in due cartelle, es. `Camera/` e radice) vale il file con mtime più recente, poi il path lessicograficamente ultimo.

Persone taggate e album (automatici o no) non contano come statistiche: li imposta il proprietario o l'app, e gli album non automatici si copiano sulla foto che resta. `purge` però non cancella una foto ancora in un album non automatico (`esclusa: ... (ancora in un album)`). Album automatici ("Auto caricamento", "Auto Upload"), non copiati: per cambiarne l'elenco `FLICKRSYNC_AUTO_ALBUMS="Titolo 1,Titolo 2"`. L'album "Cestino flickr-sync" conta sempre come automatico, qualunque sia l'elenco.

Le statistiche (views, preferiti, commenti, note, gruppi) sono rilette dal vivo prima di ogni passo distruttivo. Il cestino è una foto privata con tag `flickrsync:trash=YYYY-MM-DD`; non si cancella mai se non con `purge`.

Ogni foto cestinata entra anche nell'album **"Cestino flickr-sync"** (passo `add_to_trash_album`, dopo il passo `trash`; nessun tag in più), per vederle tutte insieme su Flickr. L'id dell'album sta in `trash-album.json` nella cartella di stato ed è verificato con `photosets.getInfo`; se manca o l'album non esiste più, lo si cerca per titolo fra gli album dell'utente (`photosets.getList`) e solo se non c'è lo si crea (`photosets.create`) con la foto cestinata come copertina. L'album non conta come album per statistiche, copia/rimozione degli album né `purge`; è privato di fatto perché contiene solo foto private. L'undo toglie la foto dall'album; la creazione dell'album non si annulla (resta, magari vuoto: Flickr lo cancella se se ne toglie l'ultima foto, e allora al cestino successivo lo si ricrea).

## Comandi

```
flickr-sync [--root DIR] [--source DIR] [--journal-dir DIR] <comando>
  scan [--backlog] [--limit N]   rileva e valuta (--limit: al massimo N foto con eventi)
  plan | pending         casi in coda (pending, wait, nothing-yet, ask) | solo ask
  show <caso>            dettaglio
  approve <caso>... | approve --next N
  decide <caso> keep-copy|replace-original|skip
  undo <azione>          retry <caso>          log [N]
  mode [dry-run|manual|auto]
  purge [--older-than 30d] [--yes]
  albums-cleanup [--yes]
  status
```

Stati: pending, wait, nothing-yet, ask, done, partial, undone, undo_partial, skipped. Uscite: 0 ok, 1 errore, 2 autenticazione, 3 altra istanza.

Credenziali da env: `FLICKRGO_API_KEY`, `FLICKRGO_API_SECRET`, `FLICKR_OAUTH_TOKEN`, `FLICKR_OAUTH_TOKEN_SECRET` (`personal-secrets-load`). Stato e backup in `~/.local/share/flickr-sync/`; journal Logseq in `~/Documenti/Logseq/journals/` (solo append, blocchi `TODO`/`DOING`/`DONE`).

## Palestra (dry-run)

1. `flickr-sync status`: modalità `dry-run`, token con permessi `write`.
2. `flickr-sync --journal-dir /tmp/flickr-sync-journal scan --backlog --limit 20`, poi `plan` e `show <caso>` per controllare cosa farebbe. `--limit N` tratta al massimo N foto con eventi per run: le altre non vengono segnate come viste in `files.json` e si ripresentano allo scan successivo: i run seguenti vanno lanciati **senza** `--backlog` (`scan --limit N`), altrimenti si rivalutano sempre le stesse prime N foto.
3. In `dry-run` non si scrive su Flickr. Passare a `mode manual` e usare `approve` su pochi casi (`approve --next 3`), verificando con `log`.
4. Solo dopo, valutare `mode auto`: il timer esegue le sole azioni non-`ask`.

## Chiamate API

La chiave API è condivisa con flickr-motion-scanner (limite Flickr ~3600 chiamate/ora per chiave): il client lascia almeno 1 secondo fra due chiamate REST (`Config.MinInterval`, impostato da `NewFromEnv`; upload/replace e download dei file non sono rallentati). Per l'arretrato usare `scan --limit N`.

## Undo

`flickr-sync log` mostra le azioni; `flickr-sync undo <azione>` inverte i passi completati (anche per azioni `partial`). Regole:

- **Ordine**: per uno stesso caso si annulla dalla più recente; un undo di un'azione più vecchia viene rifiutato ("annullare prima l'azione più recente …").
- Un caso annullato non viene riproposto finché non si fa `retry <caso>`.
- **Dopo un undo** (o un'azione interrotta) una modifica nuova porta il caso in `ask` con `AfterUndo`: da lì ogni valutazione (nuovi eventi, `scan --backlog`) dà ancora `ask` e il timer non lo esegue mai; lo sbloccano solo `retry <caso>` o `decide <caso> …`.
- **Azione interrotta** (`partial`): il blocco `DOING` "azione interrotta a metà" resta aperto nel journal finché l'azione non è annullata o il caso eseguito; `show` e il motivo dell'`ask` citano l'azione e il comando `flickr-sync undo <id>`.
- **Processo ucciso a metà** (azione rimasta `running`): `approve` e `decide` rifiutano il caso; `undo <id>` la annulla, `retry <caso>` la chiude come `partial` e rivaluta il caso.
- **Privacy e permessi**: ogni `setPerms` (cestino, privacy ereditata dalla copia, undo) ripassa `perm_comment`/`perm_addmeta` letti dalla foto, che quindi non cambiano; i valori sono salvati nel log per l'undo. Solo se Flickr non li riporta si usano 3 (commenti: tutti) e 2 (metadati: contatti).

## albums-cleanup (azioni già eseguite)

Le azioni eseguite prima del passo `remove_from_album` hanno lasciato le foto cestinate negli album dove è stata aggiunta la foto che resta, e fuori dall'album cestino. `flickr-sync albums-cleanup` (prende il lock; rifiutato in `dry-run`) rilegge da Flickr, per ogni azione `done` del log (non `undone`/`partial`), la foto che il caso tiene (`Keep` o `ReplaceTarget` della decisione) e ogni foto cestinata da quell'azione, ed elenca cosa farebbe: `a0012: tolgo 551... da 'the joy of dressing'` (stessa regola: solo album non automatici in cui c'è la foto che resta) e `a0012: aggiungo 551... all'album 'Cestino flickr-sync'` (solo foto ancora nel cestino). Con `--yes` lo esegue: le scritture di ogni caso sono **una nuova azione** (passi `remove_from_album` e `add_to_trash_album`, riga DONE nel journal) annullabile con `undo`. Il caso resta `done` con lo stesso `ActionID`; per la regola dell'ordine l'azione di pulizia è ora la più recente del caso, quindi per annullare l'azione originale va annullata prima quella di pulizia. Rilanciarlo non rifà nulla di già fatto.

## Journal

Ogni azione conclusa scrive una riga con il link (titolo della foto come testo) a ogni foto coinvolta, es. `- flickr-sync: tenuta la copia [PXL_…~2](…/200), cestinato l'originale [PXL_…](…/100) (azione #a0001, undo: …)`; per la riga 3 l'originale sostituito e la copia cestinata, per `albums-cleanup` le foto spostate. Il blocco `TODO` "N casi pronti da approvare" quando il numero cambia viene chiuso (`DONE`) e sostituito da un blocco nuovo col numero aggiornato.

## Download e upload

Il download degli originali (backup prima di ogni replace) e l'upload del replace hanno un timeout di 5 minuti (client HTTP separato); le chiamate REST restano a 30 secondi.

## Purge

`purge` elenca le foto nel cestino più vecchie di 30 giorni; con `--yes` le cancella. Esclude (e segnala) le foto con tag guard, con statistiche, ancora in un album non automatico (l'album cestino non conta), e quelle tornate visibili (pubbliche, amici o famiglia: "di nuovo visibile"). Serve un token con permessi `delete` (quello attuale è solo `write`).

## Installazione

```
make test
make build            # ~/bin/flickr-sync
make install-units    # copia le unit in ~/.config/systemd/user e daemon-reload
```

Il timer NON viene abilitato dall'installazione. Dopo la palestra: `systemctl --user enable --now flickr-sync.timer`. Il servizio carica i secret da `/run/user/<uid>/env_secrets` (scritto da `personal-secrets-load`); se manca, fallisce e arriva la notifica.

## Sicurezza

- Mai cancellare dati con statistiche: cestino reversibile, cancellazione solo con `purge` manuale.
- Backup dell'originale prima di ogni sostituzione; ogni passo è nel log ed è annullabile.
- Mai rendere pubblica una foto con tag `guard:hidden` o `guard:review`.
- Nessun pixel a LLM: la skill legge solo l'output testuale della CLI.
- Un solo processo alla volta (lock).

## Album automatici dell'app ("Auto caricamento")

L'app mobile Flickr mette ogni foto caricata negli album "Auto caricamento" / "Auto Upload". flickr-sync li svuota (decisione 2026-12-06): toglie la foto dall'album e basta, privacy, statistiche e altri album restano. Elenco fisso, non segue `FLICKRSYNC_AUTO_ALBUMS` e non tocca mai "Cestino flickr-sync".

- `flickr-sync auto-albums` elenca le foto da togliere; `--yes` le toglie (rifiutato in dry-run), `--limit N` al massimo N.
- In `mode auto` ogni `scan` toglie fino a 100 foto per giro: l'arretrato si smaltisce un po' alla volta.
- Ogni giro è UNA azione (`auto-albums`) nel journal con link alle foto, annullabile con `flickr-sync undo <azione>`. Quando l'album si svuota Flickr lo cancella: l'undo delle foto di un album cancellato fallisce (l'app lo ricrea al caricamento successivo).

## Swarm (dal 2026-12)

Gira come job orario nello swarm di casa (stack `flickr-sync/` in `homelab-swarm`), solo su calcifer: un solo nodo scrive lo stato, Syncthing (`agenti-state`) ne tiene la copia. Immagine `ghcr.io/lorello/flickr-sync:sha-<commit>`, costruita da GitHub Actions a ogni push.

- `--env-file FILE`: righe `KEY=valore` (anche `export KEY=valore`) caricate nell'ambiente senza sovrascrivere quelle già presenti. Nel container è il secret swarm.
- Avvisi: con `TELEGRAM_BOT_TOKEN` e `TELEGRAM_CHAT_ID` vanno al bot Telegram, altrimenti `notify-send`. Uno `scan` fallito manda sempre un avviso (`scan fallito: ...`); i comandi interattivi no.
- Le unit in `deploy/` (timer systemd su eboshi con `personal-secrets-load`) restano come alternativa locale: mai attive insieme al job swarm.

## Pagina del cestino

A fine `scan` (e con `trash-page`) si rigenera `cestino.html` nella cartella di stato: ogni foto cestinata e non ancora cancellata, con motivo, foto tenuta al suo posto, anteprime, link a Flickr, comando `undo` e data da cui il purge la può cancellare. Le miniature vengono da `flickr.photos.getInfo` (una chiamata per foto, al massimo 300 nuove per giro) e restano in cache in `thumbs.json`. Gli URL delle miniature contengono il secret anche per le foto private: la pagina è un file locale, da non pubblicare.
