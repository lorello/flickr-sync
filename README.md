# flickr-sync

CLI Go (nessuna dipendenza esterna) che porta su Flickr le modifiche fatte in Google Foto alle foto Pixel (`PXL_*.jpg` in `~/Inbox/Pixello DCIM`, via Syncthing), in modo reversibile. Le decisioni dubbie finiscono in una coda risolta dall'utente (anche con la skill `/flickr-decisioni`).

## Come funziona

`scan` rileva i file locali modificati, cerca su Flickr la foto con lo stesso titolo (nome file senza `.jpg`) e applica una tabella decisionale:

| Situazione | Azione |
|---|---|
| Originale su Flickr senza statistiche | sostituzione del file (backup prima) |
| Originale con statistiche (views, preferiti, commenti, note, persone, album, gruppi) | si carica la copia e l'originale va nel cestino reversibile, oppure caso `ask` |
| Titolo ambiguo (2+ foto) o tag `guard:hidden`/`guard:review` | `ask`, mai scelta automatica |
| Copia locale appena creata | `wait` (grazia 24h dalla mtime), `nothing-yet` se non c'e ancora nulla su Flickr |

Le statistiche sono rilette dal vivo prima di ogni passo distruttivo. Il cestino e una foto privata con tag `flickrsync:trash=YYYY-MM-DD`; non si cancella mai se non con `purge`.

## Comandi

```
flickr-sync [--root DIR] [--source DIR] [--journal-dir DIR] <comando>
  scan [--backlog]       rileva e valuta
  plan | pending         casi in coda (pending, wait, nothing-yet, ask) | solo ask
  show <caso>            dettaglio
  approve <caso>... | approve --next N
  decide <caso> keep-copy|replace-original|skip
  undo <azione>          retry <caso>          log [N]
  mode [dry-run|manual|auto]
  purge [--older-than 30d] [--yes]
  status
```

Stati: pending, wait, nothing-yet, ask, done, partial, undone, undo_partial, skipped. Uscite: 0 ok, 1 errore, 2 autenticazione, 3 altra istanza.

Credenziali da env: `FLICKRGO_API_KEY`, `FLICKRGO_API_SECRET`, `FLICKR_OAUTH_TOKEN`, `FLICKR_OAUTH_TOKEN_SECRET` (`personal-secrets-load`). Stato e backup in `~/.local/share/flickr-sync/`; journal Logseq in `~/Documenti/Logseq/journals/` (solo append, blocchi `TODO`/`DOING`/`DONE`).

## Palestra (dry-run)

1. `flickr-sync status`: modalita `dry-run`, token con permessi `write`.
2. `flickr-sync scan --backlog`, poi `plan` e `show <caso>` per controllare cosa farebbe.
3. In `dry-run` non si scrive su Flickr. Passare a `mode manual` e usare `approve` su pochi casi (`approve --next 3`), verificando con `log`.
4. Solo dopo, valutare `mode auto`: il timer esegue le sole azioni non-`ask`.

## Undo

`flickr-sync log` mostra le azioni; `flickr-sync undo <azione>` inverte i passi completati (anche per azioni `partial`). Un caso annullato non viene riproposto finche non si fa `retry <caso>`.

## Purge

`purge` elenca le foto nel cestino piu vecchie di 30 giorni; con `--yes` le cancella. Serve un token con permessi `delete` (quello attuale e solo `write`).

## Installazione

```
make test
make build            # ~/bin/flickr-sync
make install-units    # copia le unit in ~/.config/systemd/user e daemon-reload
```

Il timer NON viene abilitato dall'installazione. Dopo la palestra: `systemctl --user enable --now flickr-sync.timer`. Il servizio carica i secret da `/run/user/<uid>/env_secrets` (scritto da `personal-secrets-load`); se manca, fallisce e arriva la notifica.

## Sicurezza

- Mai cancellare dati con statistiche: cestino reversibile, cancellazione solo con `purge` manuale.
- Backup dell'originale prima di ogni sostituzione; ogni passo e nel log ed e annullabile.
- Mai rendere pubblica una foto con tag `guard:hidden` o `guard:review`.
- Nessun pixel a LLM: la skill legge solo l'output testuale della CLI.
- Un solo processo alla volta (lock).
