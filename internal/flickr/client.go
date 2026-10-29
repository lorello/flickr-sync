// Package flickr e' un client minimale per l'API REST di Flickr usato da
// flickr-sync: letture (ricerca per titolo, snapshot completo, download
// dell'originale) e, in write.go, le operazioni di allineamento. OAuth 1.0a,
// retry sugli errori transitori, BaseURL iniettabile per i test.
package flickr

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL e' l'host di produzione; iniettabile per i test.
	DefaultBaseURL = "https://api.flickr.com"
	restPath       = "/services/rest"
	// DefaultUploadBaseURL e' l'host di upload/replace; iniettabile per i test.
	DefaultUploadBaseURL = "https://up.flickr.com"

	maxAttempts    = 4 // 1 tentativo + 3 retry
	retryBaseDelay = 2 * time.Second
	perPage        = 500

	// DefaultMinInterval e' la pausa minima fra due chiamate REST usata da
	// NewFromEnv: la chiave API e' condivisa con flickr-motion-scanner, cosi'
	// flickr-sync non supera ~3600 chiamate/ora (limite Flickr per chiave).
	DefaultMinInterval = time.Second

	flickrServiceUnavailable = 105
	nonceAlphabet            = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// Timeout HTTP (variabili per i test): restTimeout per le chiamate REST,
// transferTimeout per download dei file e upload/replace (originali grandi).
var (
	restTimeout     = 30 * time.Second
	transferTimeout = 5 * time.Minute
)

// APIError e' un errore applicativo restituito da Flickr (stat != ok).
type APIError struct {
	Code    int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("flickr api error %d: %s", e.Code, e.Message) }

// transientError marca un errore ritentabile (rete, 429, 5xx, body non JSON).
type transientError struct{ err error }

func (e *transientError) Error() string   { return e.err.Error() }
func (e *transientError) Unwrap() error   { return e.err }
func (e *transientError) Transient() bool { return true }

// Transient: Flickr 105 (service unavailable) is a service outage, not a
// problem of the photo.
func (e *APIError) Transient() bool { return e.Code == flickrServiceUnavailable }

// PermanentError marks a failure that is specific to one photo/request and
// will not fix itself by retrying (4xx, missing sizes, API errors). Callers
// may treat it per photo; every other error means "service trouble".
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string   { return e.Err.Error() }
func (e *PermanentError) Unwrap() error   { return e.Err }
func (e *PermanentError) Permanent() bool { return true }

func (c *Client) permanent(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || isTransient(err) {
		return err
	}
	return &PermanentError{err}
}

// stripURL unwraps *url.Error so the request URL (which carries the OAuth
// consumer key, token and signature) never reaches error strings or logs.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

func isTransient(err error) bool {
	var te *transientError
	if errors.As(err, &te) {
		return true
	}
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == flickrServiceUnavailable
}

// Config raccoglie credenziali e base URL.
type Config struct {
	BaseURL       string // vuoto = DefaultBaseURL
	UploadBaseURL string // vuoto = DefaultUploadBaseURL
	APIKey        string
	APISecret     string
	Token         string
	TokenSecret   string
	HTTPClient    *http.Client // opzionale
	// MinInterval e' la pausa minima fra l'inizio di due chiamate REST
	// (api.flickr.com, retry compresi); non vale per l'host di upload/replace
	// ne' per il download dei file. 0 = nessuna pausa (test); NewFromEnv usa
	// DefaultMinInterval.
	MinInterval time.Duration
	// AutoAlbums: titoli degli album automatici (non contano come
	// statistiche). nil = DefaultAutoAlbums.
	AutoAlbums []string
}

// Client parla con Flickr firmando OAuth 1.0a.
type Client struct {
	baseURL, uploadURL              string
	key, secret, token, tokenSecret string
	http                            *http.Client // REST (restTimeout)
	transfer                        *http.Client // download/upload (transferTimeout)
	sleep                           func(time.Duration)
	now                             func() time.Time

	autoAlbums  []string
	minInterval time.Duration
	paceMu      sync.Mutex
	lastCall    time.Time
}

// New costruisce un Client da una Config esplicita.
func New(cfg Config) *Client {
	// HTTPClient esplicito: usato per tutto (il chiamante sceglie i timeout).
	hc, tc := cfg.HTTPClient, cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: restTimeout}
		tc = &http.Client{Timeout: transferTimeout}
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	up := strings.TrimRight(cfg.UploadBaseURL, "/")
	if up == "" {
		up = DefaultUploadBaseURL
	}
	return &Client{
		baseURL: base, uploadURL: up, key: cfg.APIKey, secret: cfg.APISecret,
		token: cfg.Token, tokenSecret: cfg.TokenSecret,
		http: hc, transfer: tc, sleep: time.Sleep, now: time.Now, minInterval: cfg.MinInterval,
		autoAlbums: cfg.AutoAlbums,
	}
}

// NewFromEnv legge le credenziali dalle variabili d'ambiente.
func NewFromEnv() (*Client, error) {
	vars := map[string]string{}
	var missing []string
	for _, k := range []string{"FLICKRGO_API_KEY", "FLICKRGO_API_SECRET", "FLICKR_OAUTH_TOKEN", "FLICKR_OAUTH_TOKEN_SECRET"} {
		v := os.Getenv(k)
		if v == "" {
			missing = append(missing, k)
		}
		vars[k] = v
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing env vars: %s", strings.Join(missing, ", "))
	}
	return New(Config{
		APIKey: vars["FLICKRGO_API_KEY"], APISecret: vars["FLICKRGO_API_SECRET"],
		Token: vars["FLICKR_OAUTH_TOKEN"], TokenSecret: vars["FLICKR_OAUTH_TOKEN_SECRET"],
		MinInterval: DefaultMinInterval,
		AutoAlbums:  ParseAutoAlbums(os.Getenv(AutoAlbumsEnv)),
	}), nil
}

// ---- OAuth 1.0a ----

func isUnreserved(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// percentEncode: RFC3986 (spazio -> %20), come richiesto da OAuth 1.0a.
func percentEncode(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if isUnreserved(s[i]) {
			sb.WriteByte(s[i])
		} else {
			fmt.Fprintf(&sb, "%%%02X", s[i])
		}
	}
	return sb.String()
}

func nonce(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	out := make([]byte, n)
	for i, v := range buf {
		out[i] = nonceAlphabet[int(v)%len(nonceAlphabet)]
	}
	return string(out)
}

func sign(method, rawURL string, params map[string]string, consumerSecret, tokenSecret string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, percentEncode(k)+"="+percentEncode(params[k]))
	}
	base := strings.ToUpper(method) + "&" + percentEncode(rawURL) + "&" + percentEncode(strings.Join(pairs, "&"))
	mac := hmac.New(sha1.New, []byte(percentEncode(consumerSecret)+"&"+percentEncode(tokenSecret)))
	mac.Write([]byte(base))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ---- trasporto con retry ----

// call esegue un metodo REST con retry/backoff sugli errori transitori
// (rete, 429, 5xx, JSON invalido, Flickr 105). Gli errori applicativi non
// vengono ritentati. write=true usa POST, altrimenti GET.
func (c *Client) call(ctx context.Context, method string, params map[string]string, write bool) (map[string]any, error) {
	var res map[string]any
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		c.pace()
		res, err = c.callOnce(ctx, method, params, write)
		if err == nil || !isTransient(err) {
			return res, err
		}
		if attempt < maxAttempts {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			c.sleep(retryBaseDelay << (attempt - 1))
		}
	}
	return nil, err
}

// pace attende quanto serve perche' fra l'inizio di due chiamate REST
// passino almeno minInterval.
func (c *Client) pace() {
	if c.minInterval <= 0 {
		return
	}
	c.paceMu.Lock()
	defer c.paceMu.Unlock()
	if !c.lastCall.IsZero() {
		if wait := c.minInterval - c.now().Sub(c.lastCall); wait > 0 {
			c.sleep(wait)
		}
	}
	c.lastCall = c.now()
}

func (c *Client) callOnce(ctx context.Context, method string, params map[string]string, write bool) (map[string]any, error) {
	full := map[string]string{
		"oauth_nonce":            nonce(32),
		"oauth_timestamp":        strconv.FormatInt(time.Now().Unix(), 10),
		"oauth_consumer_key":     c.key,
		"oauth_token":            c.token,
		"oauth_signature_method": "HMAC-SHA1",
		"oauth_version":          "1.0",
		"method":                 method,
		"format":                 "json",
		"nojsoncallback":         "1",
	}
	for k, v := range params {
		full[k] = v
	}
	endpoint := c.baseURL + restPath
	verb := http.MethodGet
	if write {
		verb = http.MethodPost
	}
	full["oauth_signature"] = sign(verb, endpoint, full, c.secret, c.tokenSecret)
	q := url.Values{}
	for k, v := range full {
		q.Set(k, v)
	}

	var req *http.Request
	var err error
	if write {
		req, err = http.NewRequestWithContext(ctx, verb, endpoint, strings.NewReader(q.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, verb, endpoint+"?"+q.Encode(), nil)
	}
	if err != nil {
		return nil, stripURL(err)
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &transientError{stripURL(err)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &transientError{err}
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, &transientError{fmt.Errorf("flickr http %d", resp.StatusCode)}
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &transientError{fmt.Errorf("invalid JSON from flickr: %w", err)}
	}
	if stat, _ := out["stat"].(string); stat != "ok" {
		msg, _ := out["message"].(string)
		if msg == "" {
			msg = "unknown flickr error"
		}
		code, _ := out["code"].(float64)
		return nil, &APIError{Code: int(code), Message: msg}
	}
	return out, nil
}

// ---- helper di parsing (Flickr mescola stringhe e numeri) ----

func asInt(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	}
	return 0
}

func asStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return ""
}

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }

// content legge un campo {"_content": "..."} (o una stringa semplice).
func content(v any) string {
	if m := obj(v); m != nil {
		return asStr(m["_content"])
	}
	return asStr(v)
}

// unixOrZero: a missing/zero timestamp is the zero time (never 1970).
func unixOrZero(v any) time.Time {
	n := asInt(v)
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// ---- download immagini ----

// statusError: non-retryable HTTP status (4xx) from the image host.
type statusError struct{ code int }

func (e *statusError) Error() string { return fmt.Sprintf("download http %d", e.code) }

func (c *Client) fetch(ctx context.Context, src string) ([]byte, error) {
	var body []byte
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		body, err = c.download(ctx, src)
		if err == nil || !isTransient(err) {
			return body, err
		}
		if attempt < maxAttempts {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			c.sleep(retryBaseDelay << (attempt - 1))
		}
	}
	return nil, err
}

func (c *Client) download(ctx context.Context, src string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, stripURL(err)
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := c.transfer.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &transientError{stripURL(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, &transientError{fmt.Errorf("download http %d", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{resp.StatusCode}
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &transientError{err}
	}
	return b, nil
}

// UserAgent e' inviato su ogni richiesta: la CDN (live.staticflickr.com)
// risponde 502 allo User-Agent di default di Go.
const UserAgent = "flickr-sync/1.0 (+https://www.flickr.com/people/lorello)"
