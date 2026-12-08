package report

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTelegramSendsMessage(t *testing.T) {
	var path, chat, text string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		r.ParseForm()
		chat, text = r.PostForm.Get("chat_id"), r.PostForm.Get("text")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	send := Telegram(srv.URL, "123:abc", "42", srv.Client())
	if err := send("flickr-sync", "3 foto aggiornate su Flickr"); err != nil {
		t.Fatal(err)
	}
	if path != "/bot123:abc/sendMessage" || chat != "42" || text != "flickr-sync: 3 foto aggiornate su Flickr" {
		t.Fatalf("%q %q %q", path, chat, text)
	}
}

func TestTelegramErrorHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"ok":false,"description":"Unauthorized"}`))
	}))
	defer srv.Close()
	err := Telegram(srv.URL, "123:segreto", "42", srv.Client())("t", "b")
	if err == nil || strings.Contains(err.Error(), "segreto") || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("%v", err)
	}
	// errore di rete: l'URL (col token) non deve finire nel messaggio
	srv.Close()
	err = Telegram(srv.URL, "123:segreto", "42", srv.Client())("t", "b")
	if err == nil || strings.Contains(err.Error(), "segreto") {
		t.Fatalf("%v", err)
	}
}
