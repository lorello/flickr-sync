package decide

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"flickrsync/internal/flickr"
	"flickrsync/internal/local"
)

var now = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

func snap(id string, st flickr.Stats) flickr.Snapshot {
	return flickr.Snapshot{ID: id, Title: "T", Stats: st}
}

func copyEv() local.Event { return local.Event{Kind: local.CopyAppeared} }

func TestDecideRows(t *testing.T) {
	zero := flickr.Stats{}
	cases := []struct {
		name string
		c    Case
		want Decision
	}{
		{"row1", Case{Event: copyEv(), Now: now,
			Originals: []flickr.Snapshot{snap("o", zero)},
			Copies:    map[int][]flickr.Snapshot{2: {snap("c", zero)}}},
			Decision{Kind: KeepCopyTrashOriginal, Row: 1, Keep: []string{"c"}, Trash: []string{"o"}, CopyMetaFrom: "o"}},
		{"row2", Case{Event: copyEv(), Now: now,
			Originals: []flickr.Snapshot{snap("o", zero)},
			Copies:    map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{Views: 5})}}},
			Decision{Kind: KeepCopyTrashOriginal, Row: 2, Keep: []string{"c"}, Trash: []string{"o"}, CopyMetaFrom: "o"}},
		{"row3", Case{Event: copyEv(), Now: now,
			Originals: []flickr.Snapshot{snap("o", flickr.Stats{Faves: 1})},
			Copies:    map[int][]flickr.Snapshot{2: {snap("c", zero)}}},
			Decision{Kind: ReplaceOriginalTrashCopy, Row: 3, Keep: []string{"o"}, ReplaceTarget: "o", Trash: []string{"c"}}},
		{"row4", Case{Event: copyEv(), Now: now,
			Originals: []flickr.Snapshot{snap("o", flickr.Stats{Comments: 1})},
			Copies:    map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{Views: 2})}}},
			Decision{Kind: Ask, Row: 4}},
		{"row5", Case{Event: copyEv(), Now: now, LocalCopyMTime: now.Add(-25 * time.Hour),
			Originals: []flickr.Snapshot{snap("o", flickr.Stats{Views: 9})}},
			Decision{Kind: ReplaceOriginal, Row: 5, ReplaceTarget: "o"}},
		{"row6", Case{Event: copyEv(), Now: now,
			Copies: map[int][]flickr.Snapshot{2: {snap("c", zero)}}},
			Decision{Kind: Nothing, Row: 6}},
		{"row7", Case{Event: local.Event{Kind: local.Rewritten}, Now: now,
			Originals: []flickr.Snapshot{snap("o", flickr.Stats{Views: 9})}},
			Decision{Kind: ReplaceOriginal, Row: 7, ReplaceTarget: "o"}},
		{"rewritten-none", Case{Event: local.Event{Kind: local.Rewritten}, Now: now},
			Decision{Kind: Nothing}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.c)
			got.Reason = ""
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestDecideReasonNotEmpty(t *testing.T) {
	if Decide(Case{Event: copyEv(), Now: now,
		Copies: map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{})}}}).Reason == "" {
		t.Fatal("empty reason")
	}
}

func TestDecideGracePeriod(t *testing.T) {
	c := Case{Event: copyEv(), Now: now, LocalCopyMTime: now.Add(-23 * time.Hour),
		Originals: []flickr.Snapshot{snap("o", flickr.Stats{Views: 9})}}
	if d := Decide(c); d.Kind != Wait {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideAmbiguousOriginal(t *testing.T) {
	c := Case{Event: copyEv(), Now: now,
		Originals: []flickr.Snapshot{snap("o1", flickr.Stats{}), snap("o2", flickr.Stats{})},
		Copies:    map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{})}}}
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("got %+v", d)
	}
	c = Case{Event: local.Event{Kind: local.Rewritten}, Now: now,
		Originals: []flickr.Snapshot{snap("o1", flickr.Stats{}), snap("o2", flickr.Stats{})}}
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("rewritten: got %+v", d)
	}
}

func TestDecideAmbiguousCopy(t *testing.T) {
	c := Case{Event: copyEv(), Now: now,
		Originals: []flickr.Snapshot{snap("o", flickr.Stats{})},
		Copies:    map[int][]flickr.Snapshot{2: {snap("c1", flickr.Stats{}), snap("c2", flickr.Stats{})}}}
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideHighestCopyWins(t *testing.T) {
	z := flickr.Stats{}
	c := Case{Event: copyEv(), Now: now,
		Originals: []flickr.Snapshot{snap("o", z)},
		Copies:    map[int][]flickr.Snapshot{2: {snap("c2", z)}, 3: {snap("c3", z)}}}
	d := Decide(c)
	if d.Kind != KeepCopyTrashOriginal || !reflect.DeepEqual(d.Keep, []string{"c3"}) ||
		!reflect.DeepEqual(d.Trash, []string{"o", "c2"}) {
		t.Fatalf("got %+v", d)
	}
	c.Copies[2] = []flickr.Snapshot{snap("c2", flickr.Stats{Views: 1})}
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("lower copy with stats: got %+v", d)
	}
}

func TestDecideGuardHiddenCopy(t *testing.T) {
	o := snap("o", flickr.Stats{})
	o.Privacy = flickr.Privacy{Public: true}
	cp := snap("c", flickr.Stats{})
	cp.Tags = []flickr.Tag{{Raw: "Guard:Hidden"}}
	c := Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{o},
		Copies: map[int][]flickr.Snapshot{2: {cp}}}
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("got %+v", d)
	}
	// copy equally public: no conflict
	cp.Privacy = flickr.Privacy{Public: true}
	c.Copies[2] = []flickr.Snapshot{cp}
	if d := Decide(c); d.Kind != KeepCopyTrashOriginal {
		t.Fatalf("got %+v", d)
	}
}

func guarded(id, tag string, p flickr.Privacy) flickr.Snapshot {
	x := snap(id, flickr.Stats{})
	x.Privacy = p
	x.Tags = []flickr.Tag{{Raw: tag}}
	return x
}

func TestDecideGuardAllRows(t *testing.T) {
	pub := flickr.Privacy{Public: true}
	fr, fa := flickr.Privacy{Friend: true}, flickr.Privacy{Family: true}
	// row 3: orig with stats, public; guarded private copy
	o := snap("o", flickr.Stats{Faves: 1})
	o.Privacy = pub
	d := Decide(Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{o},
		Copies: map[int][]flickr.Snapshot{2: {guarded("c", "guard:hidden", flickr.Privacy{})}}})
	if d.Kind != Ask || d.Row != 3 {
		t.Fatalf("row3: %+v", d)
	}
	// friend vs family, guard:review
	o = snap("o", flickr.Stats{})
	o.Privacy = fr
	d = Decide(Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{o},
		Copies: map[int][]flickr.Snapshot{2: {guarded("c", "guard:review", fa)}}})
	if d.Kind != Ask || d.Row != 1 {
		t.Fatalf("friend/family: %+v", d)
	}
	// equal privacy, row 3: no Ask
	o = snap("o", flickr.Stats{Faves: 1})
	d = Decide(Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{o},
		Copies: map[int][]flickr.Snapshot{2: {guarded("c", "guard:hidden", flickr.Privacy{})}}})
	if d.Kind != ReplaceOriginalTrashCopy {
		t.Fatalf("equal: %+v", d)
	}
}

func TestDecideLocalCopyNewerThanFlickr(t *testing.T) {
	ev := local.Event{Kind: local.CopyAppeared}
	ev.File.Name.Copy = 3
	mk := func(mt time.Time) Case {
		return Case{Event: ev, Now: now, LocalCopyMTime: mt,
			Originals: []flickr.Snapshot{snap("o", flickr.Stats{})},
			Copies:    map[int][]flickr.Snapshot{2: {snap("c2", flickr.Stats{})}}}
	}
	if d := Decide(mk(now.Add(-time.Hour))); d.Kind != Wait {
		t.Fatalf("1h: %+v", d)
	}
	if d := Decide(mk(now.Add(-25 * time.Hour))); d.Kind != Ask || d.Row != 0 {
		t.Fatalf("25h: %+v", d)
	}
	ev.File.Name.Copy = 2
	c := Case{Event: ev, Now: now, LocalCopyMTime: now.Add(-25 * time.Hour),
		Originals: []flickr.Snapshot{snap("o", flickr.Stats{})}}
	if d := Decide(c); d.Kind != ReplaceOriginal || d.Row != 5 {
		t.Fatalf("no copy: %+v", d)
	}
}

func TestDecideZeroMTimeWaits(t *testing.T) {
	c := Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{snap("o", flickr.Stats{})}}
	if d := Decide(c); d.Kind != Wait {
		t.Fatalf("%+v", d)
	}
}

func TestDecideIgnoresTrashed(t *testing.T) {
	o := snap("o", flickr.Stats{})
	o.Owner = "me"
	o.Tags = []flickr.Tag{{Raw: "FlickrSync:trash=2026-10-01", Author: "me"}}
	d := Decide(Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{o},
		Copies: map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{})}}})
	if d.Kind != Nothing || d.Row != 6 {
		t.Fatalf("%+v", d)
	}
}

func TestDecideBoundaryAndRow3Lower(t *testing.T) {
	c := Case{Event: copyEv(), Now: now, LocalCopyMTime: now.Add(-24 * time.Hour),
		Originals: []flickr.Snapshot{snap("o", flickr.Stats{Views: 1})}}
	if d := Decide(c); d.Kind != ReplaceOriginal {
		t.Fatalf("24h: %+v", d)
	}
	c = Case{Event: copyEv(), Now: now,
		Originals: []flickr.Snapshot{snap("o", flickr.Stats{Faves: 1})},
		Copies:    map[int][]flickr.Snapshot{2: {snap("c2", flickr.Stats{})}, 3: {snap("c3", flickr.Stats{})}}}
	d := Decide(c)
	if d.Kind != ReplaceOriginalTrashCopy || !reflect.DeepEqual(d.Trash, []string{"c3", "c2"}) {
		t.Fatalf("row3: %+v", d)
	}
}

func TestDecideTrashTagTrust(t *testing.T) {
	mk := func(o flickr.Snapshot) Decision {
		return Decide(Case{Event: copyEv(), Now: now, Originals: []flickr.Snapshot{o},
			Copies: map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{})}}})
	}
	o := snap("o", flickr.Stats{})
	o.Owner = "me"
	o.Tags = []flickr.Tag{{Raw: "flickrsync:trash=2026-10-01", Author: "other"}}
	if d := mk(o); d.Kind != KeepCopyTrashOriginal {
		t.Fatalf("foreign author: %+v", d)
	}
	o.Tags = []flickr.Tag{{Raw: "flickrsync:trashed", Author: "me"}}
	if d := mk(o); d.Kind != KeepCopyTrashOriginal {
		t.Fatalf("no '=': %+v", d)
	}
	o.Tags = []flickr.Tag{{Raw: "flickrsync:trash=2026-10-01", Author: "me"}, {Raw: "guard:hidden", Author: "me"}}
	if d := mk(o); d.Kind != Ask || d.Row != 0 {
		t.Fatalf("trashed+guard: %+v", d)
	}
}

// Decisione utente 2026-10-29: persone e album automatici non sono statistiche.
func TestDecidePeopleAndAutoAlbumAreNotStats(t *testing.T) {
	st := flickr.Stats{People: 1} // Albums conta solo quelli non automatici: 0
	c := Case{Event: copyEv(), Now: now,
		Originals: []flickr.Snapshot{snap("o", st)},
		Copies:    map[int][]flickr.Snapshot{2: {snap("c", st)}}}
	if d := Decide(c); d.Kind != KeepCopyTrashOriginal || d.Row != 1 {
		t.Fatalf("got %+v", d)
	}
}

// Stesso titolo (modifica "Salva" in Google Foto ricaricata come foto nuova):
// DupCopyID, calcolato dal CLI via md5, dice quale foto e' la copia.
func dupCase(oStats, cStats flickr.Stats, dupID string) Case {
	o, c := snap("old", oStats), snap("new", cStats)
	return Case{Event: local.Event{Kind: local.Rewritten}, Now: now,
		Originals: []flickr.Snapshot{o, c}, DupCopyID: dupID}
}

func TestDecideSameTitleDupBothZero(t *testing.T) {
	d := Decide(dupCase(flickr.Stats{}, flickr.Stats{}, "new"))
	if d.Kind != KeepCopyTrashOriginal || d.Row != 1 || !reflect.DeepEqual(d.Keep, []string{"new"}) ||
		!reflect.DeepEqual(d.Trash, []string{"old"}) || d.CopyMetaFrom != "old" {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideSameTitleDupOriginalWithStats(t *testing.T) {
	d := Decide(dupCase(flickr.Stats{Views: 3}, flickr.Stats{}, "new"))
	if d.Kind != ReplaceOriginalTrashCopy || d.Row != 3 || d.ReplaceTarget != "old" ||
		!reflect.DeepEqual(d.Keep, []string{"old"}) || !reflect.DeepEqual(d.Trash, []string{"new"}) {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideSameTitleDupBothStatsAsk(t *testing.T) {
	d := Decide(dupCase(flickr.Stats{Views: 3}, flickr.Stats{Faves: 1}, "new"))
	if d.Kind != Ask || d.Row != 4 {
		t.Fatalf("got %+v", d)
	}
}

func TestDecideSameTitleDupNoMatchAsk(t *testing.T) {
	c := dupCase(flickr.Stats{}, flickr.Stats{}, "")
	c.DupCheck = "md5: nessuna foto uguale al file locale"
	d := Decide(c)
	if d.Kind != Ask || !strings.Contains(d.Reason, "titolo ambiguo") || !strings.Contains(d.Reason, "md5: nessuna") {
		t.Fatalf("got %+v", d)
	}
	// DupCopyID estraneo: ambiguo
	if d := Decide(dupCase(flickr.Stats{}, flickr.Stats{}, "zzz")); d.Kind != Ask {
		t.Fatalf("id estraneo: %+v", d)
	}
	// 3 candidati: ambiguo anche con DupCopyID
	c = dupCase(flickr.Stats{}, flickr.Stats{}, "new")
	c.Originals = append(c.Originals, snap("third", flickr.Stats{}))
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("3 candidati: %+v", d)
	}
	// copie ~N su Flickr: ambiguo
	c = dupCase(flickr.Stats{}, flickr.Stats{}, "new")
	c.Copies = map[int][]flickr.Snapshot{2: {snap("c2", flickr.Stats{})}}
	if d := Decide(c); d.Kind != Ask {
		t.Fatalf("con copie ~N: %+v", d)
	}
}

func TestDupCandidates(t *testing.T) {
	c := dupCase(flickr.Stats{}, flickr.Stats{}, "")
	if got, note := DupCandidates(c); len(got) != 2 || note != "" {
		t.Fatalf("2 originali: %v %q", got, note)
	}
	c.Originals = c.Originals[:1]
	if got, note := DupCandidates(c); got != nil || note != "" {
		t.Fatalf("1 originale: %v %q", got, note)
	}
	c = dupCase(flickr.Stats{}, flickr.Stats{}, "")
	c.Originals = append(c.Originals, snap("third", flickr.Stats{}))
	if got, note := DupCandidates(c); got != nil || note == "" {
		t.Fatalf("3 originali: %v %q", got, note)
	}
	c = dupCase(flickr.Stats{}, flickr.Stats{}, "")
	c.Event = local.Event{Kind: local.CopyAppeared, File: local.File{Name: local.Name{Copy: 2}}}
	if got, note := DupCandidates(c); got != nil || note == "" {
		t.Fatalf("evento ~N: %v %q", got, note)
	}
}

// Decisione utente 2026-10-29 (palestra): gli album non contano, si copiano.
func TestDecideAlbumIsNotStats(t *testing.T) {
	c := Case{Event: copyEv(), Now: now,
		Originals: []flickr.Snapshot{snap("o", flickr.Stats{Albums: 2})},
		Copies:    map[int][]flickr.Snapshot{2: {snap("c", flickr.Stats{})}}}
	if d := Decide(c); d.Kind != KeepCopyTrashOriginal || d.Row != 1 {
		t.Fatalf("got %+v", d)
	}
}
