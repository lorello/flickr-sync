package decide

import (
	"reflect"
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
