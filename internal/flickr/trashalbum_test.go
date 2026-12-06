package flickr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// formClient: test server dispatching on the "method" form value (GET query
// or POST body).
func formClient(t *testing.T, h map[string]func(q url.Values) any) (*Client, *[]url.Values) {
	var calls []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		calls = append(calls, r.Form)
		fn, ok := h[r.Form.Get("method")]
		if !ok {
			t.Errorf("unexpected method %s", r.Form.Get("method"))
			http.Error(w, "x", 500)
			return
		}
		json.NewEncoder(w).Encode(fn(r.Form))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{BaseURL: srv.URL, APIKey: "k", APISecret: "s", Token: "t", TokenSecret: "ts"})
	c.sleep = func(time.Duration) {}
	return c, &calls
}

func TestTrashAlbumIsAutoEvenWithCustomList(t *testing.T) {
	c := New(Config{AutoAlbums: []string{"Altro"}})
	if !c.IsAutoAlbum(TrashAlbumTitle) || !c.IsAutoAlbum("Altro") || c.IsAutoAlbum("Mare") {
		t.Fatal("IsAutoAlbum")
	}
}

func TestFindAlbumByTitlePaginates(t *testing.T) {
	c, _ := formClient(t, map[string]func(url.Values) any{
		"flickr.photosets.getList": func(q url.Values) any {
			if q.Get("page") == "1" {
				return ok(map[string]any{"photosets": map[string]any{"page": 1, "pages": 2, "photoset": []any{
					map[string]any{"id": "1", "title": map[string]any{"_content": "Mare"}}}}})
			}
			return ok(map[string]any{"photosets": map[string]any{"page": 2, "pages": 2, "photoset": []any{
				map[string]any{"id": "77", "title": map[string]any{"_content": TrashAlbumTitle}}}}})
		},
	})
	id, err := c.FindAlbumByTitle(context.Background(), TrashAlbumTitle)
	if err != nil || id != "77" {
		t.Fatalf("%q %v", id, err)
	}
	id, err = c.FindAlbumByTitle(context.Background(), "Nessuno")
	if err != nil || id != "" {
		t.Fatalf("%q %v", id, err)
	}
}

func TestAlbumExists(t *testing.T) {
	c, _ := formClient(t, map[string]func(url.Values) any{
		"flickr.photosets.getInfo": func(q url.Values) any {
			if q.Get("photoset_id") == "77" {
				return ok(map[string]any{"photoset": map[string]any{"id": "77"}})
			}
			return map[string]any{"stat": "fail", "code": 1, "message": "Photoset not found"}
		},
	})
	if ok, err := c.AlbumExists(context.Background(), "77"); !ok || err != nil {
		t.Fatalf("77: %v %v", ok, err)
	}
	if ok, err := c.AlbumExists(context.Background(), "9"); ok || err != nil {
		t.Fatalf("9: %v %v", ok, err)
	}
}

func TestCreateAlbum(t *testing.T) {
	c, calls := formClient(t, map[string]func(url.Values) any{
		"flickr.photosets.create": func(q url.Values) any {
			return ok(map[string]any{"photoset": map[string]any{"id": "88", "url": "x"}})
		},
	})
	id, err := c.CreateAlbum(context.Background(), TrashAlbumTitle, "42")
	if err != nil || id != "88" {
		t.Fatalf("%q %v", id, err)
	}
	q := (*calls)[0]
	if q.Get("title") != TrashAlbumTitle || q.Get("primary_photo_id") != "42" {
		t.Fatalf("params %v", q)
	}
}

func TestAlbumIDsByTitleFindsAll(t *testing.T) {
	c, _ := formClient(t, map[string]func(url.Values) any{
		"flickr.photosets.getList": func(q url.Values) any {
			if q.Get("page") == "1" {
				return ok(map[string]any{"photosets": map[string]any{"page": 1, "pages": 2, "photoset": []any{
					map[string]any{"id": "1", "title": map[string]any{"_content": "Auto caricamento"}},
					map[string]any{"id": "2", "title": map[string]any{"_content": "Mare"}}}}})
			}
			return ok(map[string]any{"photosets": map[string]any{"page": 2, "pages": 2, "photoset": []any{
				map[string]any{"id": "3", "title": map[string]any{"_content": " auto CARICAMENTO "}}}}})
		},
	})
	ids, err := c.AlbumIDsByTitle(context.Background(), "Auto caricamento")
	if err != nil || len(ids) != 2 || ids[0] != "1" || ids[1] != "3" {
		t.Fatalf("%v %v", ids, err)
	}
}

func TestAlbumPhotoIDsPaginates(t *testing.T) {
	c, calls := formClient(t, map[string]func(url.Values) any{
		"flickr.photosets.getPhotos": func(q url.Values) any {
			if q.Get("photoset_id") != "9" {
				return map[string]any{"stat": "fail", "code": 1, "message": "Photoset not found"}
			}
			if q.Get("page") == "1" {
				return ok(map[string]any{"photoset": map[string]any{"page": 1, "pages": 2, "total": "3", "photo": []any{
					map[string]any{"id": "a"}, map[string]any{"id": "b"}}}})
			}
			return ok(map[string]any{"photoset": map[string]any{"page": "2", "pages": "2", "total": "3", "photo": []any{
				map[string]any{"id": "c"}}}})
		},
	})
	ids, err := c.AlbumPhotoIDs(context.Background(), "9")
	if err != nil || strings.Join(ids, ",") != "a,b,c" {
		t.Fatalf("%v %v", ids, err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls %v", *calls)
	}
	// album sparito (svuotato e cancellato da Flickr): nessuna foto, nessun errore
	ids, err = c.AlbumPhotoIDs(context.Background(), "8")
	if err != nil || len(ids) != 0 {
		t.Fatalf("%v %v", ids, err)
	}
}
