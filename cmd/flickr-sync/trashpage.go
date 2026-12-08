package main

import (
	"bytes"
	"context"
	"html/template"
	"sort"
	"time"

	"flickrsync/internal/report"
)

// La pagina del cestino (cestino.html nella cartella di stato) mostra ogni
// foto cestinata da flickr-sync e non ancora cancellata: perche', cosa si e'
// tenuto al suo posto, come annullare. Si rigenera a fine scan e con
// `trash-page`. Le miniature (URL con il secret, anche per le foto private)
// vengono da getInfo e restano in cache in thumbs.json: la pagina e' un file
// locale, da non pubblicare.

const (
	trashPageFile = "cestino.html"
	thumbsPerRun  = 300 // getInfo nuovi al massimo per giro
)

type trashPhoto struct{ ID, Thumb string }

type trashEntry struct {
	ActionID, CaseID, Reason string
	At                       time.Time
	Trashed, Kept            []trashPhoto
	PurgeSkip                string
}

// trashEntries: azioni done/partial con passi "trash" riusciti, escluse le
// foto gia' cancellate da purge. Tenute = le altre foto toccate dall'azione.
func (a *app) trashEntries() ([]trashEntry, error) {
	acts, err := a.st.Actions()
	if err != nil {
		return nil, err
	}
	cases, err := a.st.Cases()
	if err != nil {
		return nil, err
	}
	byID := map[string]int{}
	for i, c := range cases {
		byID[c.ID] = i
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
	skips := a.st.PurgeSkips()
	var out []trashEntry
	for _, x := range acts {
		if x.CaseID == purgeKey || (x.Status != "done" && x.Status != "partial") {
			continue
		}
		trashed := map[string]bool{}
		var e trashEntry
		for _, s := range x.Steps {
			if s.Op == "trash" && s.Done && !deleted[s.PhotoID] && !trashed[s.PhotoID] {
				trashed[s.PhotoID] = true
				e.Trashed = append(e.Trashed, trashPhoto{ID: s.PhotoID})
				if why, ok := skips[s.PhotoID]; ok {
					e.PurgeSkip = why
				}
			}
		}
		if len(e.Trashed) == 0 {
			continue
		}
		// tenute: quelle della decisione del caso (se il caso e' ancora di
		// questa azione) piu' ogni altra foto toccata dai passi
		kept := map[string]bool{}
		addKept := func(id string) {
			if id != "" && !trashed[id] && !kept[id] {
				kept[id] = true
				e.Kept = append(e.Kept, trashPhoto{ID: id})
			}
		}
		e.ActionID, e.CaseID, e.At = x.ID, x.CaseID, x.At
		if i, ok := byID[x.CaseID]; ok && cases[i].ActionID == x.ID {
			e.Reason = cases[i].Decision.Reason
			for _, id := range cases[i].Decision.Keep {
				addKept(id)
			}
			addKept(cases[i].Decision.ReplaceTarget)
		}
		for _, s := range x.Steps {
			addKept(s.PhotoID)
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out, nil
}

// fillThumbs: miniature dalla cache, le mancanti con getInfo (al massimo
// thumbsPerRun per giro; una foto non leggibile resta senza anteprima).
func (a *app) fillThumbs(ctx context.Context, entries []trashEntry) {
	cache := a.st.Thumbs()
	fetched := 0
	fill := func(p *trashPhoto) {
		if u, ok := cache[p.ID]; ok {
			p.Thumb = u
			return
		}
		if fetched >= thumbsPerRun {
			return
		}
		fc, err := a.client()
		if err != nil {
			return
		}
		fetched++
		u, err := fc.ThumbURL(ctx, p.ID)
		if err != nil {
			return
		}
		if u != "" {
			cache[p.ID], p.Thumb = u, u
		}
	}
	for i := range entries {
		for j := range entries[i].Trashed {
			fill(&entries[i].Trashed[j])
		}
		for j := range entries[i].Kept {
			fill(&entries[i].Kept[j])
		}
	}
	if fetched > 0 {
		if err := a.st.SetThumbs(cache); err != nil {
			a.warn("cache miniature: %v", err)
		}
	}
}

// writeTrashPage rigenera cestino.html.
func (a *app) writeTrashPage(ctx context.Context) error {
	entries, err := a.trashEntries()
	if err != nil {
		return err
	}
	a.fillThumbs(ctx, entries)
	return a.st.WriteFile(trashPageFile, []byte(renderTrashPage(a.now(), entries)))
}

func (a *app) cmdTrashPage(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return fail("uso: trash-page")
	}
	if err := a.writeTrashPage(ctx); err != nil {
		return err
	}
	a.out("pagina del cestino: %s/%s", a.root, trashPageFile)
	return nil
}

var trashTmpl = template.Must(template.New("cestino").Funcs(template.FuncMap{
	"url":   report.PhotoURL,
	"day":   func(t time.Time) string { return t.Local().Format("02/01/2006 15:04") },
	"purge": func(t time.Time) string { return t.Add(purgeAge).Local().Format("02/01/2006") },
}).Parse(`<!DOCTYPE html>
<html lang="it"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Cestino flickr-sync</title>
<style>
body{font-family:system-ui,sans-serif;margin:1.5rem auto;max-width:60rem;padding:0 1rem;color:#222;background:#fafafa}
h1{margin-bottom:.2rem} .sub{color:#666;margin-top:0}
.card{background:#fff;border:1px solid #ddd;border-radius:8px;padding:1rem;margin:1rem 0}
.head{display:flex;justify-content:space-between;flex-wrap:wrap;gap:.5rem;color:#555;font-size:.9rem}
.reason{margin:.6rem 0;font-size:1rem}
.photos{display:flex;gap:2rem;flex-wrap:wrap}
.col h3{font-size:.85rem;text-transform:uppercase;letter-spacing:.04em;margin:.2rem 0}
.col.trash h3{color:#b3261e} .col.keep h3{color:#1e7b34}
.ph{display:inline-block;margin:.25rem;text-align:center;font-size:.75rem}
.ph img{width:150px;height:150px;object-fit:cover;border-radius:4px;display:block}
.ph .none{width:150px;height:150px;display:flex;align-items:center;justify-content:center;background:#eee;color:#888;border-radius:4px}
code{background:#f0f0f0;padding:.1rem .3rem;border-radius:3px}
.skip{color:#8a5a00}
</style></head><body>
<h1>Cestino flickr-sync</h1>
<p class="sub">{{len .Entries}} {{if eq (len .Entries) 1}}azione{{else}}azioni{{end}} · {{.Count}} foto nel cestino · aggiornata il {{day .Now}}</p>
<p class="sub">Le foto nel cestino sono private su Flickr e non vengono mai cancellate da sole: <code>flickr-sync purge</code> si lancia a mano, dopo 30 giorni.</p>
{{range .Entries}}<div class="card">
<div class="head"><span><b>{{.CaseID}}</b> · azione {{.ActionID}} · {{day .At}}</span><span>annulla: <code>flickr-sync undo {{.ActionID}}</code> · cancellabile dal {{purge .At}}</span></div>
<p class="reason">{{if .Reason}}{{.Reason}}{{else}}motivo non registrato (caso rivalutato dopo l'azione){{end}}</p>
{{if .PurgeSkip}}<p class="skip">escluso dal purge: {{.PurgeSkip}}</p>{{end}}
<div class="photos">
<div class="col trash"><h3>Nel cestino</h3>{{range .Trashed}}{{template "ph" .}}{{end}}</div>
<div class="col keep"><h3>Tenuta al suo posto</h3>{{range .Kept}}{{template "ph" .}}{{else}}<span>nessuna</span>{{end}}</div>
</div></div>
{{end}}</body></html>
{{define "ph"}}<a class="ph" href="{{url .ID}}">{{if .Thumb}}<img src="{{.Thumb}}" alt="foto {{.ID}}" loading="lazy">{{else}}<span class="none">anteprima non disponibile</span>{{end}}{{.ID}}</a>{{end}}`))

func renderTrashPage(now time.Time, entries []trashEntry) string {
	n := 0
	for _, e := range entries {
		n += len(e.Trashed)
	}
	var b bytes.Buffer
	if err := trashTmpl.Execute(&b, struct {
		Now     time.Time
		Count   int
		Entries []trashEntry
	}{now, n, entries}); err != nil {
		return "errore nella pagina del cestino: " + template.HTMLEscapeString(err.Error())
	}
	return b.String()
}
