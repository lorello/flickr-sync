package flickr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// La CDN di Flickr risponde 502 allo User-Agent di default di Go.
func TestUserAgentOnEveryRequest(t *testing.T) {
	var restUA, uploadUA string
	guard := func(rec *string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ua := r.UserAgent()
			if rec != nil {
				*rec = ua
			}
			if strings.HasPrefix(ua, "Go-http-client") {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Write([]byte(`<rsp stat="ok"><photoid>1</photoid></rsp>`))
		}
	}
	cdn := httptest.NewServer(guard(nil))
	defer cdn.Close()
	rest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		restUA = r.UserAgent()
		w.Write([]byte(`{"stat":"ok","oauth":{"perms":{"_content":"write"}}}`))
	}))
	defer rest.Close()
	up := httptest.NewServer(guard(&uploadUA))
	defer up.Close()

	c := New(Config{BaseURL: rest.URL, UploadBaseURL: up.URL, APIKey: "k", APISecret: "s", Token: "t", TokenSecret: "ts"})
	ctx := context.Background()

	b, err := c.DownloadOriginal(ctx, Snapshot{ID: "9", OriginalURL: cdn.URL + "/o.jpg"})
	if err != nil || len(b) == 0 {
		t.Fatalf("download: %q %v", b, err)
	}
	if _, err := c.CheckPerms(ctx); err != nil {
		t.Fatal(err)
	}
	if restUA != UserAgent {
		t.Errorf("REST UA %q want %q", restUA, UserAgent)
	}
	if err := c.Replace(ctx, "42", []byte("JPEG")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if uploadUA != UserAgent {
		t.Errorf("replace UA %q want %q", uploadUA, UserAgent)
	}
}
