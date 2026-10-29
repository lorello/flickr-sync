package flickr

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func writeClient(t *testing.T, got *[]url.Values) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		r.ParseForm()
		*got = append(*got, r.PostForm)
		w.Write([]byte(`{"stat":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{BaseURL: srv.URL, APIKey: "k", APISecret: "s", Token: "t", TokenSecret: "ts"})
	c.sleep = func(time.Duration) {}
	return c
}

func TestReplaceMultipart(t *testing.T) {
	for _, tc := range []struct {
		body    string
		wantErr int
	}{
		{`<?xml version="1.0"?><rsp stat="ok"><photoid secret="x">1</photoid></rsp>`, 0},
		{`<rsp stat="fail"><err code="2" msg="Photo not found"/></rsp>`, 2},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/services/replace/" {
				t.Errorf("%s %s", r.Method, r.URL.Path)
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
				return
			}
			if r.FormValue("photo_id") != "42" || r.FormValue("async") != "0" || r.FormValue("oauth_signature") == "" {
				t.Errorf("form %v", r.MultipartForm.Value)
			}
			f, _, err := r.FormFile("photo")
			if err != nil {
				t.Error(err)
				return
			}
			sp := map[string]string{}
			for k, v := range r.MultipartForm.Value {
				if k != "oauth_signature" {
					sp[k] = v[0]
				}
			}
			if want := sign("POST", "http://"+r.Host+"/services/replace/", sp, "s", "ts"); r.FormValue("oauth_signature") != want {
				t.Errorf("signature %q want %q", r.FormValue("oauth_signature"), want)
			}
			if _, ok := sp["photo"]; ok {
				t.Error("file part signed")
			}
			b, _ := io.ReadAll(f)
			if string(b) != "JPEGDATA" {
				t.Errorf("file %q", b)
			}
			w.Write([]byte(tc.body))
		}))
		c := New(Config{UploadBaseURL: srv.URL, APIKey: "k", APISecret: "s", Token: "t", TokenSecret: "ts"})
		err := c.Replace(context.Background(), "42", []byte("JPEGDATA"))
		srv.Close()
		if tc.wantErr == 0 {
			if err != nil {
				t.Errorf("ok: %v", err)
			}
			continue
		}
		var ae *APIError
		if !errors.As(err, &ae) || ae.Code != tc.wantErr || ae.Message != "Photo not found" {
			t.Errorf("fail: %v", err)
		}
	}
}

func TestRemoveGeoAndPerson(t *testing.T) {
	var got []url.Values
	c := writeClient(t, &got)
	ctx := context.Background()
	if err := c.RemoveGeo(ctx, "9"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemovePerson(ctx, "9", "1@N0"); err != nil {
		t.Fatal(err)
	}
	if got[0].Get("method") != "flickr.photos.geo.removeLocation" || got[0].Get("photo_id") != "9" {
		t.Errorf("%v", got[0])
	}
	if got[1].Get("method") != "flickr.photos.people.delete" || got[1].Get("user_id") != "1@N0" || got[1].Get("photo_id") != "9" {
		t.Errorf("%v", got[1])
	}
}

func TestWriteParams(t *testing.T) {
	var got []url.Values
	c := writeClient(t, &got)
	ctx := context.Background()
	taken := time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC)
	steps := []error{
		c.SetPerms(ctx, "1", Privacy{Public: true, Family: true}, 1, 0),
		c.SetMeta(ctx, "1", "T", "D"),
		c.AddTags(ctx, "1", []string{"a b", "c"}),
		c.RemoveTag(ctx, "99-1-x"),
		c.SetDates(ctx, "1", taken, "0"),
		c.SetGeo(ctx, "1", Geo{Lat: "45.1", Lon: "9.2", Accuracy: 16}),
		c.AddPerson(ctx, "1", "n@N1"),
		c.AddToAlbum(ctx, "55", "1"),
		c.RemoveFromAlbum(ctx, "55", "1"),
		c.Delete(ctx, "1"),
		c.SetPerms(ctx, "1", Privacy{}, -1, -1),
	}
	for i, e := range steps {
		if e != nil {
			t.Fatalf("step %d: %v", i, e)
		}
	}
	chk := func(i int, m string, kv ...string) {
		if got[i].Get("method") != m {
			t.Errorf("%d method %s", i, got[i].Get("method"))
		}
		for j := 0; j < len(kv); j += 2 {
			if got[i].Get(kv[j]) != kv[j+1] {
				t.Errorf("%d %s=%q want %q", i, kv[j], got[i].Get(kv[j]), kv[j+1])
			}
		}
	}
	chk(0, "flickr.photos.setPerms", "is_public", "1", "is_friend", "0", "is_family", "1", "perm_comment", "1", "perm_addmeta", "0")
	chk(1, "flickr.photos.setMeta", "title", "T", "description", "D")
	chk(2, "flickr.photos.addTags", "tags", `"a b" "c"`)
	chk(3, "flickr.photos.removeTag", "tag_id", "99-1-x")
	chk(4, "flickr.photos.setDates", "date_taken", "2026-09-13 16:23:29", "date_taken_granularity", "0")
	chk(5, "flickr.photos.geo.setLocation", "lat", "45.1", "lon", "9.2", "accuracy", "16")
	chk(6, "flickr.photos.people.add", "user_id", "n@N1")
	chk(7, "flickr.photosets.addPhoto", "photoset_id", "55", "photo_id", "1")
	chk(8, "flickr.photosets.removePhoto", "photoset_id", "55", "photo_id", "1")
	chk(9, "flickr.photos.delete", "photo_id", "1")
	// valori sconosciuti (-1): ripiego documentato 3/2
	chk(10, "flickr.photos.setPerms", "is_public", "0", "perm_comment", "3", "perm_addmeta", "2")
}

func TestReplaceHTTPStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", 502)
	}))
	defer srv.Close()
	c := New(Config{UploadBaseURL: srv.URL})
	err := c.Replace(context.Background(), "1", []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("%v", err)
	}
}
