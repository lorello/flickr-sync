package flickr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Documented Twitter OAuth 1.0a example.
func TestSignKnownVector(t *testing.T) {
	params := map[string]string{
		"status":                 "Hello Ladies + Gentlemen, a signed OAuth request!",
		"include_entities":       "true",
		"oauth_consumer_key":     "xvz1evFS4wEEPTGEFPHBog",
		"oauth_nonce":            "kYjzVBB8Y0ZFabxSWbWovY3uYSQ2pTgmZeNu2VS4cg",
		"oauth_signature_method": "HMAC-SHA1",
		"oauth_timestamp":        "1318622958",
		"oauth_token":            "370773112-GmHxMAgYyLbNEtIKZeRNFsMKPR9EyMZeS9weJAEb",
		"oauth_version":          "1.0",
	}
	got := sign("POST", "https://api.twitter.com/1.1/statuses/update.json", params,
		"kAcSOqF21Fu85e7zjz7ZN2U4ZRhfV3WpwPAoE3Z7kBw", "LswwdoUaIvS8ltyTt5jkRh4J50vUPVVHtR2YPi5kE")
	if got != "hCtSmYh+iHYCEqBWrE7C7hYmtUk=" {
		t.Errorf("sig %s", got)
	}
}

func TestCallPacesRESTRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"stat":"ok","oauth":{"perms":{"_content":"write"}}}`))
	}))
	defer srv.Close()
	c := New(Config{BaseURL: srv.URL, MinInterval: time.Second})
	clock := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	c.now = func() time.Time { return clock }
	c.sleep = func(d time.Duration) { slept = append(slept, d); clock = clock.Add(d) }
	for i := 0; i < 3; i++ {
		if _, err := c.CheckPerms(context.Background()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(300 * time.Millisecond) // la chiamata stessa "dura" 300ms
	}
	if len(slept) != 2 || slept[0] != 700*time.Millisecond || slept[1] != 700*time.Millisecond {
		t.Fatalf("pause %v", slept)
	}
	// MinInterval 0: nessuna pausa
	c0 := New(Config{BaseURL: srv.URL})
	c0.sleep = func(d time.Duration) { t.Fatalf("pausa %v con MinInterval 0", d) }
	for i := 0; i < 2; i++ {
		if _, err := c0.CheckPerms(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if DefaultMinInterval != time.Second {
		t.Fatalf("default %v", DefaultMinInterval)
	}
}
