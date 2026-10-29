package flickr

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	replacePath = "/services/replace/"
)

func b01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// Replace sostituisce i pixel della foto id con jpeg (POST multipart a
// UploadBaseURL/services/replace/). Firma OAuth 1.0a: metodo POST, URL senza
// query, SOLO parametri non-file (photo_id, async=0, oauth_*); la parte file
// "photo" e' esclusa. I parametri oauth_* viaggiano come campi del form (non
// nell'header Authorization). Nessun retry: un replace non va ripetuto alla
// cieca. Risposta XML <rsp stat="ok"> oppure <rsp stat="fail"><err .../>.
// Timeout di upload transferTimeout (5 minuti, client HTTP separato dai 30s
// del client REST: prima il client REST da 30s limitava anche l'upload). ATTENZIONE:
// un timeout o un errore di rete NON significa che la foto non sia stata
// sostituita; il chiamante deve rileggere lo stato prima di riprovare.
func (c *Client) Replace(ctx context.Context, id string, jpeg []byte) error {
	return c.permanent(ctx, c.replace(ctx, id, jpeg))
}

func (c *Client) replace(ctx context.Context, id string, jpeg []byte) error {
	ctx, cancel := context.WithTimeout(ctx, transferTimeout)
	defer cancel()
	fields := map[string]string{
		"oauth_nonce":            nonce(32),
		"oauth_timestamp":        strconv.FormatInt(time.Now().Unix(), 10),
		"oauth_consumer_key":     c.key,
		"oauth_token":            c.token,
		"oauth_signature_method": "HMAC-SHA1",
		"oauth_version":          "1.0",
		"photo_id":               id,
		"async":                  "0",
	}
	endpoint := c.uploadURL + replacePath
	fields["oauth_signature"] = sign(http.MethodPost, endpoint, fields, c.secret, c.tokenSecret)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return err
		}
	}
	fw, err := mw.CreateFormFile("photo", "photo.jpg")
	if err != nil {
		return err
	}
	if _, err := fw.Write(jpeg); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if err != nil {
		return stripURL(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("User-Agent", UserAgent)
	resp, err := c.transfer.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return stripURL(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("replace: http %d", resp.StatusCode)
	}
	var rsp struct {
		Stat string `xml:"stat,attr"`
		Err  struct {
			Code int    `xml:"code,attr"`
			Msg  string `xml:"msg,attr"`
		} `xml:"err"`
	}
	if err := xml.Unmarshal(body, &rsp); err != nil {
		return fmt.Errorf("replace: invalid response (http %d): %w", resp.StatusCode, err)
	}
	if rsp.Stat != "ok" {
		return &APIError{Code: rsp.Err.Code, Message: rsp.Err.Msg}
	}
	return nil
}

func (c *Client) write(ctx context.Context, method string, params map[string]string) error {
	_, err := c.call(ctx, method, params, true)
	return c.permanent(ctx, err)
}

// Valori di ripiego per perm_comment/perm_addmeta quando quelli della foto
// non sono noti (Snapshot li riporta a -1): l'API li vuole comunque.
// 3 = tutti possono commentare, 2 = i contatti possono aggiungere metadati.
const (
	FallbackPermComment = 3
	FallbackPermAddMeta = 2
)

// SetPerms imposta la visibilita' p. permComment/permAddMeta sono obbligatori
// per l'API: il chiamante passa i valori correnti della foto (Snapshot) cosi'
// non cambiano; se sconosciuti (< 0) si usano FallbackPermComment/AddMeta.
func (c *Client) SetPerms(ctx context.Context, id string, p Privacy, permComment, permAddMeta int) error {
	if permComment < 0 {
		permComment = FallbackPermComment
	}
	if permAddMeta < 0 {
		permAddMeta = FallbackPermAddMeta
	}
	return c.write(ctx, "flickr.photos.setPerms", map[string]string{
		"photo_id": id, "is_public": b01(p.Public), "is_friend": b01(p.Friend), "is_family": b01(p.Family),
		"perm_comment": strconv.Itoa(permComment), "perm_addmeta": strconv.Itoa(permAddMeta),
	})
}

func (c *Client) SetMeta(ctx context.Context, id, title, desc string) error {
	return c.write(ctx, "flickr.photos.setMeta", map[string]string{"photo_id": id, "title": title, "description": desc})
}

// AddTags aggiunge tag raw, ciascuno tra doppi apici, separati da spazio.
func (c *Client) AddTags(ctx context.Context, id string, raw []string) error {
	q := make([]string, len(raw))
	for i, r := range raw {
		q[i] = `"` + strings.ReplaceAll(r, `"`, "") + `"`
	}
	return c.write(ctx, "flickr.photos.addTags", map[string]string{"photo_id": id, "tags": strings.Join(q, " ")})
}

func (c *Client) RemoveTag(ctx context.Context, tagID string) error {
	return c.write(ctx, "flickr.photos.removeTag", map[string]string{"tag_id": tagID})
}

// SetDates: taken e' l'ora "a muro" cosi' come la restituisce Snapshot;
// non convertire fusi orari.
func (c *Client) SetDates(ctx context.Context, id string, taken time.Time, granularity string) error {
	return c.write(ctx, "flickr.photos.setDates", map[string]string{
		"photo_id": id, "date_taken": taken.Format(mysqlTime), "date_taken_granularity": granularity,
	})
}

func (c *Client) SetGeo(ctx context.Context, id string, g Geo) error {
	return c.write(ctx, "flickr.photos.geo.setLocation", map[string]string{
		"photo_id": id, "lat": g.Lat, "lon": g.Lon, "accuracy": strconv.Itoa(g.Accuracy),
	})
}

func (c *Client) RemoveGeo(ctx context.Context, id string) error {
	return c.write(ctx, "flickr.photos.geo.removeLocation", map[string]string{"photo_id": id})
}

func (c *Client) AddPerson(ctx context.Context, id, nsid string) error {
	return c.write(ctx, "flickr.photos.people.add", map[string]string{"photo_id": id, "user_id": nsid})
}

func (c *Client) RemovePerson(ctx context.Context, id, nsid string) error {
	return c.write(ctx, "flickr.photos.people.delete", map[string]string{"photo_id": id, "user_id": nsid})
}

// AddToAlbum aggiunge la foto all'album (photoset).
func (c *Client) AddToAlbum(ctx context.Context, albumID, photoID string) error {
	return c.write(ctx, "flickr.photosets.addPhoto", map[string]string{"photoset_id": albumID, "photo_id": photoID})
}

// RemoveFromAlbum toglie la foto dall'album (photoset).
func (c *Client) RemoveFromAlbum(ctx context.Context, albumID, photoID string) error {
	return c.write(ctx, "flickr.photosets.removePhoto", map[string]string{"photoset_id": albumID, "photo_id": photoID})
}

// Delete cancella DEFINITIVAMENTE la foto. Richiede un token con permesso
// `delete` (quello attuale e' `write`: Flickr risponde con codice 99).
func (c *Client) Delete(ctx context.Context, id string) error {
	return c.write(ctx, "flickr.photos.delete", map[string]string{"photo_id": id})
}
