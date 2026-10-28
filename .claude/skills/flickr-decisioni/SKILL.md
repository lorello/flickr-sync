---
name: flickr-decisioni
description: Guida le decisioni di flickr-sync (foto modificate in Google Foto da allineare su Flickr). Usare per "decisioni flickr", "flickr-sync", "/flickr-decisioni", quando l'utente vuole vedere i casi in attesa, approvarli o annullarli.
---

# Decisioni flickr-sync

Binario: `~/bin/flickr-sync`. Serve che i secret siano caricati (`personal-secrets-load` in una shell dell'utente). Nel Bash tool: `set -a; . /run/user/$(id -u)/env_secrets; ~/bin/flickr-sync <comando>`. Uscita 2 = autenticazione Flickr, 3 = altra istanza in esecuzione.

## Regole dure

- **Mai** scaricare o aprire immagini (né URL né file locali): l'utente guarda dai link. Si legge solo l'output testuale della CLI.
- Proattivamente solo comandi di lettura: `status`, `pending`, `plan`, `show <caso>`, `log`.
- `decide`, `approve`, `undo`, `retry`, `mode`, `purge` solo su richiesta esplicita dell'utente, mai di iniziativa.
- Dopo ogni comando di scrittura mostrare `flickr-sync log 5`.

## Flusso

1. `flickr-sync status` (modalità, conteggi, permessi token), poi `flickr-sync pending` (casi `ask`); `plan` mostra anche pending, wait, nothing-yet.
2. Per ogni caso `flickr-sync show <caso>`: presentare titolo, statistiche (views, preferiti, commenti...), privacy, link Flickr e la riga di tabella decisionale applicata.
3. Chiedere all'utente cosa fare: `decide <caso> keep-copy|replace-original|skip`; i casi `pending` si eseguono con `approve <caso>...` o `approve --next N`.
4. Annullare con `undo <azione>` (id dal `log`); rivalutare con `retry <caso>`.

Stati dei casi: pending, wait, nothing-yet, ask, done, partial, undone, undo_partial, skipped.
