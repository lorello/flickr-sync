package execute

import (
	"context"
	"testing"

	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

// albumsEnv: "Auto caricamento" (A1, foto p1 p2), "Auto Upload" (A2, foto p3),
// "Mare" (M, foto p1). p1 sta anche in Mare.
func albumsEnv(t *testing.T) *env {
	v := setup(t)
	v.f.sets = map[string]string{"A1": "Auto caricamento", "A2": "Auto Upload", "M": "Mare", "T": flickr.TrashAlbumTitle}
	v.f.add(flickr.Snapshot{ID: "p1", Albums: []flickr.Album{{ID: "A1", Title: "Auto caricamento"}, {ID: "M", Title: "Mare"}}})
	v.f.add(flickr.Snapshot{ID: "p2", Albums: []flickr.Album{{ID: "A1", Title: "Auto caricamento"}}})
	v.f.add(flickr.Snapshot{ID: "p3", Albums: []flickr.Album{{ID: "A2", Title: "Auto Upload"}}})
	v.f.add(flickr.Snapshot{ID: "p4", Albums: []flickr.Album{{ID: "T", Title: flickr.TrashAlbumTitle}}})
	return v
}

func TestEmptyAutoAlbumsDryRunWritesNothing(t *testing.T) {
	v := albumsEnv(t)
	res, err := v.e.EmptyAutoAlbums(context.Background(), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removals) != 3 || res.Remaining != 0 || res.Action.ID != "" {
		t.Fatalf("%+v", res)
	}
	if w := v.f.writes(); len(w) != 0 {
		t.Fatalf("writes %v", w)
	}
	if acts, _ := v.s.Actions(); len(acts) != 0 {
		t.Fatalf("actions %v", acts)
	}
}

func TestEmptyAutoAlbumsRemovesOnlyFromAutoAlbums(t *testing.T) {
	v := albumsEnv(t)
	res, err := v.e.EmptyAutoAlbums(context.Background(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	a := res.Action
	if a.ID == "" || a.Status != "done" || a.Kind != store.KindAutoAlbums || a.CaseID != autoAlbumsCaseID {
		t.Fatalf("action %+v", a)
	}
	if st := stepsOf(a, "remove_from_album"); len(st) != 3 || !st[0].Done || !st[2].Done {
		t.Fatalf("steps %+v", a.Steps)
	}
	// p1 resta in Mare, il cestino non si tocca
	if al := v.f.photos["p1"].Albums; len(al) != 1 || al[0].ID != "M" {
		t.Fatalf("p1 %v", al)
	}
	if len(v.f.photos["p2"].Albums) != 0 || len(v.f.photos["p3"].Albums) != 0 || len(v.f.photos["p4"].Albums) != 1 {
		t.Fatalf("albums p2 %v p3 %v p4 %v", v.f.photos["p2"].Albums, v.f.photos["p3"].Albums, v.f.photos["p4"].Albums)
	}
	if len(v.r.got) != 1 {
		t.Fatalf("report %v", v.r.got)
	}
	// secondo giro: niente da fare, nessuna azione nuova
	res, err = v.e.EmptyAutoAlbums(context.Background(), true, 0)
	if err != nil || len(res.Removals) != 0 || res.Action.ID != "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestEmptyAutoAlbumsLimit(t *testing.T) {
	v := albumsEnv(t)
	res, err := v.e.EmptyAutoAlbums(context.Background(), true, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removals) != 2 || res.Remaining != 1 || len(stepsOf(res.Action, "remove_from_album")) != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestEmptyAutoAlbumsUndoPutsBack(t *testing.T) {
	v := albumsEnv(t)
	res, err := v.e.EmptyAutoAlbums(context.Background(), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	u, err := v.e.Undo(context.Background(), res.Action.ID)
	if err != nil || u.Status != "undone" {
		t.Fatalf("%+v %v", u, err)
	}
	if !has(allAlbumIDs(v.f.photos["p1"]), "A1") || !has(allAlbumIDs(v.f.photos["p3"]), "A2") {
		t.Fatalf("p1 %v p3 %v", v.f.photos["p1"].Albums, v.f.photos["p3"].Albums)
	}
	if cs, _ := v.s.Cases(); len(cs) != 0 {
		t.Fatalf("cases %v", cs)
	}
}

func TestEmptyAutoAlbumsStopsAtFirstError(t *testing.T) {
	v := albumsEnv(t)
	v.f.failNth = map[string]int{"RemoveFromAlbum": 2}
	res, err := v.e.EmptyAutoAlbums(context.Background(), true, 0)
	if err == nil || res.Action.Status != "partial" || len(res.Action.Steps) != 2 {
		t.Fatalf("%+v %v", res.Action, err)
	}
}
