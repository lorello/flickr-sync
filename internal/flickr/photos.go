package flickr

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	mysqlTime  = "2006-01-02 15:04:05"
	takenSlack = 36 * time.Hour
	// errNoGeo: photos.geo.getLocation "photo has no location information".
	errNoGeo = 2
)

// Privacy e' la visibilita' di una foto.
type Privacy struct{ Public, Friend, Family bool }

// Stats raccoglie le interazioni che rendono una foto "non sostituibile alla cieca".
// Albums conta solo gli album NON automatici; People e Albums sono solo
// informativi (non entrano in Any).
type Stats struct{ Views, Faves, Comments, Notes, People, Albums, Groups int }

// Any dice se c'e' almeno una statistica non zero. Persone e album (anche non
// automatici) non contano: li imposta il proprietario o l'app, e gli album si
// copiano sulla foto che resta (decisioni utente 2026-10-29). Purge rifiuta
// comunque una foto ancora in un album non automatico.
func (s Stats) Any() bool {
	return s.Views > 0 || s.Faves > 0 || s.Comments > 0 || s.Notes > 0 || s.Groups > 0
}

// Album e' un album (photoset) che contiene la foto.
type Album struct{ ID, Title string }

// DefaultAutoAlbums sono i titoli degli album riempiti in automatico dall'app.
var DefaultAutoAlbums = []string{"Auto caricamento", "Auto Upload"}

// AutoAlbumsEnv e' la variabile con l'elenco (separato da virgole) che
// sostituisce DefaultAutoAlbums.
const AutoAlbumsEnv = "FLICKRSYNC_AUTO_ALBUMS"

// ParseAutoAlbums spezza un elenco separato da virgole, scartando i vuoti.
func ParseAutoAlbums(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// IsAutoAlbum dice se il titolo e' di un album automatico (senza maiuscole/spazi).
func (c *Client) IsAutoAlbum(title string) bool {
	list := c.autoAlbums
	if list == nil {
		list = DefaultAutoAlbums
	}
	t := strings.TrimSpace(title)
	if strings.EqualFold(t, TrashAlbumTitle) {
		return true // il cestino di flickr-sync conta sempre come automatico
	}
	for _, a := range list {
		if strings.EqualFold(t, strings.TrimSpace(a)) {
			return true
		}
	}
	return false
}

// Tag e' un tag con l'id che serve per rimuoverlo.
type Tag struct {
	ID, Raw    string
	Author     string // nsid di chi ha aggiunto il tag
	MachineTag bool
}

// Geo e' la posizione (stringhe, come restituite da Flickr).
type Geo struct {
	Lat, Lon string
	Accuracy int
}

// Photo e' la vista minima di un risultato di ricerca.
type Photo struct {
	ID, Title string
	Uploaded  time.Time
}

// Snapshot e' lo stato completo di una foto Flickr.
type Snapshot struct {
	ID, Title, Description string
	Server, Secret         string // per l'URL della miniatura (ThumbURL)
	Owner                  string // nsid del proprietario
	Tags                   []Tag
	Privacy                Privacy
	Taken                  time.Time
	TakenGranularity       string
	Geo                    *Geo
	People                 []string // nsid
	Albums                 []Album  // tutti, automatici inclusi
	Stats                  Stats
	Uploaded, LastUpdate   time.Time
	OriginalURL            string
	OriginalFormat         string
	// PermComment/PermAddMeta: permessi di commento e di aggiunta metadati
	// (getInfo "permissions"), da ripassare invariati a ogni setPerms.
	// -1 = sconosciuti (la risposta non li riporta).
	PermComment, PermAddMeta int
	// Partial: snapshot minimo costruito dai soli risultati di ricerca (id,
	// titolo, data di caricamento): statistiche, privacy e tag non letti.
	Partial bool `json:",omitempty"`
}

// FindByTitle cerca le foto dell'utente scattate entro 36h da taken e ritorna
// TUTTE quelle con titolo esattamente uguale (anche piu' d'una: il chiamante
// non deve sceglierne una a caso).
func (c *Client) FindByTitle(ctx context.Context, title string, taken time.Time) ([]Photo, error) {
	var out []Photo
	err := c.searchWindow(ctx, taken, func(p Photo) {
		if p.Title == title {
			out = append(out, p)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// FindByBase fa una sola ricerca (paginata, finestra di 36h su taken) e
// raggruppa i risultati: titolo == base -> originals; titolo == base+"~N"
// (N intero >= 1, forma canonica senza zeri iniziali) -> copies[N].
// Come FindByTitle ritorna tutte le foto con lo stesso titolo.
func (c *Client) FindByBase(ctx context.Context, base string, taken time.Time) ([]Photo, map[int][]Photo, error) {
	var originals []Photo
	copies := map[int][]Photo{}
	err := c.searchWindow(ctx, taken, func(p Photo) {
		if p.Title == base {
			originals = append(originals, p)
			return
		}
		if n := copyNumber(p.Title, base); n > 0 {
			copies[n] = append(copies[n], p)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	return originals, copies, nil
}

// copyNumber ritorna N se title == base+"~N" con N >= 1 canonico, altrimenti 0.
func copyNumber(title, base string) int {
	if !strings.HasPrefix(title, base+"~") {
		return 0
	}
	rest := title[len(base)+1:]
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 || strconv.Itoa(n) != rest {
		return 0
	}
	return n
}

// searchWindow chiama photos.search su tutte le pagine della finestra di
// scatto taken±36h e passa ogni risultato a fn.
func (c *Client) searchWindow(ctx context.Context, taken time.Time, fn func(Photo)) error {
	for page := 1; ; page++ {
		res, err := c.call(ctx, "flickr.photos.search", map[string]string{
			"user_id":        "me",
			"min_taken_date": taken.Add(-takenSlack).Format(mysqlTime),
			"max_taken_date": taken.Add(takenSlack).Format(mysqlTime),
			"extras":         "date_upload",
			"per_page":       strconv.Itoa(perPage),
			"page":           strconv.Itoa(page),
		}, false)
		if err != nil {
			return c.permanent(ctx, err)
		}
		photos := obj(res["photos"])
		raw, isList := photos["photo"].([]any)
		if !isList {
			return errors.New("flickr: search response lacks photos.photo")
		}
		for _, it := range raw {
			p := obj(it)
			fn(Photo{ID: asStr(p["id"]), Title: asStr(p["title"]), Uploaded: unixOrZero(p["dateupload"])})
		}
		if int64(page) >= asInt(photos["pages"]) {
			return nil
		}
	}
}

// Snapshot legge lo stato completo di una foto (info, preferiti, album,
// gruppi, persone, geo).
func (c *Client) Snapshot(ctx context.Context, id string) (Snapshot, error) {
	s, err := c.snapshot(ctx, id)
	return s, c.permanent(ctx, err)
}

func (c *Client) snapshot(ctx context.Context, id string) (Snapshot, error) {
	res, err := c.call(ctx, "flickr.photos.getInfo", map[string]string{"photo_id": id}, false)
	if err != nil {
		return Snapshot{}, err
	}
	info := obj(res["photo"])
	if info == nil {
		return Snapshot{}, errors.New("flickr: getInfo response lacks photo")
	}
	vis := obj(info["visibility"])
	if vis == nil {
		return Snapshot{}, fmt.Errorf("flickr: photo %s: visibility missing in getInfo", id)
	}
	dates := obj(info["dates"])
	s := Snapshot{
		ID:               id,
		Owner:            asStr(obj(info["owner"])["nsid"]),
		Title:            content(info["title"]),
		Description:      content(info["description"]),
		Privacy:          Privacy{asInt(vis["ispublic"]) == 1, asInt(vis["isfriend"]) == 1, asInt(vis["isfamily"]) == 1},
		TakenGranularity: asStr(dates["takengranularity"]),
		Uploaded:         unixOrZero(dates["posted"]),
		LastUpdate:       unixOrZero(dates["lastupdate"]),
		OriginalFormat:   asStr(info["originalformat"]),
		Server:           asStr(info["server"]),
		Secret:           asStr(info["secret"]),
		PermComment:      -1,
		PermAddMeta:      -1,
	}
	if perms := obj(info["permissions"]); perms != nil {
		if v, ok := perms["permcomment"]; ok && asStr(v) != "" {
			s.PermComment = int(asInt(v))
		}
		if v, ok := perms["permaddmeta"]; ok && asStr(v) != "" {
			s.PermAddMeta = int(asInt(v))
		}
	}
	if t, err := time.Parse(mysqlTime, asStr(dates["taken"])); err == nil {
		s.Taken = t
	}
	tags, _ := obj(info["tags"])["tag"].([]any)
	for _, it := range tags {
		t := obj(it)
		raw := asStr(t["raw"])
		if raw == "" {
			raw = asStr(t["_content"])
		}
		s.Tags = append(s.Tags, Tag{ID: asStr(t["id"]), Raw: raw, Author: asStr(t["author"]), MachineTag: asInt(t["machine_tag"]) == 1})
	}
	notes, _ := obj(info["notes"])["note"].([]any)
	s.Stats.Views = int(asInt(info["views"]))
	s.Stats.Comments = int(asInt(content(info["comments"])))
	s.Stats.Notes = len(notes)

	fav, err := c.call(ctx, "flickr.photos.getFavorites", map[string]string{"photo_id": id, "per_page": "1"}, false)
	if err != nil {
		return Snapshot{}, err
	}
	s.Stats.Faves = int(asInt(obj(fav["photo"])["total"]))

	ctxs, err := c.call(ctx, "flickr.photos.getAllContexts", map[string]string{"photo_id": id}, false)
	if err != nil {
		return Snapshot{}, err
	}
	sets, _ := ctxs["set"].([]any)
	pools, _ := ctxs["pool"].([]any)
	s.Stats.Groups = len(pools)
	for _, it := range sets {
		a := obj(it)
		al := Album{ID: asStr(a["id"]), Title: content(a["title"])}
		s.Albums = append(s.Albums, al)
		if !c.IsAutoAlbum(al.Title) {
			s.Stats.Albums++
		}
	}

	ppl, err := c.call(ctx, "flickr.photos.people.getList", map[string]string{"photo_id": id}, false)
	if err != nil {
		return Snapshot{}, err
	}
	persons, _ := obj(ppl["people"])["person"].([]any)
	for _, it := range persons {
		if n := asStr(obj(it)["nsid"]); n != "" {
			s.People = append(s.People, n)
		}
	}
	s.Stats.People = len(s.People)
	if s.Stats.People == 0 && asInt(obj(info["people"])["haspeople"]) == 1 {
		s.Stats.People = 1 // flag set but list not visible to us (display only)
	}

	geo, err := c.call(ctx, "flickr.photos.geo.getLocation", map[string]string{"photo_id": id}, false)
	var ae *APIError
	switch {
	case errors.As(err, &ae) && ae.Code == errNoGeo:
		// nessun geo
	case err != nil:
		return Snapshot{}, err
	default:
		if loc := obj(obj(geo["photo"])["location"]); loc != nil {
			s.Geo = &Geo{Lat: asStr(loc["latitude"]), Lon: asStr(loc["longitude"]), Accuracy: int(asInt(loc["accuracy"]))}
		}
	}
	return s, nil
}

// DownloadOriginal scarica il file originale (label "Original" di getSizes).
func (c *Client) DownloadOriginal(ctx context.Context, s Snapshot) ([]byte, error) {
	b, err := c.downloadOriginal(ctx, s)
	return b, c.permanent(ctx, err)
}

func (c *Client) downloadOriginal(ctx context.Context, s Snapshot) ([]byte, error) {
	src := s.OriginalURL
	if src == "" {
		res, err := c.call(ctx, "flickr.photos.getSizes", map[string]string{"photo_id": s.ID}, false)
		if err != nil {
			return nil, err
		}
		sizes, _ := obj(res["sizes"])["size"].([]any)
		for _, it := range sizes {
			sz := obj(it)
			if asStr(sz["label"]) == "Original" {
				src = asStr(sz["source"])
			}
		}
	}
	if src == "" {
		return nil, fmt.Errorf("photo %s: original size not available", s.ID)
	}
	return c.fetch(ctx, src)
}

// CheckPerms ritorna i permessi del token OAuth ("read", "write", "delete").
func (c *Client) CheckPerms(ctx context.Context) (string, error) {
	res, err := c.call(ctx, "flickr.auth.oauth.checkToken", nil, false)
	if err != nil {
		return "", err
	}
	perms := content(obj(res["oauth"])["perms"])
	if perms == "" {
		return "", errors.New("flickr: checkToken response lacks perms")
	}
	return perms, nil
}

// ThumbURL: miniatura quadrata 150px della foto ("" se mancano server o
// secret). Per le foto private l'URL contiene il secret: non pubblicarlo.
func (s Snapshot) ThumbURL() string {
	if s.Server == "" || s.Secret == "" {
		return ""
	}
	return "https://live.staticflickr.com/" + s.Server + "/" + s.ID + "_" + s.Secret + "_q.jpg"
}

// ThumbURL legge solo getInfo (una chiamata, non lo Snapshot completo) e
// restituisce l'URL della miniatura quadrata ("" se mancano server o secret).
func (c *Client) ThumbURL(ctx context.Context, id string) (string, error) {
	res, err := c.call(ctx, "flickr.photos.getInfo", map[string]string{"photo_id": id}, false)
	if err != nil {
		return "", c.permanent(ctx, err)
	}
	info := obj(res["photo"])
	if info == nil {
		return "", errors.New("flickr: getInfo response lacks photo")
	}
	return Snapshot{ID: id, Server: asStr(info["server"]), Secret: asStr(info["secret"])}.ThumbURL(), nil
}
