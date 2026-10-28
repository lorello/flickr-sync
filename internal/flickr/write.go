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

const replacePath = "/services/replace/"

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
func (c *Client) Replace(ctx context.Context, id string, jpeg []byte) error {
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
	resp, err := c.http.Do(req)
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

// SetPerms imposta la visibilita'. v1: perm_comment=3 (tutti) e
// perm_addmeta=2 (contatti) sono obbligatori per l'API e sono
// passati fissi, senza rileggere i valori correnti.
func (c *Client) SetPerms(ctx context.Context, id string, p Privacy) error {
	return c.write(ctx, "flickr.photos.setPerms", map[string]string{
		"photo_id": id, "is_public": b01(p.Public), "is_friend": b01(p.Friend), "is_family": b01(p.Family),
		"perm_comment": "3", "perm_addmeta": "2",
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

func (c *Client) Delete(ctx context.Context, id string) error {
	return c.write(ctx, "flickr.photos.delete", map[string]string{"photo_id": id})
}
