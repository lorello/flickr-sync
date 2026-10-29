package flickr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// Large originals take longer than the REST timeout: the download (and the
// replace upload) use transferTimeout, REST calls keep restTimeout.
func TestDownloadUsesLongTimeoutRESTShort(t *testing.T) {
	oldRest, oldTransfer := restTimeout, transferTimeout
	restTimeout, transferTimeout = 100*time.Millisecond, 5*time.Second
	t.Cleanup(func() { restTimeout, transferTimeout = oldRest, oldTransfer })

	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte("BIG"))
	}))
	defer img.Close()
	h := snapshotHandlers(nil)
	h["flickr.photos.getSizes"] = func(url.Values) any {
		return ok(map[string]any{"sizes": map[string]any{"size": []any{
			map[string]any{"label": "Original", "source": img.URL + "/o.jpg"}}}})
	}
	h["flickr.auth.oauth.checkToken"] = func(url.Values) any {
		time.Sleep(300 * time.Millisecond)
		return ok(map[string]any{"oauth": map[string]any{"perms": map[string]any{"_content": "write"}}})
	}
	c, _ := newFake(t, h)
	b, err := c.DownloadOriginal(context.Background(), Snapshot{ID: "9"})
	if err != nil || string(b) != "BIG" {
		t.Fatalf("download %q %v", b, err)
	}
	if _, err := c.CheckPerms(context.Background()); err == nil {
		t.Fatal("REST must keep the short timeout")
	}
}
