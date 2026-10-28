// Package decide contiene la tabella decisionale pura: per una foto
// modificata in locale decide cosa fare su Flickr. Nessuna rete, nessun orologio.
package decide

import (
	"sort"
	"strings"
	"time"

	"flickrsync/internal/flickr"
	"flickrsync/internal/local"
)

// GracePeriod e' l'attesa per una copia ~N non ancora caricata da Flickr.
const GracePeriod = 24 * time.Hour

type Kind int

const (
	Nothing Kind = iota
	Wait
	ReplaceOriginal
	KeepCopyTrashOriginal
	ReplaceOriginalTrashCopy
	Ask
)

// Case e' l'input: tutto cio' che serve e' qui dentro, compreso Now.
type Case struct {
	Event local.Event
	// Le foto con un tag "flickrsync:trash=..." aggiunto dal proprietario
	// (Tag.Author == Snapshot.Owner) sono gia' cestinate: Decide le ignora.
	// Se una foto cestinata ha anche un tag guard, il caso va in Ask.
	Originals      []flickr.Snapshot         // titolo == Base
	Copies         map[int][]flickr.Snapshot // per numero ~N
	LocalCopyMTime time.Time
	Now            time.Time
}

type Decision struct {
	Kind          Kind
	Row           int // riga 1..7 della tabella spec, 0 se n/a
	Reason        string
	Keep, Trash   []string // photo id
	ReplaceTarget string
	CopyMetaFrom  string
}

func ask(row int, reason string) Decision { return Decision{Kind: Ask, Row: row, Reason: reason} }

// Decide applica la tabella decisionale della spec.
func Decide(c Case) Decision {
	if anyTrashedGuarded(c) {
		return ask(0, "foto cestinata con tag guard: serve una decisione")
	}
	c = dropTrashed(c)
	if len(c.Originals) > 1 {
		return ask(0, "titolo ambiguo: piu' foto originali con lo stesso titolo")
	}
	for _, s := range c.Copies {
		if len(s) > 1 {
			return ask(0, "titolo ambiguo: piu' foto con lo stesso titolo di una copia")
		}
	}

	if c.Event.Kind == local.Rewritten {
		if len(c.Originals) == 0 {
			return Decision{Kind: Nothing, Reason: "originale riscritto ma non presente su Flickr"}
		}
		o := c.Originals[0]
		return Decision{Kind: ReplaceOriginal, Row: 7, ReplaceTarget: o.ID,
			Reason: "originale riscritto sul posto: sostituzione del file"}
	}

	// CopyAppeared: la copia considerata e' il numero ~N piu' alto su Flickr.
	var nums []int
	for n, s := range c.Copies {
		if len(s) > 0 {
			nums = append(nums, n)
		}
	}
	sort.Ints(nums)

	if len(c.Originals) == 0 {
		if len(nums) > 0 {
			return Decision{Kind: Nothing, Row: 6, Reason: "originale non caricato, copia gia' presente"}
		}
		return Decision{Kind: Nothing, Reason: "ne' originale ne' copia su Flickr"}
	}
	orig := c.Originals[0]

	inGrace := c.LocalCopyMTime.IsZero() || c.Now.Sub(c.LocalCopyMTime) < GracePeriod
	if len(nums) == 0 {
		if inGrace {
			return Decision{Kind: Wait, Reason: "copia non ancora su Flickr: periodo di grazia di 24 ore"}
		}
		return Decision{Kind: ReplaceOriginal, Row: 5, ReplaceTarget: orig.ID,
			Reason: "copia non caricata dopo 24 ore: sostituzione del file dell'originale"}
	}

	if c.Event.File.Name.Copy > nums[len(nums)-1] {
		// La copia locale piu' recente non e' su Flickr: conta lei.
		if inGrace {
			return Decision{Kind: Wait, Reason: "copia locale piu' recente non ancora su Flickr: periodo di grazia di 24 ore"}
		}
		return ask(0, "la copia ~N locale non e' mai arrivata su Flickr")
	}
	top := c.Copies[nums[len(nums)-1]][0]
	var lowerTrash []string
	for _, n := range nums[:len(nums)-1] {
		l := c.Copies[n][0]
		if l.Stats.Any() {
			return ask(0, "copia inferiore con statistiche: serve una decisione")
		}
		lowerTrash = append(lowerTrash, l.ID)
	}

	row := 3
	if !orig.Stats.Any() {
		row = 1
		if top.Stats.Any() {
			row = 2
		}
	} else if top.Stats.Any() {
		row = 4
	}
	if row != 4 && hasGuardTag(top) && orig.Privacy != top.Privacy {
		return ask(row, "la copia e' stata nascosta da flickr-guard e la privacy differisce dall'originale: serve una decisione")
	}

	switch {
	case !orig.Stats.Any():
		row, why := 1, "originale e copia senza statistiche: si tiene la copia"
		if top.Stats.Any() {
			row, why = 2, "originale senza statistiche, copia con statistiche: si tiene la copia"
		}
		return Decision{Kind: KeepCopyTrashOriginal, Row: row, Reason: why,
			Keep: []string{top.ID}, Trash: append([]string{orig.ID}, lowerTrash...), CopyMetaFrom: orig.ID}
	case !top.Stats.Any():
		return Decision{Kind: ReplaceOriginalTrashCopy, Row: 3, ReplaceTarget: orig.ID,
			Reason: "originale con statistiche, copia senza: sostituzione del file dell'originale",
			Keep:   []string{orig.ID}, Trash: append([]string{top.ID}, lowerTrash...)}
	default:
		return ask(4, "originale e copia hanno entrambi statistiche: serve una decisione")
	}
}

func isTrashed(s flickr.Snapshot) bool {
	for _, t := range s.Tags {
		if strings.HasPrefix(strings.ToLower(t.Raw), "flickrsync:trash=") &&
			t.Author != "" && t.Author == s.Owner {
			return true
		}
	}
	return false
}

func anyTrashedGuarded(c Case) bool {
	check := func(ss []flickr.Snapshot) bool {
		for _, s := range ss {
			if isTrashed(s) && hasGuardTag(s) {
				return true
			}
		}
		return false
	}
	if check(c.Originals) {
		return true
	}
	for _, ss := range c.Copies {
		if check(ss) {
			return true
		}
	}
	return false
}

func dropTrashed(c Case) Case {
	var o []flickr.Snapshot
	for _, s := range c.Originals {
		if !isTrashed(s) {
			o = append(o, s)
		}
	}
	m := map[int][]flickr.Snapshot{}
	for n, ss := range c.Copies {
		for _, s := range ss {
			if !isTrashed(s) {
				m[n] = append(m[n], s)
			}
		}
	}
	c.Originals, c.Copies = o, m
	return c
}

func hasGuardTag(s flickr.Snapshot) bool {
	for _, t := range s.Tags {
		if strings.EqualFold(t.Raw, "guard:hidden") || strings.EqualFold(t.Raw, "guard:review") {
			return true
		}
	}
	return false
}
