package flickr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

type fake struct {
	t        *testing.T
	handlers map[string]func(q url.Values) any
	calls    map[string][]url.Values
}

func newFake(t *testing.T, h map[string]func(q url.Values) any) (*Client, *fake) {
	f := &fake{t: t, handlers: h, calls: map[string][]url.Values{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		m := q.Get("method")
		f.calls[m] = append(f.calls[m], q)
		fn, ok := f.handlers[m]
		if !ok {
			t.Errorf("unexpected method %s", m)
			http.Error(w, "x", 500)
			return
		}
		json.NewEncoder(w).Encode(fn(q))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{BaseURL: srv.URL, APIKey: "k", APISecret: "s", Token: "t", TokenSecret: "ts"})
	c.sleep = func(time.Duration) {}
	return c, f
}

func ok(m map[string]any) map[string]any { m["stat"] = "ok"; return m }

func TestFindByTitleReturnsAll(t *testing.T) {
	c, _ := newFake(t, map[string]func(url.Values) any{
		"flickr.photos.search": func(q url.Values) any {
			return ok(map[string]any{"photos": map[string]any{"page": 1, "pages": 1, "photo": []any{
				map[string]any{"id": "1", "title": "X", "dateupload": "1700000000"},
				map[string]any{"id": "2", "title": "X", "dateupload": 1700000100},
				map[string]any{"id": "3", "title": "X~2", "dateupload": "1700000200"},
			}}})
		},
	})
	taken := time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC)
	got, err := c.FindByTitle(context.Background(), "X", taken)
	if err != nil || len(got) != 2 || got[0].ID != "1" || got[1].ID != "2" {
		t.Fatalf("X: %v %v", got, err)
	}
	if got[0].Uploaded.Unix() != 1700000000 {
		t.Errorf("uploaded %v", got[0].Uploaded)
	}
	got, _ = c.FindByTitle(context.Background(), "X~2", taken)
	if len(got) != 1 || got[0].ID != "3" {
		t.Errorf("X~2: %v", got)
	}
	got, _ = c.FindByTitle(context.Background(), "Xa", taken)
	if len(got) != 0 {
		t.Errorf("Xa: %v", got)
	}
}

func TestFindByTitleWindowAndPages(t *testing.T) {
	c, f := newFake(t, map[string]func(url.Values) any{
		"flickr.photos.search": func(q url.Values) any {
			p, _ := strconv.Atoi(q.Get("page"))
			return ok(map[string]any{"photos": map[string]any{"page": p, "pages": 2, "photo": []any{
				map[string]any{"id": "id" + q.Get("page"), "title": "X", "dateupload": "1"},
			}}})
		},
	})
	taken := time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC)
	got, err := c.FindByTitle(context.Background(), "X", taken)
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	q := f.calls["flickr.photos.search"][0]
	if q.Get("min_taken_date") != "2026-09-12 04:23:29" || q.Get("max_taken_date") != "2026-09-15 04:23:29" {
		// taken -/+ 36h
		t.Errorf("window %s .. %s", q.Get("min_taken_date"), q.Get("max_taken_date"))
	}
	if q.Get("user_id") != "me" || q.Get("extras") != "date_upload" {
		t.Errorf("params %v", q)
	}
}

func snapshotHandlers(geo func(url.Values) any) map[string]func(url.Values) any {
	return map[string]func(url.Values) any{
		"flickr.photos.getInfo": func(q url.Values) any {
			return ok(map[string]any{"photo": map[string]any{
				"id": "9", "owner": map[string]any{"nsid": "me@N01"}, "originalformat": "jpg", "views": "3",
				"title": map[string]any{"_content": "T"}, "description": map[string]any{"_content": "D"},
				"visibility": map[string]any{"ispublic": 1, "isfriend": 0, "isfamily": "1"},
				"dates":      map[string]any{"taken": "2026-09-13 16:23:29", "takengranularity": "0", "posted": "1700000000", "lastupdate": "1700000500"},
				"comments":   map[string]any{"_content": "0"},
				"notes":      map[string]any{"note": []any{}},
				"people":     map[string]any{"haspeople": 0},
				"tags": map[string]any{"tag": []any{
					map[string]any{"id": "1-9-1", "author": "me@N01", "raw": "a b", "machine_tag": 0},
					map[string]any{"id": "1-9-2", "raw": "guard:x=1", "machine_tag": "1"},
				}},
			}})
		},
		"flickr.photos.getFavorites": func(q url.Values) any {
			return ok(map[string]any{"photo": map[string]any{"total": "1"}})
		},
		"flickr.photos.getAllContexts": func(q url.Values) any {
			return ok(map[string]any{"set": []any{map[string]any{"id": "s1"}}})
		},
		"flickr.photos.people.getList": func(q url.Values) any {
			return ok(map[string]any{"people": map[string]any{"total": 0}})
		},
		"flickr.photos.geo.getLocation": geo,
		"flickr.photos.getSizes": func(q url.Values) any {
			return ok(map[string]any{"sizes": map[string]any{"size": []any{
				map[string]any{"label": "Small", "source": "http://x/s.jpg"},
				map[string]any{"label": "Original", "source": "http://x/o.jpg"},
			}}})
		},
	}
}

func TestSnapshotStats(t *testing.T) {
	c, _ := newFake(t, snapshotHandlers(func(url.Values) any {
		return ok(map[string]any{"photo": map[string]any{"location": map[string]any{"latitude": 43.5, "longitude": "10.25", "accuracy": "16"}}})
	}))
	s, err := c.Snapshot(context.Background(), "9")
	if err != nil {
		t.Fatal(err)
	}
	want := Stats{Views: 3, Faves: 1, Albums: 1}
	if s.Stats != want || !s.Stats.Any() {
		t.Errorf("stats %+v", s.Stats)
	}
	if s.Title != "T" || s.Description != "D" || !s.Privacy.Public || s.Privacy.Friend || !s.Privacy.Family {
		t.Errorf("snap %+v", s)
	}
	if len(s.Tags) != 2 || s.Tags[0].ID != "1-9-1" || s.Tags[0].Raw != "a b" || s.Tags[0].MachineTag || !s.Tags[1].MachineTag {
		t.Errorf("tags %+v", s.Tags)
	}
	if s.Owner != "me@N01" || s.Tags[0].Author != "me@N01" || s.Tags[1].Author != "" {
		t.Errorf("owner/author %q %+v", s.Owner, s.Tags)
	}
	if s.Geo == nil || s.Geo.Lat != "43.5" || s.Geo.Lon != "10.25" || s.Geo.Accuracy != 16 {
		t.Errorf("geo %+v", s.Geo)
	}
	if s.Uploaded.Unix() != 1700000000 || s.LastUpdate.Unix() != 1700000500 || s.OriginalFormat != "jpg" || s.Taken.IsZero() {
		t.Errorf("dates %+v", s)
	}
}

func TestSnapshotNoGeo(t *testing.T) {
	c, _ := newFake(t, snapshotHandlers(func(url.Values) any {
		return map[string]any{"stat": "fail", "code": 2, "message": "Photo has no location information."}
	}))
	s, err := c.Snapshot(context.Background(), "9")
	if err != nil || s.Geo != nil {
		t.Fatalf("%+v %v", s.Geo, err)
	}
}

func TestSnapshotPeopleFromList(t *testing.T) {
	h := snapshotHandlers(func(url.Values) any { return map[string]any{"stat": "fail", "code": 2, "message": "x"} })
	h["flickr.photos.people.getList"] = func(url.Values) any {
		return ok(map[string]any{"people": map[string]any{"person": []any{map[string]any{"nsid": "n1"}}}})
	}
	c, _ := newFake(t, h)
	s, err := c.Snapshot(context.Background(), "9")
	if err != nil || len(s.People) != 1 || s.People[0] != "n1" || s.Stats.People != 1 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestStatsZeroAny(t *testing.T) {
	if (Stats{}).Any() {
		t.Error("zero stats must not be Any")
	}
}

func TestDownloadOriginal(t *testing.T) {
	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("JPEGDATA")) }))
	defer img.Close()
	h := snapshotHandlers(nil)
	h["flickr.photos.getSizes"] = func(url.Values) any {
		return ok(map[string]any{"sizes": map[string]any{"size": []any{
			map[string]any{"label": "Small", "source": "http://invalid/s.jpg"},
			map[string]any{"label": "Original", "source": img.URL + "/o.jpg"},
		}}})
	}
	c, _ := newFake(t, h)
	b, err := c.DownloadOriginal(context.Background(), Snapshot{ID: "9"})
	if err != nil || string(b) != "JPEGDATA" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestCheckPerms(t *testing.T) {
	c, _ := newFake(t, map[string]func(url.Values) any{
		"flickr.auth.oauth.checkToken": func(url.Values) any {
			return ok(map[string]any{"oauth": map[string]any{"perms": map[string]any{"_content": "write"}}})
		},
	})
	p, err := c.CheckPerms(context.Background())
	if err != nil || p != "write" {
		t.Fatalf("%q %v", p, err)
	}
}

func TestNewFromEnv(t *testing.T) {
	for _, k := range []string{"FLICKRGO_API_KEY", "FLICKRGO_API_SECRET", "FLICKR_OAUTH_TOKEN", "FLICKR_OAUTH_TOKEN_SECRET"} {
		t.Setenv(k, "")
	}
	if _, err := NewFromEnv(); err == nil {
		t.Fatal("want error")
	}
	for _, k := range []string{"FLICKRGO_API_KEY", "FLICKRGO_API_SECRET", "FLICKR_OAUTH_TOKEN", "FLICKR_OAUTH_TOKEN_SECRET"} {
		t.Setenv(k, "v")
	}
	if _, err := NewFromEnv(); err != nil {
		t.Fatal(err)
	}
}

func TestRetryTransient(t *testing.T) {
	n := 0
	c, _ := newFake(t, map[string]func(url.Values) any{
		"flickr.auth.oauth.checkToken": func(url.Values) any {
			n++
			if n < 3 {
				return map[string]any{"stat": "fail", "code": 105, "message": "down"}
			}
			return ok(map[string]any{"oauth": map[string]any{"perms": map[string]any{"_content": "read"}}})
		},
	})
	if p, err := c.CheckPerms(context.Background()); err != nil || p != "read" || n != 3 {
		t.Fatalf("%q %v %d", p, err, n)
	}
}

func TestFindByBaseGroupsOriginalsAndCopies(t *testing.T) {
	c, f := newFake(t, map[string]func(url.Values) any{
		"flickr.photos.search": func(q url.Values) any {
			p, _ := strconv.Atoi(q.Get("page"))
			photos := []any{
				map[string]any{"id": "1", "title": "X.MP", "dateupload": "1700000000"},
				map[string]any{"id": "2", "title": "X.MP~2", "dateupload": "1700000100"},
				map[string]any{"id": "3", "title": "X.MP~10", "dateupload": "1"},
				map[string]any{"id": "4", "title": "X.MP~0", "dateupload": "1"},
				map[string]any{"id": "5", "title": "X.MP~02", "dateupload": "1"},
				map[string]any{"id": "6", "title": "X.MP~a", "dateupload": "1"},
				map[string]any{"id": "7", "title": "X.MPx", "dateupload": "1"},
				map[string]any{"id": "8", "title": "X", "dateupload": "1"},
			}
			if p == 2 {
				photos = []any{
					map[string]any{"id": "9", "title": "X.MP", "dateupload": "1"},
					map[string]any{"id": "10", "title": "X.MP~2", "dateupload": "1"},
				}
			}
			return ok(map[string]any{"photos": map[string]any{"page": p, "pages": 2, "photo": photos}})
		},
	})
	taken := time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC)
	orig, copies, err := c.FindByBase(context.Background(), "X.MP", taken)
	if err != nil {
		t.Fatal(err)
	}
	if len(orig) != 2 || orig[0].ID != "1" || orig[1].ID != "9" || orig[0].Uploaded.Unix() != 1700000000 {
		t.Errorf("originals %v", orig)
	}
	if len(copies) != 2 || len(copies[2]) != 2 || copies[2][0].ID != "2" || copies[2][1].ID != "10" ||
		len(copies[10]) != 1 || copies[10][0].Title != "X.MP~10" {
		t.Errorf("copies %v", copies)
	}
	if n := len(f.calls["flickr.photos.search"]); n != 2 {
		t.Errorf("search calls %d", n)
	}
	q := f.calls["flickr.photos.search"][0]
	if q.Get("min_taken_date") != "2026-09-12 04:23:29" || q.Get("max_taken_date") != "2026-09-15 04:23:29" {
		t.Errorf("window %s..%s", q.Get("min_taken_date"), q.Get("max_taken_date"))
	}
}

func TestFindByBaseAuthError(t *testing.T) {
	c, _ := newFake(t, map[string]func(url.Values) any{
		"flickr.photos.search": func(q url.Values) any {
			return map[string]any{"stat": "fail", "code": 98, "message": "Invalid auth token"}
		},
	})
	_, _, err := c.FindByBase(context.Background(), "X", time.Now())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 98 {
		t.Fatalf("err %v", err)
	}
}

func TestSnapshotPermissions(t *testing.T) {
	h := snapshotHandlers(func(url.Values) any { return map[string]any{"stat": "fail", "code": 2, "message": "x"} })
	info := h["flickr.photos.getInfo"]
	h["flickr.photos.getInfo"] = func(q url.Values) any {
		r := info(q).(map[string]any)
		r["photo"].(map[string]any)["permissions"] = map[string]any{"permcomment": "1", "permaddmeta": 0}
		return r
	}
	c, _ := newFake(t, h)
	s, err := c.Snapshot(context.Background(), "9")
	if err != nil || s.PermComment != 1 || s.PermAddMeta != 0 {
		t.Fatalf("%d %d %v", s.PermComment, s.PermAddMeta, err)
	}
	// senza "permissions" nella risposta: -1 (sconosciuto)
	c, _ = newFake(t, snapshotHandlers(func(url.Values) any { return map[string]any{"stat": "fail", "code": 2, "message": "x"} }))
	s, err = c.Snapshot(context.Background(), "9")
	if err != nil || s.PermComment != -1 || s.PermAddMeta != -1 {
		t.Fatalf("assenti: %d %d %v", s.PermComment, s.PermAddMeta, err)
	}
}

func TestStatsIgnoresPeople(t *testing.T) {
	if (Stats{People: 3}).Any() {
		t.Error("people must not count as statistics")
	}
	// decisione utente 2026-10-29 (palestra): gli album si copiano, non contano
	if (Stats{Albums: 1}).Any() {
		t.Error("albums must not count as statistics")
	}
}

func ctxSets(h map[string]func(url.Values) any, sets ...map[string]any) {
	var l []any
	for _, s := range sets {
		l = append(l, s)
	}
	h["flickr.photos.getAllContexts"] = func(url.Values) any { return ok(map[string]any{"set": l}) }
}

func TestSnapshotAlbumsAutoNotCounted(t *testing.T) {
	h := snapshotHandlers(func(url.Values) any { return map[string]any{"stat": "fail", "code": 2, "message": "x"} })
	h["flickr.photos.getInfo"] = func(q url.Values) any {
		return ok(map[string]any{"photo": map[string]any{
			"title": map[string]any{"_content": "T"}, "visibility": map[string]any{"ispublic": 1},
			"dates": map[string]any{}, "comments": map[string]any{"_content": "0"},
			"people": map[string]any{"haspeople": 1}}})
	}
	h["flickr.photos.getFavorites"] = func(url.Values) any { return ok(map[string]any{"photo": map[string]any{"total": "0"}}) }
	ctxSets(h, map[string]any{"id": "a1", "title": " auto CARICAMENTO "})
	c, _ := newFake(t, h)
	s, err := c.Snapshot(context.Background(), "9")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Albums) != 1 || s.Albums[0] != (Album{ID: "a1", Title: " auto CARICAMENTO "}) || s.Stats.Albums != 0 || s.Stats.People != 1 || s.Stats.Any() {
		t.Fatalf("%+v", s)
	}
	ctxSets(h, map[string]any{"id": "a1", "title": "Auto Upload"}, map[string]any{"id": "s2", "title": "Sardegna"})
	s, _ = c.Snapshot(context.Background(), "9")
	if len(s.Albums) != 2 || s.Albums[1] != (Album{ID: "s2", Title: "Sardegna"}) || s.Stats.Albums != 1 || s.Stats.Any() {
		t.Fatalf("%+v", s)
	}
}

func TestAutoAlbumsOverride(t *testing.T) {
	if got := ParseAutoAlbums(" Foo , bar,,"); len(got) != 2 || got[0] != "Foo" || got[1] != "bar" {
		t.Fatalf("%q", got)
	}
	h := snapshotHandlers(func(url.Values) any { return map[string]any{"stat": "fail", "code": 2, "message": "x"} })
	ctxSets(h, map[string]any{"id": "a1", "title": "Auto caricamento"}, map[string]any{"id": "f", "title": "foo"})
	c, _ := newFake(t, h)
	c.autoAlbums = ParseAutoAlbums("FOO")
	s, err := c.Snapshot(context.Background(), "9")
	if err != nil || s.Stats.Albums != 1 {
		t.Fatalf("%+v %v", s.Stats, err)
	}
	t.Setenv("FLICKRSYNC_AUTO_ALBUMS", "x, y")
	for _, k := range []string{"FLICKRGO_API_KEY", "FLICKRGO_API_SECRET", "FLICKR_OAUTH_TOKEN", "FLICKR_OAUTH_TOKEN_SECRET"} {
		t.Setenv(k, "v")
	}
	nc, err := NewFromEnv()
	if err != nil || len(nc.autoAlbums) != 2 || nc.autoAlbums[1] != "y" {
		t.Fatalf("%v %v", nc, err)
	}
}
