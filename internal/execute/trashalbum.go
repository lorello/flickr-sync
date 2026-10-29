package execute

import (
	"context"
	"encoding/json"
	"strings"

	"flickrsync/internal/flickr"
)

// trashAlbumVal e' il Before/After del passo add_to_trash_album.
type trashAlbumVal struct {
	AlbumID string `json:"album_id"`
}

// autoOrTrash: album automatici e album cestino non si copiano ne' si
// tolgono con gli altri (il client li tratta gia' cosi'; qui vale anche con
// un Flickr che non conosce il cestino).
func autoOrTrash(isAuto func(string) bool) func(string) bool {
	return func(t string) bool {
		return isAuto(t) || strings.EqualFold(strings.TrimSpace(t), flickr.TrashAlbumTitle)
	}
}

func inTrashAlbum(s flickr.Snapshot, id string) bool {
	for _, a := range s.Albums {
		if (id != "" && a.ID == id) || strings.EqualFold(strings.TrimSpace(a.Title), flickr.TrashAlbumTitle) {
			return true
		}
	}
	return false
}

// trashAlbumID: l'id dell'album cestino esistente, "" se va creato. Prima
// l'id salvato (verificato con photosets.getInfo), poi la ricerca per titolo
// fra gli album dell'utente (niente doppioni); l'id trovato si salva.
func (e *Executor) trashAlbumID(ctx context.Context) (string, error) {
	if e.trashAlbum != "" {
		return e.trashAlbum, nil
	}
	if id := e.S.TrashAlbum(); id != "" {
		ok, err := e.F.AlbumExists(ctx, id)
		if err != nil {
			return "", err
		}
		if ok {
			e.trashAlbum = id
			return id, nil
		}
	}
	id, err := e.F.FindAlbumByTitle(ctx, flickr.TrashAlbumTitle)
	if err != nil || id == "" {
		return "", err
	}
	if err := e.S.SetTrashAlbum(id); err != nil {
		return "", err
	}
	e.trashAlbum = id
	return id, nil
}

// toTrashAlbum mette la foto cestinata s nell'album cestino (passo
// add_to_trash_album). Se l'album non c'e' lo crea con s come copertina (la
// creazione non si annulla: l'album resta, magari vuoto); il passo viene
// registrato prima con album_id vuoto e poi aggiornato con l'id creato.
func (r *run) toTrashAlbum(s flickr.Snapshot) error {
	ctx, F := r.ctx, r.e.F
	id, err := r.e.trashAlbumID(ctx)
	if err != nil {
		return err
	}
	if inTrashAlbum(s, id) {
		return nil
	}
	if id != "" {
		v := trashAlbumVal{id}
		return r.step("add_to_trash_album", s.ID, v, v, func() error { return F.AddToAlbum(ctx, id, s.ID) })
	}
	var created string
	err = r.step("add_to_trash_album", s.ID, trashAlbumVal{}, trashAlbumVal{}, func() error {
		var cerr error
		created, cerr = F.CreateAlbum(ctx, flickr.TrashAlbumTitle, s.ID)
		if cerr != nil {
			return cerr
		}
		r.e.trashAlbum = created
		return r.e.S.SetTrashAlbum(created)
	})
	if created != "" {
		b, _ := json.Marshal(trashAlbumVal{created})
		last := &r.a.Steps[len(r.a.Steps)-1]
		last.Before, last.After = b, b
		if aerr := r.e.S.AppendAction(r.a); aerr != nil && err == nil {
			err = aerr
		}
	}
	return err
}
