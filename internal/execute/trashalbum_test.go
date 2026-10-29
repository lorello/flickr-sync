package execute

import (
	"context"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/flickr"
	"flickrsync/internal/store"
)

func count(list []string, prefix string) int {
	n := 0
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

// Two photos trashed in one action: the album is created once (primary =
// first trashed photo) and reused for the second; the id is stored.
func TestTrashAlbumCreatedOnceAndReused(t *testing.T) {
	v := setup(t)
	v.f.add(flickr.Snapshot{ID: "o", Title: base})
	v.f.add(flickr.Snapshot{ID: "c1", Title: base + "~1"})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2"})
	live := v.copyCase("o", "c")
	live.Copies[1] = []flickr.Snapshot{*v.f.photos["c1"]}
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	w := v.f.writes()
	if count(w, "CreateAlbum") != 1 || !has(w, "CreateAlbum "+flickr.TrashAlbumTitle+" o") {
		t.Fatalf("writes %v", w)
	}
	id := v.s.TrashAlbum()
	if id == "" || !has(w, "AddToAlbum "+id+"c1") {
		t.Fatalf("id %q writes %v", id, w)
	}
	for _, p := range []string{"o", "c1"} {
		if !has(allAlbumIDs(v.f.photos[p]), id) {
			t.Fatalf("%s not in trash album: %v", p, v.f.photos[p].Albums)
		}
	}
	ts := stepsOf(a, "add_to_trash_album")
	if len(ts) != 2 || !ts[0].Done || string(ts[0].After) != `{"album_id":"`+id+`"}` || ts[0].PhotoID != "o" {
		t.Fatalf("steps %+v", ts)
	}
	// trash step first, then the trash album
	var ops []string
	for _, st := range a.Steps {
		ops = append(ops, st.Op+":"+st.PhotoID)
	}
	j := strings.Join(ops, " ")
	if strings.Index(j, "trash:o") > strings.Index(j, "add_to_trash_album:o") {
		t.Fatalf("order %s", j)
	}
	// later run (new process): stored id reused, no create, no getList
	e2 := &Executor{F: v.f, S: v.s, Now: func() time.Time { return now }}
	v.f.calls = nil
	got, err := e2.trashAlbumID(context.Background())
	if err != nil || got != id || count(v.f.calls, "CreateAlbum") != 0 || count(v.f.calls, "FindAlbumByTitle") != 0 {
		t.Fatalf("got %q %v calls %v", got, err, v.f.calls)
	}
}

func TestTrashAlbumFoundByTitleOrRecreated(t *testing.T) {
	v := setup(t)
	v.f.sets = map[string]string{"T9": flickr.TrashAlbumTitle}
	if err := v.s.SetTrashAlbum("gone"); err != nil {
		t.Fatal(err)
	}
	id, err := v.e.trashAlbumID(context.Background())
	if err != nil || id != "T9" || v.s.TrashAlbum() != "T9" {
		t.Fatalf("%q %v stored %q", id, err, v.s.TrashAlbum())
	}
	e2 := &Executor{F: v.f, S: v.s, Now: func() time.Time { return now }}
	delete(v.f.sets, "T9") // album deleted on Flickr
	id, err = e2.trashAlbumID(context.Background())
	if err != nil || id != "" {
		t.Fatalf("want recreate signal, got %q %v", id, err)
	}
}

func TestUndoRemovesFromTrashAlbum(t *testing.T) {
	v := setup(t)
	v.f.sets = map[string]string{"T9": flickr.TrashAlbumTitle}
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Albums: []flickr.Album{{ID: "A", Title: "Mare"}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2"})
	live := v.copyCase("o", "c")
	a, err := v.e.Execute(context.Background(), caseFor(live), live)
	if err != nil {
		t.Fatal(err)
	}
	if !has(allAlbumIDs(v.f.photos["o"]), "T9") || count(v.f.writes(), "CreateAlbum") != 0 {
		t.Fatalf("o albums %v writes %v", v.f.photos["o"].Albums, v.f.writes())
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if got := allAlbumIDs(v.f.photos["o"]); len(got) != 1 || got[0] != "A" {
		t.Fatalf("o albums after undo %v", got)
	}
}

// A photo already in the trash album (stale) is not copied there via
// add_to_album, nor removed by remove_from_album.
func TestTrashAlbumNotCopiedNorRemoved(t *testing.T) {
	v := setup(t)
	v.f.sets = map[string]string{"T9": flickr.TrashAlbumTitle}
	v.f.add(flickr.Snapshot{ID: "o", Title: base, Albums: []flickr.Album{{ID: "T9", Title: flickr.TrashAlbumTitle}}})
	v.f.add(flickr.Snapshot{ID: "c", Title: base + "~2"})
	live := v.copyCase("o", "c")
	if _, err := v.e.Execute(context.Background(), caseFor(live), live); err != nil {
		t.Fatal(err)
	}
	w := strings.Join(v.f.writes(), "|")
	if strings.Contains(w, "AddToAlbum T9c") || strings.Contains(w, "RemoveFromAlbum") || strings.Contains(w, "AddToAlbum T9o") {
		t.Fatalf("writes %s", w)
	}
	isAuto := func(t string) bool { return false }
	kept := flickr.Snapshot{Albums: []flickr.Album{{ID: "T9", Title: flickr.TrashAlbumTitle}}}
	if got := albumRemovals(*v.f.photos["o"], kept, isAuto); len(got) != 0 {
		t.Fatalf("removals %+v", got)
	}
}

// albums-cleanup --yes also adds already-trashed photos to the trash album,
// in the same per-case action; undo takes them out again.
func TestAlbumsCleanupAddsToTrashAlbum(t *testing.T) {
	v := setup(t)
	cleanupFixture(t, v)
	v.f.sets = map[string]string{"T9": flickr.TrashAlbumTitle}
	res, err := v.e.AlbumsCleanup(context.Background(), false)
	if err != nil || len(res.TrashAdds) != 1 || res.TrashAdds[0].PhotoID != "o" || len(v.f.writes()) != 0 {
		t.Fatalf("dry %+v %v %v", res, err, v.f.writes())
	}
	res, err = v.e.AlbumsCleanup(context.Background(), true)
	if err != nil || len(res.Actions) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	a := res.Actions[0]
	if a.Kind != store.KindAlbumsCleanup || len(a.Steps) != 2 || a.Steps[1].Op != "add_to_trash_album" || !a.Steps[1].Done {
		t.Fatalf("action %+v", a)
	}
	if !has(allAlbumIDs(v.f.photos["o"]), "T9") {
		t.Fatalf("o albums %v", v.f.photos["o"].Albums)
	}
	if _, err := v.e.Undo(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	if has(allAlbumIDs(v.f.photos["o"]), "T9") || !has(allAlbumIDs(v.f.photos["o"]), "A") {
		t.Fatalf("o albums after undo %v", v.f.photos["o"].Albums)
	}
}
