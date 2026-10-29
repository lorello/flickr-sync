---
name: flickr-decisioni
description: Guida le decisioni di flickr-sync (foto modificate in Google Foto da allineare su Flickr). Usare per "decisioni flickr", "flickr-sync", "/flickr-decisioni", quando l'utente vuole vedere i casi in attesa, approvarli o annullarli.
---

# Decisioni flickr-sync

Binario: `~/bin/flickr-sync`. Serve che i secret siano caricati (`personal-secrets-load` in una shell dell'utente). Nel Bash tool: `set -a; . /run/user/$(id -u)/env_secrets; ~/bin/flickr-sync <comando>`. Uscita 2 = autenticazione Flickr, 3 = altra istanza in esecuzione.

## Regole dure

- **Mai** scaricare o aprire immagini (né URL né file locali): l'utente guarda dai link. Si legge solo l'output testuale della CLI.
- Proattivamente solo comandi di lettura: `status`, `pending`, `plan`, `show <caso>`, `log`.
- `decide`, `approve`, `undo`, `retry`, `mode`, `purge`, `albums-cleanup --yes` solo su richiesta esplicita dell'utente, mai di iniziativa. Unica eccezione: `retry <caso>` su un caso `ask` vecchio (sotto), che rilegge Flickr ma non vi scrive — mai però su casi con `dopo annullamento: sì` o con un'azione `partial`/`running`/`undoing`/`undo_partial`: lì `retry` toglie una protezione e va chiesto all'utente.
- `approve` e `decide` (tranne `skip`) funzionano solo in modalità `manual` o `auto`: in `dry-run` vengono rifiutati. Il cambio di modalità lo decide l'utente.
- `decide <caso> keep-copy|replace-original` **può cestinare una foto che ha statistiche** (a differenza della tabella automatica). Prima di lanciarlo, elencare all'utente le statistiche (viste, preferiti, commenti, note, gruppi; persone e album sono mostrati ma non contano: gli album non automatici vengono copiati sulla foto che resta, e la foto cestinata esce da quelli in cui ora c'è la foto che resta) di ogni foto che finirebbe nel cestino, presi da `show`, e chiedere una conferma esplicita per quel caso.
- Undo dal più recente al più vecchio: per un caso con più azioni si annulla prima l'ultima (`flickr-sync log` per gli id); la CLI rifiuta un undo fuori ordine.
- Dopo ogni comando di scrittura mostrare `flickr-sync log 5`.
- Ogni foto cestinata finisce anche nell'album privato "Cestino flickr-sync" (passo `add_to_trash_album`, annullato dall'undo). L'album conta come automatico: non è una statistica, non si copia, non blocca `purge`.
- `albums-cleanup` (senza `--yes`, solo lettura ma prende il lock; rifiutato in `dry-run`) elenca, per le azioni già eseguite, le foto cestinate da togliere dagli album dove c'è la foto che resta (`a0012: tolgo … da '…'`) e da mettere nell'album cestino. Con `--yes` (solo su richiesta) crea un'azione nuova per caso, annullabile: è la più recente del caso, quindi va annullata prima dell'azione originale.

## Flusso

1. `flickr-sync status` (modalità, conteggi, permessi token), poi `flickr-sync pending` (casi `ask`); `plan` mostra anche pending, wait, nothing-yet.
2. Per ogni caso `flickr-sync show <caso>`: presentare titolo, statistiche (views, preferiti, commenti...), privacy, link Flickr e la riga di tabella decisionale applicata. Foto segnate `non letta`: trovate solo dalla ricerca (nessun originale su Flickr), statistiche non lette.
   - Se `show` ha una riga `aggiornato:` più vecchia di un giorno e il caso NON ha `dopo annullamento: sì` né un'azione `partial`/`running`/`undoing`/`undo_partial`, lanciare prima `flickr-sync retry <caso>` e presentare il caso rivalutato. Negli altri casi presentarlo com'è, segnalando che i dati possono essere vecchi, e proporre il `retry` chiedendo il permesso.
   - Controllare la riga `azione:`: se l'azione è `partial`/`running`/`undo_partial` ("interrotta a metà") va detto all'utente prima di tutto, col comando `flickr-sync undo <id>` indicato; di norma si annulla prima e poi si fa `retry <caso>`. `approve`/`decide` rifiutano un caso con un'azione rimasta `running`.
   - `dopo annullamento: sì`: il caso resta `ask` a ogni scan finché l'utente non fa `retry <caso>` o `decide`.
   - Due righe `orig` con lo stesso titolo (modifica "Salva" di Google Foto ricaricata come foto nuova): la riga `titolo doppio: md5: ...` dice l'esito del confronto col file locale. Con una sola foto uguale al file locale la tabella vale come per una copia `~N` (la foto uguale è la copia modificata); con nessuna o entrambe uguali, o 3+ foto, il caso resta `ask` e `decide keep-copy|replace-original` è rifiutato ("titolo ambiguo"): va risolto a mano su Flickr.
3. Chiedere all'utente cosa fare: `decide <caso> keep-copy|replace-original|skip`; i casi `pending` si eseguono con `approve <caso>...` o `approve --next N`.
4. Annullare con `undo <azione>` (id dal `log`, dal più recente); rivalutare con `retry <caso>`.

## Prima palestra

La prima volta, provare su una cartella journal di prova e su pochi casi, per non riempire il journal vero: `flickr-sync --journal-dir /tmp/flickr-sync-journal scan --backlog --limit 20`, poi `plan` / `show` con la stessa `--journal-dir`. `--limit N` tratta al massimo N foto per run (le altre al prossimo scan, da lanciare senza `--backlog`) e tiene basso il consumo di chiamate API (chiave condivisa con flickr-motion-scanner).

Stati dei casi: pending, wait, nothing-yet, ask, done, partial, undone, undo_partial, skipped.
