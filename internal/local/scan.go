// Package local scansiona la cartella Syncthing dei file Pixel e rileva
// le modifiche fatte da Google Photos (copie ~N, file riscritti).
package local

import (
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// Gruppi: 1=base (con eventuale .MP), 2=data, 3=HHMMSSmmm, 4=N della copia.
var nameRe = regexp.MustCompile(`^(PXL_(\d{8})_(\d{9})(?:\.[A-Z]+)?)(?:~(\d+))?\.(?:jpg|JPG)$`)

// Name e' il nome file scomposto. Title e' il titolo Flickr (senza .jpg).
type Name struct {
	Title, Base string
	Copy        int // 0 per l'originale
	Taken       time.Time
}

// ParseName scompone un nome PXL_*.jpg; false per qualsiasi altro nome.
func ParseName(filename string) (Name, bool) {
	m := nameRe.FindStringSubmatch(filename)
	if m == nil {
		return Name{}, false
	}
	taken, err := time.Parse("20060102150405", m[2]+m[3][:6])
	if err != nil {
		return Name{}, false
	}
	ms, _ := strconv.Atoi(m[3][6:])
	taken = taken.Add(time.Duration(ms) * time.Millisecond)
	n := Name{Base: m[1], Title: m[1], Taken: taken}
	if m[4] != "" {
		n.Copy, _ = strconv.Atoi(m[4])
		n.Title = m[1] + "~" + m[4]
	}
	return n, true
}

// File e' un JPEG Pixel trovato su disco.
type File struct {
	Path    string
	Name    Name
	Size    int64
	ModTime time.Time
}

// Scan cammina root ricorsivamente, saltando .stversions e tutto cio' che non e' PXL_*.jpg.
func Scan(root string) ([]File, error) {
	var out []File
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".stversions" {
				return filepath.SkipDir
			}
			return nil
		}
		n, ok := ParseName(d.Name())
		if !ok {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) { // sparito durante la scansione (sync in corso)
				return nil
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		out = append(out, File{Path: p, Name: n, Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// FileState e' lo stato noto di un file al precedente scan.
type FileState struct {
	Size    int64
	ModTime time.Time
}

type EventKind int

const (
	CopyAppeared EventKind = iota + 1 // comparsa una copia ~N
	Rewritten                         // file originale riscritto dopo lo scatto
)

func (k EventKind) String() string {
	switch k {
	case CopyAppeared:
		return "copia-comparsa"
	case Rewritten:
		return "riscritto"
	}
	return "?"
}

type Event struct {
	Kind EventKind
	File File
}

// Diff confronta i file con lo stato precedente (per path).
// Path nuovo con Copy>0 -> CopyAppeared; path noto con size/mtime diversi -> Rewritten;
// path nuovo originale -> nessun evento.
func Diff(files []File, prev map[string]FileState) []Event {
	var ev []Event
	for _, f := range files {
		st, known := prev[f.Path]
		switch {
		case !known && f.Name.Copy > 0:
			ev = append(ev, Event{CopyAppeared, f})
		case known && (st.Size != f.Size || !st.ModTime.Equal(f.ModTime)):
			ev = append(ev, Event{Rewritten, f})
		}
	}
	return ev
}

// Backlog e' il Diff del primo avvio, senza stato: ogni copia e' un evento;
// un originale con mtime oltre Taken+24h e' considerato riscritto.
func Backlog(files []File) []Event {
	var ev []Event
	for _, f := range files {
		switch {
		case f.Name.Copy > 0:
			ev = append(ev, Event{CopyAppeared, f})
		case f.ModTime.After(f.Name.Taken.Add(24 * time.Hour)):
			ev = append(ev, Event{Rewritten, f})
		}
	}
	return ev
}
