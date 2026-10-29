package main

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

// withExif inserisce in un JPEG sintetico un APP1 Exif (little endian) con
// ModifyDate (IFD0) e DateTimeOriginal (ExifIFD); stringa vuota = tag omesso.
func withExif(jpg []byte, orig, modify string) []byte {
	le := binary.LittleEndian
	var t []byte
	t = append(t, 'I', 'I')
	t = le.AppendUint16(t, 42)
	t = le.AppendUint32(t, 8)
	t = le.AppendUint16(t, 2) // IFD0: DateTime + ExifIFD
	const modOff, exifOff = 8 + 2 + 2*12 + 4, 8 + 2 + 2*12 + 4 + 20
	t = le.AppendUint16(t, 0x0132)
	t = le.AppendUint16(t, 2)
	t = le.AppendUint32(t, 20)
	t = le.AppendUint32(t, modOff)
	t = le.AppendUint16(t, 0x8769)
	t = le.AppendUint16(t, 4)
	t = le.AppendUint32(t, 1)
	t = le.AppendUint32(t, exifOff)
	t = le.AppendUint32(t, 0)
	pad := func(s string) []byte {
		b := make([]byte, 20)
		copy(b, s)
		return b
	}
	t = append(t, pad(modify)...)
	t = le.AppendUint16(t, 1)
	t = le.AppendUint16(t, 0x9003)
	t = le.AppendUint16(t, 2)
	t = le.AppendUint32(t, 20)
	t = le.AppendUint32(t, exifOff+2+12+4)
	t = le.AppendUint32(t, 0)
	t = append(t, pad(orig)...)
	// un tag omesso = valore vuoto: il parser lo scarta (non e' una data)
	app := append([]byte("Exif\x00\x00"), t...)
	seg := []byte{0xFF, 0xE1, byte((len(app) + 2) >> 8), byte(len(app) + 2)}
	seg = append(seg, app...)
	return append(append(append([]byte(nil), jpg[:2]...), seg...), jpg[2:]...)
}

const (
	dShot  = "2026:09:13 16:23:29"
	dEdit  = "2026:10:02 09:30:00"
	dLater = "2026:10:20 18:00:00"
)

// dupFix: [DateTimeOriginal, ModifyDate] di ogni file.
type dupFix struct{ cam, edited, local [2]string }

// goodDates: stesso scatto, la copia e' stata modificata dopo, l'originale no.
func goodDates() dupFix {
	return dupFix{
		cam:    [2]string{dShot, dShot},
		edited: [2]string{dShot, dEdit},
		local:  [2]string{dShot, dEdit},
	}
}

// Google Foto "Salva": la modifica arriva su Flickr come foto nuova con lo
// stesso titolo; il file locale (nome originale) ha lo stesso md5 della nuova.
func (h *harness) sameTitleDup(localMatches bool, oldViews int) {
	h.sameTitleDupFix(localMatches, oldViews, goodDates())
}

func (h *harness) sameTitleDupFix(localMatches bool, oldViews int, d dupFix) {
	camera := withExif(synthJPEG(h.t, 0), d.cam[0], d.cam[1])
	edited := withExif(synthJPEG(h.t, 1), d.edited[0], d.edited[1])
	h.f.add(fphoto{ID: "100", Title: base, Public: true, Views: oldViews})
	h.f.add(fphoto{ID: "300", Title: base, Public: true, Posted: 1757790000})
	h.f.files["100"], h.f.files["300"] = camera, edited
	loc := withExif(synthJPEG(h.t, 1), d.local[0], d.local[1])
	if d.local == d.edited {
		loc = edited
	}
	if !localMatches {
		loc = []byte("altro contenuto")
	}
	h.file(base+".jpg", loc, t0.Add(-48*time.Hour))
}

func (h *harness) wantDupAsk(d dupFix, reason string) {
	h.t.Helper()
	h.sameTitleDupFix(true, 0, d)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  ask  riga -  chiedi  titolo ambiguo") || !strings.Contains(out, reason) {
		h.t.Fatalf("scan: %q (atteso %q)", out, reason)
	}
	if c := h.caseRec(base); c.Live.DupCopyID != "" {
		h.t.Fatalf("DupCopyID %q con controlli falliti", c.Live.DupCopyID)
	}
	if sh := h.mustRun("show", base); !strings.Contains(sh, "titolo doppio:") || !strings.Contains(sh, "scatto ") {
		h.t.Fatalf("show senza date: %q", sh)
	}
}

func TestScanSameTitleDupOtherModifiedLaterAsks(t *testing.T) {
	d := goodDates()
	d.cam[1] = dLater // l'altra foto e' stata modificata dopo la copia
	newHarness(t).wantDupAsk(d, "ModifyDate dell'altra foto piu' recente")
}

func TestScanSameTitleDupShotDiffersAsks(t *testing.T) {
	d := goodDates()
	d.cam = [2]string{"2026:09:14 10:00:00", "2026:09:14 10:00:00"}
	newHarness(t).wantDupAsk(d, "DateTimeOriginal diverso")
}

func TestScanSameTitleDupLocalShotDiffersAsks(t *testing.T) {
	d := goodDates()
	d.edited[0], d.local[0] = "2026:09:14 10:00:00", "2026:09:14 10:00:00"
	d.cam[0] = dShot
	newHarness(t).wantDupAsk(d, "DateTimeOriginal diverso")
}

func TestScanSameTitleDupKeeperNotEditedAsks(t *testing.T) {
	d := goodDates()
	d.edited[1], d.local[1] = dShot, dShot
	newHarness(t).wantDupAsk(d, "ModifyDate non successiva allo scatto")
}

func TestScanSameTitleDupMissingExifAsks(t *testing.T) {
	d := goodDates()
	d.cam = [2]string{"", ""}
	newHarness(t).wantDupAsk(d, "data EXIF mancante")
}

func TestScanSameTitleDupKeepsEdited(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(true, 0)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  pending  riga 1  tieni-copia") {
		t.Fatalf("scan: %q", out)
	}
	c := h.caseRec(base)
	if c.Live == nil || c.Live.DupCopyID != "300" || c.Decision.CopyMetaFrom != "100" ||
		len(c.Decision.Keep) != 1 || c.Decision.Keep[0] != "300" {
		t.Fatalf("caso %+v", c)
	}
	if sh := h.mustRun("show", base); !strings.Contains(sh, "titolo doppio: md5: 300 uguale al file locale; date EXIF ok") {
		t.Fatalf("show: %q", sh)
	}
	h.mustRun("mode", "manual")
	out = h.mustRun("approve", base)
	if !strings.Contains(out, base+"  done  a0001") {
		t.Fatalf("approve: %q", out)
	}
	if o := h.f.photo("100"); o.Public || len(o.Tags) != 1 || !strings.HasPrefix(o.Tags[0].Raw, "flickrsync:trash=") {
		t.Fatalf("originale %+v", o)
	}
	if n := h.f.photo("300"); !n.Public || len(n.Tags) != 0 {
		t.Fatalf("copia %+v", n)
	}
	for _, w := range h.f.writeCalls() {
		if strings.HasPrefix(w, "flickr.photos.setMeta") || strings.HasPrefix(w, "replace") {
			t.Fatalf("scrittura inattesa %q", w)
		}
	}
	h.mustRun("undo", "a0001")
	if o := h.f.photo("100"); !o.Public || len(o.Tags) != 0 {
		t.Fatalf("undo %+v", o)
	}
}

func TestScanSameTitleDupOriginalWithStatsReplaces(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(true, 5)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  pending  riga 3  sostituisci-originale-cestina-copia") {
		t.Fatalf("scan: %q", out)
	}
	if d := h.caseRec(base).Decision; d.ReplaceTarget != "100" || len(d.Trash) != 1 || d.Trash[0] != "300" {
		t.Fatalf("decisione %+v", d)
	}
}

func TestScanSameTitleDupNoMatchAsks(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(false, 0)
	out := h.mustRun("scan")
	if !strings.Contains(out, base+"  ask  riga -  chiedi  titolo ambiguo") || !strings.Contains(out, "md5") {
		t.Fatalf("scan: %q", out)
	}
	if c := h.caseRec(base); c.Live.DupCopyID != "" {
		t.Fatalf("caso %+v", c)
	}
}

func TestScanSameTitleDupBothMatchAsks(t *testing.T) {
	h := newHarness(t)
	h.sameTitleDup(true, 0)
	h.f.files["100"] = h.f.files["300"]
	out := h.mustRun("scan")
	if !strings.Contains(out, "titolo ambiguo") || !strings.Contains(out, "2 foto uguali") {
		t.Fatalf("scan: %q", out)
	}
}

func TestScanSingleOriginalNoDownloadForMd5(t *testing.T) {
	h := newHarness(t)
	h.row1()
	h.mustRun("scan")
	if n := h.f.callCount("flickr.photos.getSizes"); n != 0 {
		t.Fatalf("getSizes chiamato %d volte senza titoli doppi", n)
	}
}
