package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"flickrsync/internal/flickr"
	"flickrsync/internal/local"
	"flickrsync/internal/store"
)

const (
	owner = "lorello@N00"
	base  = "PXL_20260913_162329255.MP"
)

var (
	taken = time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC)
	t0    = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
)

// ---- Flickr finto via HTTP ----

type ftag struct{ ID, Raw, Author string }

type fphoto struct {
	ID, Title, Desc string
	Public          bool
	Views, Faves    int
	Tags            []ftag
	Posted          int64    // 0 = 1757780000
	Albums          []string // id album; titolo = albumTitles[id] (o l'id)
}

var albumTitles = map[string]string{"A": "the joy of dressing", "auto1": "Auto caricamento"}

type fakeFlickr struct {
	t        *testing.T
	mu       sync.Mutex
	srv      *httptest.Server
	photos   map[string]*fphoto
	files    map[string][]byte
	writes   []string
	perms    string
	authFail bool
	failInfo map[string]bool // getInfo fallisce (errore per foto, non di auth)
	failMeth map[string]bool // il metodo fallisce con un errore Flickr permanente
	nextTag  int
	calls    map[string]int
	sets     map[string]string // album creati/esistenti: id -> titolo
}

func newFakeFlickr(t *testing.T) *fakeFlickr {
	f := &fakeFlickr{t: t, photos: map[string]*fphoto{}, files: map[string][]byte{}, perms: "write"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFlickr) add(p fphoto) *fphoto {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range p.Tags {
		f.nextTag++
		p.Tags[i].ID = fmt.Sprintf("tag%d", f.nextTag)
		if p.Tags[i].Author == "" {
			p.Tags[i].Author = owner
		}
	}
	f.photos[p.ID] = &p
	return &p
}

func (f *fakeFlickr) photo(id string) fphoto {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *f.photos[id]
}

func (f *fakeFlickr) writeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

func (f *fakeFlickr) resetWrites() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = nil
}

func ok(m map[string]any) map[string]any { m["stat"] = "ok"; return m }

func (f *fakeFlickr) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/img/") {
		w.Write(f.files[strings.TrimPrefix(r.URL.Path, "/img/")])
		return
	}
	if r.URL.Path == "/services/replace/" {
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			f.t.Errorf("replace form: %v", err)
		}
		id := r.FormValue("photo_id")
		file, _, err := r.FormFile("photo")
		if err != nil {
			f.t.Errorf("replace file: %v", err)
			return
		}
		b, _ := io.ReadAll(file)
		f.files[id] = b
		f.writes = append(f.writes, "replace "+id)
		w.Write([]byte(`<rsp stat="ok"><photoid>` + id + `</photoid></rsp>`))
		return
	}
	r.ParseForm()
	q := r.Form
	m := q.Get("method")
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[m]++
	enc := json.NewEncoder(w)
	if f.authFail {
		enc.Encode(map[string]any{"stat": "fail", "code": 98, "message": "Invalid auth token"})
		return
	}
	if f.failMeth[m] {
		enc.Encode(map[string]any{"stat": "fail", "code": 2, "message": "fallimento simulato"})
		return
	}
	notFound := map[string]any{"stat": "fail", "code": 1, "message": "Photo not found"}
	p := f.photos[q.Get("photo_id")]
	switch m {
	case "flickr.photos.search":
		var ids []string
		for id := range f.photos {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		list := []any{}
		for _, id := range ids {
			list = append(list, map[string]any{"id": id, "title": f.photos[id].Title, "dateupload": "1757780000"})
		}
		enc.Encode(ok(map[string]any{"photos": map[string]any{"page": 1, "pages": 1, "photo": list}}))
	case "flickr.photos.getInfo":
		if p == nil || f.failInfo[p.ID] {
			enc.Encode(notFound)
			return
		}
		var tags []any
		for _, t := range p.Tags {
			tags = append(tags, map[string]any{"id": t.ID, "raw": t.Raw, "author": t.Author, "machine_tag": 0})
		}
		pub := 0
		if p.Public {
			pub = 1
		}
		posted := p.Posted
		if posted == 0 {
			posted = 1757780000
		}
		enc.Encode(ok(map[string]any{"photo": map[string]any{
			"id": p.ID, "owner": map[string]any{"nsid": owner}, "originalformat": "jpg", "views": fmt.Sprint(p.Views),
			"server": "65535", "secret": "s" + p.ID,
			"title": map[string]any{"_content": p.Title}, "description": map[string]any{"_content": p.Desc},
			"visibility": map[string]any{"ispublic": pub, "isfriend": 0, "isfamily": 0},
			"dates":      map[string]any{"taken": "2026-09-13 18:23:29", "takengranularity": "0", "posted": fmt.Sprint(posted), "lastupdate": "1757780000"},
			"comments":   map[string]any{"_content": "0"},
			"notes":      map[string]any{"note": []any{}},
			"people":     map[string]any{"haspeople": 0},
			"tags":       map[string]any{"tag": tags},
		}}))
	case "flickr.photos.getFavorites":
		enc.Encode(ok(map[string]any{"photo": map[string]any{"total": fmt.Sprint(p.Faves)}}))
	case "flickr.photos.getAllContexts":
		sets := []any{}
		for _, id := range p.Albums {
			title := albumTitles[id]
			if t, ok := f.sets[id]; ok {
				title = t
			}
			if title == "" {
				title = id
			}
			sets = append(sets, map[string]any{"id": id, "title": title})
		}
		if len(sets) == 0 {
			enc.Encode(ok(map[string]any{}))
			return
		}
		enc.Encode(ok(map[string]any{"set": sets}))
	case "flickr.photosets.getList":
		list := []any{}
		for id, t := range f.sets {
			list = append(list, map[string]any{"id": id, "title": map[string]any{"_content": t}})
		}
		enc.Encode(ok(map[string]any{"photosets": map[string]any{"page": 1, "pages": 1, "photoset": list}}))
	case "flickr.photosets.getPhotos":
		if _, found := f.sets[q.Get("photoset_id")]; !found {
			enc.Encode(map[string]any{"stat": "fail", "code": 1, "message": "Photoset not found"})
			return
		}
		var ids []string
		for id, ph := range f.photos {
			for _, a := range ph.Albums {
				if a == q.Get("photoset_id") {
					ids = append(ids, id)
				}
			}
		}
		sort.Strings(ids)
		list := []any{}
		for _, id := range ids {
			list = append(list, map[string]any{"id": id})
		}
		enc.Encode(ok(map[string]any{"photoset": map[string]any{"page": 1, "pages": 1, "photo": list}}))
	case "flickr.photosets.getInfo":
		if _, found := f.sets[q.Get("photoset_id")]; !found {
			enc.Encode(map[string]any{"stat": "fail", "code": 1, "message": "Photoset not found"})
			return
		}
		enc.Encode(ok(map[string]any{"photoset": map[string]any{"id": q.Get("photoset_id")}}))
	case "flickr.photosets.create":
		if f.sets == nil {
			f.sets = map[string]string{}
		}
		id := fmt.Sprintf("set%d", len(f.sets)+1)
		f.sets[id] = q.Get("title")
		pp := f.photos[q.Get("primary_photo_id")]
		pp.Albums = append(pp.Albums, id)
		f.writes = append(f.writes, m+" "+pp.ID+" "+q.Get("title"))
		enc.Encode(ok(map[string]any{"photoset": map[string]any{"id": id}}))
	case "flickr.photosets.addPhoto":
		f.writes = append(f.writes, m+" "+p.ID+" "+q.Get("photoset_id"))
		p.Albums = append(p.Albums, q.Get("photoset_id"))
		enc.Encode(ok(map[string]any{}))
	case "flickr.photosets.removePhoto":
		f.writes = append(f.writes, m+" "+p.ID+" "+q.Get("photoset_id"))
		for i, a := range p.Albums {
			if a == q.Get("photoset_id") {
				p.Albums = append(p.Albums[:i:i], p.Albums[i+1:]...)
				break
			}
		}
		enc.Encode(ok(map[string]any{}))
	case "flickr.photos.people.getList":
		enc.Encode(ok(map[string]any{"people": map[string]any{"total": 0}}))
	case "flickr.photos.geo.getLocation":
		enc.Encode(map[string]any{"stat": "fail", "code": 2, "message": "Photo has no location information"})
	case "flickr.photos.getSizes":
		enc.Encode(ok(map[string]any{"sizes": map[string]any{"size": []any{
			map[string]any{"label": "Original", "source": f.srv.URL + "/img/" + p.ID}}}}))
	case "flickr.auth.oauth.checkToken":
		enc.Encode(ok(map[string]any{"oauth": map[string]any{"perms": map[string]any{"_content": f.perms}}}))
	case "flickr.photos.setPerms":
		f.writes = append(f.writes, "setPerms "+p.ID+" public="+q.Get("is_public"))
		p.Public = q.Get("is_public") == "1"
		enc.Encode(ok(map[string]any{}))
	case "flickr.photos.addTags":
		f.writes = append(f.writes, "addTags "+p.ID+" "+q.Get("tags"))
		f.nextTag++
		p.Tags = append(p.Tags, ftag{ID: fmt.Sprintf("tag%d", f.nextTag), Raw: strings.Trim(q.Get("tags"), `"`), Author: owner})
		enc.Encode(ok(map[string]any{}))
	case "flickr.photos.removeTag":
		f.writes = append(f.writes, "removeTag "+q.Get("tag_id"))
		for _, ph := range f.photos {
			for i, t := range ph.Tags {
				if t.ID == q.Get("tag_id") {
					ph.Tags = append(ph.Tags[:i:i], ph.Tags[i+1:]...)
				}
			}
		}
		enc.Encode(ok(map[string]any{}))
	case "flickr.photos.setMeta", "flickr.photos.setDates", "flickr.photos.geo.setLocation",
		"flickr.photos.geo.removeLocation", "flickr.photos.people.add", "flickr.photos.people.delete", "flickr.photos.delete":
		f.writes = append(f.writes, m+" "+q.Get("photo_id"))
		enc.Encode(ok(map[string]any{}))
	default:
		f.t.Errorf("metodo inatteso %s", m)
		enc.Encode(map[string]any{"stat": "fail", "code": 112, "message": "unknown"})
	}
}

// ---- harness ----

type harness struct {
	t                     *testing.T
	f                     *fakeFlickr
	root, source, journal string
	now                   time.Time
	notes                 []string
}

func newHarness(t *testing.T) *harness {
	return &harness{t: t, f: newFakeFlickr(t), root: filepath.Join(t.TempDir(), "state"),
		source: t.TempDir(), journal: t.TempDir(), now: t0}
}

func (h *harness) run(args ...string) (int, string, string) {
	h.t.Helper()
	var out, errb bytes.Buffer
	a := &app{
		stdout: &out, stderr: &errb, home: h.t.TempDir(),
		now: func() time.Time { return h.now },
		newClient: func() (*flickr.Client, error) {
			return flickr.New(flickr.Config{BaseURL: h.f.srv.URL, UploadBaseURL: h.f.srv.URL,
				APIKey: "k", APISecret: "s", Token: "t", TokenSecret: "ts"}), nil
		},
		notify: func(title, body string) error { h.notes = append(h.notes, title+": "+body); return nil },
	}
	full := append([]string{"--root", h.root, "--source", h.source, "--journal-dir", h.journal}, args...)
	code := a.run(context.Background(), full)
	return code, out.String(), errb.String()
}

func (h *harness) mustRun(args ...string) string {
	h.t.Helper()
	code, out, errOut := h.run(args...)
	if code != 0 {
		h.t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, code, out, errOut)
	}
	return out
}

func (h *harness) file(name string, data []byte, mtime time.Time) string {
	h.t.Helper()
	p := filepath.Join(h.source, "Camera", name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *harness) store() *store.Store {
	s, err := store.Open(h.root)
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *harness) caseRec(id string) store.CaseRec {
	h.t.Helper()
	cs, err := h.store().Cases()
	if err != nil {
		h.t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == id {
			return c
		}
	}
	h.t.Fatalf("caso %s assente", id)
	return store.CaseRec{}
}

func (h *harness) journalToday() string {
	b, _ := os.ReadFile(filepath.Join(h.journal, h.now.Local().Format("2006_01_02")+".md"))
	return string(b)
}

// synthJPEG: immagine sintetica minuscola (mai foto vere).
func synthJPEG(t *testing.T, pattern int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			v := uint8(x * 4)
			if pattern == 1 {
				v = uint8(255 - y*5)
				if (x/8+y/8)%2 == 0 {
					v /= 3
				}
			}
			img.Set(x, y, color.RGBA{v, v / 2, 255 - v, 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// row1: originale e copia ~2 su Flickr senza statistiche -> tieni la copia.
func (h *harness) row1() {
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.file(base+".jpg", []byte("orig"), taken.Add(time.Hour))
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-48*time.Hour))
}

// ---- test ----

func TestApproveRefusedInDryRun(t *testing.T) {
	h := newHarness(t)
	h.row1()
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  pending  riga 1  tieni-copia") {
		t.Fatalf("scan: %q", out)
	}
	code, _, errOut := h.run("approve", base)
	if code == 0 || !strings.Contains(errOut, "dry-run") {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("scritture %v", w)
	}
	if h.caseRec(base).Status != "pending" {
		t.Fatal("caso cambiato")
	}
}

func TestApproveExecutesInManual(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("scan")
	h.mustRun("mode", "manual")
	out := h.mustRun("approve", "--next", "5")
	if !strings.Contains(out, base+"  done  a0001") {
		t.Fatalf("approve: %q", out)
	}
	o := h.f.photo("100")
	if o.Public || len(o.Tags) != 1 || o.Tags[0].Raw != "flickrsync:trash=2026-10-28" {
		t.Fatalf("originale %+v", o)
	}
	j := h.journalToday()
	if !strings.Contains(j, "- flickr-sync: tenuta la copia ["+base+"~2](https://www.flickr.com/photos/lorello/200), cestinato l'originale ["+base+"](https://www.flickr.com/photos/lorello/100) (azione #a0001, undo: `flickr-sync undo a0001`)") {
		t.Fatalf("journal %q", j)
	}
	if len(h.notes) != 1 || h.notes[0] != "flickr-sync: 1 foto aggiornate su Flickr" {
		t.Fatalf("notifiche %q", h.notes)
	}
	log := h.mustRun("log")
	if !strings.Contains(log, "a0001  "+base+"  done") {
		t.Fatalf("log %q", log)
	}
}

func TestScanSkipsUndoneCase(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "auto")
	out := h.mustRun("scan")
	if !strings.Contains(out, "a0001") || h.caseRec(base).Status != "done" {
		t.Fatalf("scan auto: %q %+v", out, h.caseRec(base))
	}
	out = h.mustRun("undo", "a0001")
	if !strings.Contains(out, "a0001  undone") {
		t.Fatalf("undo %q", out)
	}
	if o := h.f.photo("100"); !o.Public || len(o.Tags) != 0 {
		t.Fatalf("undo non applicato: %+v", o)
	}
	h.f.resetWrites()
	h.now = h.now.Add(2 * time.Hour)
	h.mustRun("scan", "--backlog") // il file ~2 c'e' ancora: evento di nuovo
	h.mustRun("scan")
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("scritture dopo undo %v", w)
	}
	if c := h.caseRec(base); c.Status != "undone" {
		t.Fatalf("caso %+v", c)
	}
	acts, _ := h.store().Actions()
	if len(acts) != 1 {
		t.Fatalf("azioni %d", len(acts))
	}
}

func TestScanWaitBecomesReplace(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 7})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  wait  riga -  attesa") {
		t.Fatalf("scan T: %q", out)
	}
	if j := h.journalToday(); !strings.Contains(j, "- DOING flickr-sync: ") || !strings.Contains(j, "\t- chiave `"+base+"` · comando: ") {
		t.Fatalf("journal %q", j)
	}
	h.now = t0.Add(25 * time.Hour)
	out = h.mustRun("scan")
	c := h.caseRec(base)
	if c.Status != "pending" || c.Decision.Row != 5 || c.Decision.ReplaceTarget != "100" {
		t.Fatalf("scan T+25h: %q %+v", out, c)
	}
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("dry-run ha scritto %v", w)
	}
	if !strings.Contains(h.mustRun("plan"), base+"  pending  riga 5  sostituisci-originale") {
		t.Fatal("plan")
	}
}

func TestScanRewrittenVisualSame(t *testing.T) {
	h := newHarness(t)
	img := synthJPEG(t, 0)
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.f.files["100"] = img
	h.file(base+".jpg", img, taken.Add(72*time.Hour)) // riscritto, pixel uguali
	h.mustRun("mode", "auto")
	out := h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" || !strings.Contains(c.Decision.Reason, "senza cambio visibile") {
		t.Fatalf("%q %+v", out, c)
	}
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("scritture %v", w)
	}
}

func TestScanRewrittenAutoReplaces(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Desc: "flickrmp:xyz"})
	h.f.files["100"] = synthJPEG(t, 0)
	newImg := synthJPEG(t, 1)
	h.file(base+".jpg", newImg, taken.Add(72*time.Hour))
	h.mustRun("mode", "auto")
	out := h.mustRun("scan")
	if !strings.Contains(out, "a0001") {
		t.Fatalf("scan %q", out)
	}
	if !bytes.Equal(h.f.files["100"], newImg) {
		t.Fatal("replace non eseguito")
	}
	j := h.journalToday()
	if !strings.Contains(j, "sostituito il file con la versione modificata di ["+base+"](https://www.flickr.com/photos/lorello/100) (azione #a0001") ||
		!strings.Contains(j, "Motion Photo") {
		t.Fatalf("journal %q", j)
	}
	backup := filepath.Join(h.root, "backup", "a0001", "original.jpg")
	if b, err := os.ReadFile(backup); err != nil || !bytes.Equal(b, synthJPEG(t, 0)) {
		t.Fatalf("backup %v", err)
	}
}

func TestScanAskTaskAndDecideKeepCopy(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 12, Faves: 1})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Views: 3})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-48*time.Hour))
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	want := base + "  ask  riga 4  chiedi  originale e copia hanno entrambi statistiche: serve una decisione  orig=100 (v12 f1 c0, pubblica)  copia~2=200 (v3 f0 c0, privata)"
	if out := h.mustRun("pending"); strings.TrimSpace(out) != want {
		t.Fatalf("pending\n%q\nwant\n%q", out, want)
	}
	j := h.journalToday()
	if !strings.Contains(j, "- TODO flickr-sync: decidere su ["+base+"](https://www.flickr.com/photos/lorello/100) — originale e copia hanno entrambi statistiche: serve una decisione (riga 4)\n\t\t\t- chiave `"+base+"` · comando: `flickr-sync show "+base+"` oppure /flickr-decisioni\n") {
		t.Fatalf("journal %q", j)
	}
	if len(h.notes) != 1 || !strings.Contains(h.notes[0], "1 decisioni in attesa") {
		t.Fatalf("notifiche %q", h.notes)
	}
	show := h.mustRun("show", base)
	if !strings.Contains(show, "https://www.flickr.com/photos/lorello/200") || !strings.Contains(show, "stato: ask") {
		t.Fatalf("show %q", show)
	}
	out := h.mustRun("decide", base, "keep-copy")
	if !strings.Contains(out, base+"  done  a0001") {
		t.Fatalf("decide %q", out)
	}
	if o := h.f.photo("100"); o.Public || len(o.Tags) != 1 {
		t.Fatalf("originale %+v", o)
	}
	if c := h.f.photo("200"); !c.Public {
		t.Fatalf("copia %+v", c)
	}
	j = h.journalToday()
	if !strings.Contains(j, "- DONE flickr-sync: decidere su") || strings.Contains(j, "- TODO flickr-sync") {
		t.Fatalf("journal %q", j)
	}
	if strings.TrimSpace(h.mustRun("pending")) != "nessun caso" {
		t.Fatal("pending non vuoto")
	}
}

func TestDecideSkip(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 12})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Views: 3})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-48*time.Hour))
	h.mustRun("scan")
	h.f.resetWrites()
	out := h.mustRun("decide", base, "skip")
	if !strings.Contains(out, base+"  skipped") || h.caseRec(base).Status != "skipped" {
		t.Fatalf("%q", out)
	}
	if len(h.f.writeCalls()) != 0 {
		t.Fatal("scritture")
	}
	if !strings.Contains(h.journalToday(), "- DONE flickr-sync: decidere") {
		t.Fatalf("journal %q", h.journalToday())
	}
	code, _, _ := h.run("decide", base, "keep-copy") // gia' risolto
	if code == 0 {
		t.Fatal("decide su caso skipped accettato")
	}
}

func TestDecideRefusedInDryRun(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 12})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Views: 3})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-48*time.Hour))
	h.mustRun("scan")
	code, _, errOut := h.run("decide", base, "keep-copy")
	if code == 0 || !strings.Contains(errOut, "dry-run") || len(h.f.writeCalls()) != 0 {
		t.Fatalf("exit %d %q %v", code, errOut, h.f.writeCalls())
	}
}

func TestScanAuthErrorExit2(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.f.authFail = true
	code, _, errOut := h.run("scan")
	if code != 2 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	if len(h.notes) != 1 || h.notes[0] != "flickr-sync: errore di autenticazione Flickr" {
		t.Fatalf("notifiche %q", h.notes)
	}
	// lo stato file non e' stato salvato: al prossimo scan l'evento si ripresenta
	h.f.authFail = false
	h.mustRun("scan")
	if h.caseRec(base).Status != "pending" {
		t.Fatal("evento perso dopo l'errore di autenticazione")
	}
}

func TestScanPerPhotoErrorRetriedNextRun(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.file(base+".jpg", []byte("orig"), taken.Add(time.Hour))
	h.mustRun("scan") // primo avvio: stato file, nessun evento
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.f.failInfo = map[string]bool{"200": true}
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-48*time.Hour))
	code, _, errOut := h.run("scan")
	if code != 0 || !strings.Contains(errOut, base) {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	if cs, _ := h.store().Cases(); len(cs) != 0 {
		t.Fatalf("caso creato nonostante l'errore: %+v", cs)
	}
	h.f.failInfo = nil
	h.mustRun("scan") // l'evento si ripresenta
	if c := h.caseRec(base); c.Status != "pending" || c.Decision.Row != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestLockedExit3(t *testing.T) {
	h := newHarness(t)
	unlock, err := h.store().Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	code, _, errOut := h.run("scan")
	if code != 3 || strings.TrimSpace(errOut) != "un'altra istanza di flickr-sync è in esecuzione" {
		t.Fatalf("exit %d %q", code, errOut)
	}
	if code, _, _ := h.run("status"); code != 0 {
		t.Fatal("status bloccato dal lock")
	}
}

func TestPurgeListsAndTracksTask(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	h.mustRun("approve", base)
	h.now = t0.Add(40 * 24 * time.Hour)
	out := h.mustRun("purge")
	if !strings.Contains(out, "da cancellare: 100 https://www.flickr.com/photos/lorello/100") {
		t.Fatalf("purge %q", out)
	}
	j := h.journalToday()
	if !strings.Contains(j, "- TODO flickr-sync: cancellare definitivamente 1 foto dal cestino\n\t\t\t- chiave `purge` · comando: ") {
		t.Fatalf("journal %q", j)
	}
	code, _, errOut := h.run("purge", "--yes")
	if code == 0 || !strings.Contains(errOut, "delete") {
		t.Fatalf("purge --yes con perms write: %d %q", code, errOut)
	}
	h.f.perms = "delete"
	out = h.mustRun("purge", "--older-than", "30d", "--yes")
	if !strings.Contains(out, "cancellata: 100") {
		t.Fatalf("purge --yes %q", out)
	}
	if !strings.Contains(h.journalToday(), "- DONE flickr-sync: cancellare definitivamente") {
		t.Fatalf("journal %q", h.journalToday())
	}
	if code, _, _ := h.run("purge", "--older-than", "trenta"); code == 0 {
		t.Fatal("durata non valida accettata")
	}
}

func TestStatusAndMode(t *testing.T) {
	h := newHarness(t)
	out := h.mustRun("status")
	if !strings.Contains(out, "modalità: dry-run\n") || !strings.Contains(out, "permessi token: write\n") {
		t.Fatalf("status %q", out)
	}
	if code, _, _ := h.run("mode", "turbo"); code == 0 {
		t.Fatal("modalità non valida accettata")
	}
	if out := h.mustRun("mode", "manual"); strings.TrimSpace(out) != "modalità: manual" {
		t.Fatalf("mode %q", out)
	}
	if code, _, _ := h.run("boh"); code == 0 {
		t.Fatal("comando sconosciuto accettato")
	}
}

func TestScanRewrittenErrorRetriedNextRun(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.f.files["100"] = synthJPEG(t, 0)
	h.file(base+".jpg", synthJPEG(t, 0), taken.Add(time.Hour))
	h.mustRun("scan")                                        // primo avvio, nessun evento
	h.file(base+".jpg", synthJPEG(t, 1), t0.Add(-time.Hour)) // riscritto
	h.f.failInfo = map[string]bool{"100": true}
	if code, _, _ := h.run("scan"); code != 0 {
		t.Fatal("scan fallito")
	}
	h.f.failInfo = nil
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "pending" || c.Decision.Row != 7 {
		t.Fatalf("%+v", c)
	}
}

// ---- fix round 1 ----

func (f *fakeFlickr) callCount(m string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[m]
}

// row5Done: originale con statistiche, copia ~2 mai caricata -> replace (riga 5) eseguito.
func (h *harness) row5Done() {
	h.t.Helper()
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 4})
	h.f.files["100"] = []byte("OLDPIXELS")
	h.file(base+"~2.jpg", []byte("copy2"), t0.Add(-48*time.Hour))
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	h.mustRun("approve", base)
	if c := h.caseRec(base); c.Status != "done" {
		h.t.Fatalf("fixture %+v", c)
	}
}

func TestScanReopensDoneCaseOnNewCopy(t *testing.T) {
	h := newHarness(t)
	h.row5Done()
	h.mustRun("scan", "--backlog") // stesso evento: resta done
	if c := h.caseRec(base); c.Status != "done" {
		t.Fatalf("evento vecchio rivalutato: %+v", c)
	}
	h.f.resetWrites()
	h.file(base+"~3.jpg", []byte("copy3"), t0.Add(-30*time.Hour))
	h.mustRun("scan")
	c := h.caseRec(base)
	if c.Status != "pending" || c.Decision.Row != 5 || c.Live.Event.File.Name.Copy != 3 || c.ActionID != "a0001" {
		t.Fatalf("caso non riaperto: %+v", c)
	}
	if len(h.f.writeCalls()) != 0 {
		t.Fatal("manual ha scritto")
	}
}

func TestScanUndoneNewEditBecomesAsk(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "auto")
	h.mustRun("scan")
	h.mustRun("undo", "a0001")
	h.f.resetWrites()
	h.notes = nil
	h.f.add(fphoto{ID: "300", Title: base + "~3", Public: true})
	h.file(base+"~3.jpg", []byte("copy3"), t0.Add(-30*time.Hour))
	out := h.mustRun("scan")
	c := h.caseRec(base)
	if c.Status != "ask" || c.Decision.Kind != 5 || c.Live.Event.File.Name.Copy != 3 {
		t.Fatalf("%q %+v", out, c)
	}
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("scritture in auto dopo undo: %v", w)
	}
	if !strings.Contains(h.journalToday(), "- TODO flickr-sync: decidere su") {
		t.Fatalf("journal %q", h.journalToday())
	}
	if len(h.notes) != 1 || !strings.Contains(h.notes[0], "1 decisioni in attesa") {
		t.Fatalf("notifiche %q", h.notes)
	}
}

func TestRetryPicksNewestLocalFile(t *testing.T) {
	h := newHarness(t)
	h.row5Done()
	h.file(base+"~3.jpg", []byte("copy3"), t0.Add(-30*time.Hour))
	out := h.mustRun("retry", base)
	c := h.caseRec(base)
	if c.Live.Event.File.Name.Copy != 3 || c.Status != "pending" {
		t.Fatalf("%q %+v", out, c)
	}
}

func TestNothingYetReevaluatedThenExpires(t *testing.T) {
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	out := h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "nothing-yet" {
		t.Fatalf("%q %+v", out, c)
	}
	// arrivano originale e copia: il caso si rivaluta da solo
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.now = t0.Add(3 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "pending" || c.Decision.Row != 1 {
		t.Fatalf("%+v", c)
	}

	// altro file, mai su Flickr: l'app Flickr puo' caricare con mesi di
	// ritardo, si aspetta 120 giorni dalla mtime prima di skipped
	other := "PXL_20260914_101010100"
	h.file(other+"~2.jpg", []byte("c"), t0.Add(-time.Hour))
	h.mustRun("scan")
	if c := h.caseRec(other); c.Status != "nothing-yet" {
		t.Fatalf("%+v", c)
	}
	h.now = t0.Add(8 * 24 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(other); c.Status != "nothing-yet" {
		t.Fatalf("dopo 8 giorni: %+v", c)
	}
	h.now = t0.Add(121 * 24 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(other); c.Status != "skipped" || !strings.Contains(c.Decision.Reason, "entro 120 giorni") {
		t.Fatalf("dopo 121 giorni: %+v", c)
	}
}

func TestNothingYetWindowFromEnv(t *testing.T) {
	t.Setenv("FLICKRSYNC_NOTHING_YET_DAYS", "10")
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("c"), t0.Add(-time.Hour))
	h.mustRun("scan")
	h.now = t0.Add(11 * 24 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" || !strings.Contains(c.Decision.Reason, "entro 10 giorni") {
		t.Fatalf("%+v", c)
	}
}

func TestNothingYetWindowEnvInvalid(t *testing.T) {
	t.Setenv("FLICKRSYNC_NOTHING_YET_DAYS", "zero")
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("c"), t0.Add(-time.Hour))
	if code, _, errOut := h.run("scan"); code != exitErr || !strings.Contains(errOut, "FLICKRSYNC_NOTHING_YET_DAYS") {
		t.Fatalf("code %d %q", code, errOut)
	}
}

// dopo la prima settimana un nothing-yet si ricontrolla una volta al giorno,
// non a ogni scan: ogni controllo e' una ricerca su Flickr.
func TestNothingYetDailyAfterFirstWeek(t *testing.T) {
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("c"), t0.Add(-time.Hour))
	h.mustRun("scan")
	const search = "flickr.photos.search"
	n := h.f.callCount(search)
	h.now = t0.Add(2 * time.Hour) // prima settimana: a ogni scan
	h.mustRun("scan")
	if got := h.f.callCount(search); got <= n {
		t.Fatalf("prima settimana: nessuna ricerca (%d)", got)
	}
	h.now = t0.Add(8 * 24 * time.Hour)
	h.mustRun("scan")
	n = h.f.callCount(search)
	if c := h.caseRec(base); !c.Updated.Equal(h.now) {
		t.Fatalf("non rivalutato a 8 giorni: %+v", c)
	}
	h.now = t0.Add(8*24*time.Hour + 5*time.Hour)
	h.mustRun("scan")
	if got := h.f.callCount(search); got != n {
		t.Fatalf("ricontrollato prima di 24 ore: %d ricerche, attese %d", got, n)
	}
	h.now = t0.Add(9*24*time.Hour + time.Minute)
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "pending" || c.Decision.Row != 1 {
		t.Fatalf("dopo 24 ore: %+v", c)
	}
}

// i casi chiusi per scadenza con una finestra piu' corta (prima 7 giorni)
// tornano nothing-yet se il file e' ancora dentro la finestra attuale.
func TestExpiredNothingReopened(t *testing.T) {
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("c"), t0.Add(-time.Hour))
	other := "PXL_20260914_101010100"
	h.file(other+"~2.jpg", []byte("c"), t0.Add(-200*24*time.Hour))
	t.Setenv("FLICKRSYNC_NOTHING_YET_DAYS", "7")
	h.mustRun("scan")
	h.now = t0.Add(10 * 24 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" {
		t.Fatalf("finestra 7 giorni: %+v", c)
	}
	os.Unsetenv("FLICKRSYNC_NOTHING_YET_DAYS")
	h.now = h.now.Add(time.Hour) // chiuso da un'ora: cadenza giornaliera, non ancora
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" {
		t.Fatalf("riaperto prima di 24 ore: %+v", c)
	}
	h.now = h.now.Add(24 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "nothing-yet" {
		t.Fatalf("non riaperto: %+v", c)
	}
	if c := h.caseRec(other); c.Status != "skipped" {
		t.Fatalf("fuori finestra riaperto: %+v", c)
	}
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.now = h.now.Add(25 * time.Hour)
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "pending" || c.Decision.Row != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestRow6StaysFinalSkipped(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" || c.Decision.Row != 6 {
		t.Fatalf("%+v", c)
	}
}

func TestRewrittenCopyEvaluatedAsCopy(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.f.files["100"] = synthJPEG(t, 0)
	h.file(base+"~2.jpg", synthJPEG(t, 1), t0.Add(-48*time.Hour))
	h.mustRun("scan")
	h.mustRun("decide", base, "skip") // fuori dai piedi il primo evento
	h.mustRun("mode", "auto")
	h.f.resetWrites()
	h.file(base+"~2.jpg", synthJPEG(t, 1), t0.Add(-30*time.Hour)) // ~2 riscritta
	h.mustRun("scan")
	for _, w := range h.f.writeCalls() {
		if w == "replace 100" {
			t.Fatalf("X sostituita coi pixel di ~2: %v", h.f.writeCalls())
		}
	}
	// caso skipped dall'utente: resta tale
	if c := h.caseRec(base); c.Status != "skipped" {
		t.Fatalf("%+v", c)
	}
}

func TestRewrittenCopyNewCaseUsesCopyRow(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Public: true})
	h.f.files["100"] = synthJPEG(t, 0)
	other := "PXL_20260914_101010100"
	h.file(other+".jpg", []byte("x"), t0.Add(-48*time.Hour))
	h.mustRun("scan", "--backlog")                                // stato iniziale senza la ~2
	h.file(base+"~2.jpg", synthJPEG(t, 1), t0.Add(-48*time.Hour)) // compare
	p := filepath.Join(h.source, "Camera", base+"~2.jpg")
	s := h.store()
	files, _ := s.Files()
	files[p] = local.FileState{Size: 1, ModTime: t0.Add(-72 * time.Hour)} // nota ma diversa -> Diff: Rewritten
	s.SaveFiles(files)
	h.mustRun("scan")
	c := h.caseRec(base)
	if c.Decision.Row == 7 || c.Decision.Kind != 3 || c.Live.Event.Kind != local.CopyAppeared {
		t.Fatalf("%+v %+v", c.Decision, c.Live.Event)
	}
}

func TestWaitFileVanishedSkipped(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 7})
	p := h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	h.mustRun("scan")
	os.Remove(p)
	out := h.mustRun("scan")
	c := h.caseRec(base)
	if c.Status != "skipped" || c.Decision.Reason != "file locale sparito" || strings.Count(out, base) != 1 {
		t.Fatalf("%q %+v", out, c)
	}
}

func TestStateChangeClosesOldBlock(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 7})
	h.f.files["100"] = []byte("OLD")
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	h.now = t0.Add(25 * time.Hour)
	h.mustRun("scan") // wait -> pending
	all := ""
	for _, d := range []time.Time{t0, h.now} {
		b, _ := os.ReadFile(filepath.Join(h.journal, d.Local().Format("2006_01_02")+".md"))
		all += string(b)
	}
	if !strings.Contains(all, "- DONE flickr-sync: in attesa della copia") || strings.Contains(all, "- DOING") {
		t.Fatalf("journal %q", all)
	}
	if !strings.Contains(all, "- TODO flickr-sync: 1 foto modificate in Google Foto da allineare su Flickr (da approvare)\n\t\t\t- chiave `approve` · comando: `flickr-sync approve <case>…` oppure /flickr-decisioni\n\t\t\t- "+base+" — sostituisco il file con la versione ritoccata [") {
		t.Fatalf("approve task %q", all)
	}
	h.mustRun("approve", "--next", "3")
	if !strings.Contains(h.journalToday(), "- DONE flickr-sync: 1 foto modificate in Google Foto da allineare su Flickr (da approvare)") {
		t.Fatalf("approve non chiuso %q", h.journalToday())
	}
}

func TestAskToPendingReplacesBlock(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: 12})
	h.f.add(fphoto{ID: "200", Title: base + "~2", Views: 3})
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-48*time.Hour))
	h.mustRun("scan")
	h.f.mu.Lock()
	h.f.photos["100"].Views = 0
	h.f.mu.Unlock()
	h.mustRun("retry", base)
	if c := h.caseRec(base); c.Status != "pending" {
		t.Fatalf("%+v", c)
	}
	if j := h.journalToday(); !strings.Contains(j, "- DONE flickr-sync: decidere su") || strings.Contains(j, "- TODO flickr-sync: decidere") {
		t.Fatalf("%q", j)
	}
}

func TestAutoScanExecutesOnlyThisRun(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("scan") // dry-run: pending da prima
	out := h.mustRun("mode", "auto")
	if !strings.Contains(out, "1 casi pending") {
		t.Fatalf("mode auto %q", out)
	}
	h.mustRun("scan")
	if w := h.f.writeCalls(); len(w) != 0 {
		t.Fatalf("eseguito un caso pending vecchio: %v", w)
	}
}

func TestPurgeReminderSkipsRestoredAndClosesTask(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "manual")
	h.mustRun("scan")
	h.mustRun("approve", base)
	h.now = t0.Add(40 * 24 * time.Hour)
	h.mustRun("scan")
	if !strings.Contains(h.journalToday(), "- TODO flickr-sync: cancellare definitivamente 1 foto dal cestino") {
		t.Fatalf("%q", h.journalToday())
	}
	// ripristinata a mano: niente piu' tag cestino
	h.f.mu.Lock()
	h.f.photos["100"].Tags = nil
	h.f.photos["100"].Public = true
	h.f.mu.Unlock()
	out := h.mustRun("purge")
	if !strings.Contains(out, "nessuna foto da cancellare") || !strings.Contains(h.journalToday(), "- DONE flickr-sync: cancellare definitivamente") {
		t.Fatalf("%q %q", out, h.journalToday())
	}
	h.now = h.now.Add(24 * time.Hour)
	h.mustRun("scan")
	if strings.Contains(h.journalToday(), "chiave `purge`") {
		t.Fatalf("promemoria per foto ripristinata: %q", h.journalToday())
	}
}

func TestBacklogRewrittenNotModifiedAfterUpload(t *testing.T) {
	h := newHarness(t)
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Posted: taken.Add(96 * time.Hour).Unix()})
	h.f.files["100"] = synthJPEG(t, 0)
	h.file(base+".jpg", synthJPEG(t, 1), taken.Add(72*time.Hour)) // dopo lo scatto, prima dell'upload
	h.mustRun("scan")
	if c := h.caseRec(base); c.Status != "skipped" {
		t.Fatalf("%+v", c)
	}
	if n := h.f.callCount("flickr.photos.getSizes"); n != 0 {
		t.Fatalf("download dell'originale inutile: %d", n)
	}
}

func TestStatusAndPlanShowNothingYet(t *testing.T) {
	h := newHarness(t)
	h.file(base+"~2.jpg", []byte("copy"), t0.Add(-time.Hour))
	h.mustRun("scan")
	if out := h.mustRun("status"); !strings.Contains(out, "nothing-yet=1") {
		t.Fatalf("%q", out)
	}
	if out := h.mustRun("plan"); !strings.Contains(out, base+"  nothing-yet  riga -  nulla") {
		t.Fatalf("%q", out)
	}
}

// ---- swarm: file segreti e avvisi ----

func TestEnvFileLoaded(t *testing.T) {
	t.Setenv("FS_TEST_KEEP", "dall'ambiente")
	os.Unsetenv("FS_TEST_NEW")
	t.Cleanup(func() { os.Unsetenv("FS_TEST_NEW") })
	p := filepath.Join(t.TempDir(), "env")
	os.WriteFile(p, []byte("# commento\n\nFS_TEST_NEW=a=b c\nexport FS_TEST_KEEP=dal file\nriga senza uguale\n"), 0o600)
	h := newHarness(t)
	h.mustRun("--env-file", p, "status")
	if os.Getenv("FS_TEST_NEW") != "a=b c" || os.Getenv("FS_TEST_KEEP") != "dall'ambiente" {
		t.Fatalf("%q %q", os.Getenv("FS_TEST_NEW"), os.Getenv("FS_TEST_KEEP"))
	}
}

func TestEnvFileMissingFails(t *testing.T) {
	h := newHarness(t)
	code, _, errOut := h.run("--env-file", filepath.Join(t.TempDir(), "manca"), "status")
	if code != exitErr || !strings.Contains(errOut, "manca") {
		t.Fatalf("%d %q", code, errOut)
	}
}

func TestScanErrorNotified(t *testing.T) {
	h := newHarness(t)
	h.source = filepath.Join(t.TempDir(), "non-esiste")
	code, _, _ := h.run("scan")
	if code != exitErr || len(h.notes) != 1 || !strings.Contains(h.notes[0], "scan fallito") {
		t.Fatalf("%d %q", code, h.notes)
	}
	// i comandi interattivi non mandano avvisi: l'errore lo vede chi li lancia
	h.notes = nil
	h.run("show", "nessuno")
	if len(h.notes) != 0 {
		t.Fatalf("%q", h.notes)
	}
}

// ---- pagina del cestino ----

func TestTrashPageWrittenAfterScan(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("mode", "auto")
	h.mustRun("scan")
	b, err := os.ReadFile(filepath.Join(h.root, "cestino.html"))
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	for _, want := range []string{
		"https://live.staticflickr.com/65535/100_s100_q.jpg", // cestinata
		"https://live.staticflickr.com/65535/200_s200_q.jpg", // tenuta
		"https://www.flickr.com/photos/lorello/100",
		"https://www.flickr.com/photos/lorello/200",
		"flickr-sync undo a0001",
		base,
		"si tiene la copia",
		"1 foto nel cestino",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("manca %q", want)
		}
	}
	// una sola chiamata (getInfo) per miniatura, niente Snapshot completo
	os.Remove(filepath.Join(h.root, "thumbs.json"))
	ctxs, infos := h.f.callCount("flickr.photos.getAllContexts"), h.f.callCount("flickr.photos.getInfo")
	h.mustRun("trash-page")
	if h.f.callCount("flickr.photos.getAllContexts") != ctxs || h.f.callCount("flickr.photos.getInfo") != infos+2 {
		t.Fatalf("chiamate per la pagina: contexts %d->%d, getInfo %d->%d", ctxs,
			h.f.callCount("flickr.photos.getAllContexts"), infos, h.f.callCount("flickr.photos.getInfo"))
	}
	// annullata: sparisce dalla pagina; miniature dalla cache, nessun getInfo per la pagina
	h.mustRun("undo", "a0001")
	n := h.f.callCount("flickr.photos.getInfo")
	h.mustRun("trash-page")
	b, _ = os.ReadFile(filepath.Join(h.root, "cestino.html"))
	if strings.Contains(string(b), "undo a0001") || !strings.Contains(string(b), "0 foto nel cestino") {
		t.Fatalf("pagina dopo undo:\n%s", b)
	}
	if got := h.f.callCount("flickr.photos.getInfo"); got != n {
		t.Fatalf("getInfo per la pagina con cestino vuoto: %d -> %d", n, got)
	}
}

func TestTrashPageEscapesText(t *testing.T) {
	page := renderTrashPage(t0, []trashEntry{{
		ActionID: "a0009", CaseID: "<script>x</script>", Reason: "a & b",
		At: t0, Trashed: []trashPhoto{{ID: "1"}}, Kept: []trashPhoto{{ID: "2", Thumb: "https://live.staticflickr.com/1/2_s_q.jpg"}},
	}})
	if strings.Contains(page, "<script>x") || !strings.Contains(page, "a &amp; b") {
		t.Fatalf("%s", page)
	}
	if !strings.Contains(page, "anteprima non disponibile") {
		t.Fatalf("foto senza miniatura: %s", page)
	}
}
