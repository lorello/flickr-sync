package flickr

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// TrashAlbumTitle e' l'album in cui flickr-sync mette ogni foto cestinata.
// Conta sempre come album automatico (IsAutoAlbum): non e' una statistica,
// non si copia ne' si toglie con gli altri album, non blocca purge.
const TrashAlbumTitle = "Cestino flickr-sync"

// flickrNotFound: codice Flickr 1 (foto/album non trovato).
const flickrNotFound = 1

// FindAlbumByTitle cerca fra gli album dell'utente (photosets.getList) quello
// col titolo dato (senza distinzione maiuscole); "" se non c'e'.
func (c *Client) FindAlbumByTitle(ctx context.Context, title string) (string, error) {
	for page := 1; ; page++ {
		res, err := c.call(ctx, "flickr.photosets.getList", map[string]string{
			"page": strconv.Itoa(page), "per_page": strconv.Itoa(perPage)}, false)
		if err != nil {
			return "", c.permanent(ctx, err)
		}
		sets := obj(res["photosets"])
		list, _ := sets["photoset"].([]any)
		for _, it := range list {
			a := obj(it)
			if strings.EqualFold(strings.TrimSpace(content(a["title"])), title) {
				return asStr(a["id"]), nil
			}
		}
		if int64(page) >= asInt(sets["pages"]) || len(list) == 0 {
			return "", nil
		}
	}
}

// AlbumExists: false se photosets.getInfo risponde "non trovato" (codice 1).
func (c *Client) AlbumExists(ctx context.Context, id string) (bool, error) {
	_, err := c.call(ctx, "flickr.photosets.getInfo", map[string]string{"photoset_id": id}, false)
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == flickrNotFound {
		return false, nil
	}
	if err != nil {
		return false, c.permanent(ctx, err)
	}
	return true, nil
}

// CreateAlbum crea un album con primaryID come foto di copertina (che ne
// diventa membro) e ne ritorna l'id.
func (c *Client) CreateAlbum(ctx context.Context, title, primaryID string) (string, error) {
	res, err := c.call(ctx, "flickr.photosets.create", map[string]string{"title": title, "primary_photo_id": primaryID}, true)
	if err != nil {
		return "", c.permanent(ctx, err)
	}
	id := asStr(obj(res["photoset"])["id"])
	if id == "" {
		return "", fmt.Errorf("flickr: photosets.create senza id")
	}
	return id, nil
}

// AlbumIDsByTitle: gli id di TUTTI gli album dell'utente con quel titolo
// (senza distinzione maiuscole/spazi). L'app Flickr puo' averne creati piu'
// d'uno con lo stesso nome.
func (c *Client) AlbumIDsByTitle(ctx context.Context, title string) ([]string, error) {
	want := strings.TrimSpace(title)
	var ids []string
	for page := 1; ; page++ {
		res, err := c.call(ctx, "flickr.photosets.getList", map[string]string{
			"page": strconv.Itoa(page), "per_page": strconv.Itoa(perPage)}, false)
		if err != nil {
			return nil, c.permanent(ctx, err)
		}
		sets := obj(res["photosets"])
		list, _ := sets["photoset"].([]any)
		for _, it := range list {
			a := obj(it)
			if strings.EqualFold(strings.TrimSpace(content(a["title"])), want) {
				ids = append(ids, asStr(a["id"]))
			}
		}
		if int64(page) >= asInt(sets["pages"]) || len(list) == 0 {
			return ids, nil
		}
	}
}

// AlbumPhotoIDs: gli id delle foto dell'album (photosets.getPhotos, tutte le
// pagine). Album non trovato (codice 1, es. svuotato e cancellato da Flickr):
// nessuna foto e nessun errore.
func (c *Client) AlbumPhotoIDs(ctx context.Context, albumID string) ([]string, error) {
	var ids []string
	for page := 1; ; page++ {
		res, err := c.call(ctx, "flickr.photosets.getPhotos", map[string]string{
			"photoset_id": albumID, "page": strconv.Itoa(page), "per_page": strconv.Itoa(perPage)}, false)
		var ae *APIError
		if errors.As(err, &ae) && ae.Code == flickrNotFound {
			return nil, nil
		}
		if err != nil {
			return nil, c.permanent(ctx, err)
		}
		set := obj(res["photoset"])
		list, _ := set["photo"].([]any)
		for _, it := range list {
			if id := asStr(obj(it)["id"]); id != "" {
				ids = append(ids, id)
			}
		}
		if int64(page) >= asInt(set["pages"]) || len(list) == 0 {
			return ids, nil
		}
	}
}
