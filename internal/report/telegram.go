package report

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TelegramAPI e' l'indirizzo dell'API dei bot Telegram.
const TelegramAPI = "https://api.telegram.org"

// Telegram restituisce un Notify che manda "titolo: testo" alla chat chatID
// con il bot token. Gli errori non contengono mai il token (che sta nell'URL).
func Telegram(baseURL, token, chatID string, hc *http.Client) func(title, body string) error {
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	return func(title, body string) error {
		form := url.Values{"chat_id": {chatID}, "text": {title + ": " + body}}
		resp, err := hc.PostForm(baseURL+"/bot"+token+"/sendMessage", form)
		if err != nil {
			msg := err.Error()
			if ue, ok := err.(*url.Error); ok {
				msg = ue.Err.Error()
			}
			return fmt.Errorf("telegram: %s", strings.ReplaceAll(msg, token, "<token>"))
		}
		defer resp.Body.Close()
		var r struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if err := json.Unmarshal(b, &r); err != nil || !r.OK {
			return fmt.Errorf("telegram: HTTP %d: %s", resp.StatusCode, r.Description)
		}
		return nil
	}
}

// Error: avviso per un giro automatico fallito.
func (r *Report) Error(msg string) { r.notify("scan fallito: " + msg) }
