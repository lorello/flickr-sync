// Package exifdate legge da un JPEG le due date EXIF che servono a
// riconoscere una foto modificata: DateTimeOriginal (scatto) e ModifyDate
// (tag 0x0132 "DateTime"). Solo stdlib, tollerante: dati assenti o corrotti
// danno il tempo zero, mai un panic.
package exifdate

import (
	"bytes"
	"encoding/binary"
	"time"
)

// Dates: gli orari EXIF non hanno fuso, si leggono come UTC (si confrontano
// solo fra loro). Tempo zero = assente.
type Dates struct {
	Original time.Time // DateTimeOriginal (0x9003, in ExifIFD)
	Modify   time.Time // ModifyDate / DateTime (0x0132, in IFD0)
}

const layout = "2006:01:02 15:04:05"

// Read cerca APP1 "Exif" nel JPEG b e ne estrae le date.
func Read(b []byte) Dates {
	var d Dates
	tiff := findTIFF(b)
	if len(tiff) < 8 {
		return d
	}
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return d
	}
	if bo.Uint16(tiff[2:]) != 42 {
		return d
	}
	ifd0 := int(bo.Uint32(tiff[4:]))
	d.Modify = ifdTime(tiff, bo, ifd0, 0x0132)
	if p, ok := ifdLong(tiff, bo, ifd0, 0x8769); ok {
		d.Original = ifdTime(tiff, bo, int(p), 0x9003)
	}
	return d
}

func findTIFF(b []byte) []byte {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil
	}
	i := 2
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return nil
		}
		m := b[i+1]
		if m == 0xFF { // padding
			i++
			continue
		}
		if m == 0xD9 || m == 0xDA { // EOI / inizio dati
			return nil
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			return nil
		}
		seg := b[i+4 : i+2+n]
		if m == 0xE1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return seg[6:]
		}
		i += 2 + n
	}
	return nil
}

// entry restituisce l'entry di tag in IFD off: type, count, campo valore (4 byte).
func entry(t []byte, bo binary.ByteOrder, off int, tag uint16) (typ uint16, count uint32, val []byte, ok bool) {
	if off < 0 || off+2 > len(t) {
		return
	}
	n := int(bo.Uint16(t[off:]))
	for k := 0; k < n; k++ {
		e := off + 2 + k*12
		if e+12 > len(t) {
			return
		}
		if bo.Uint16(t[e:]) == tag {
			return bo.Uint16(t[e+2:]), bo.Uint32(t[e+4:]), t[e+8 : e+12], true
		}
	}
	return
}

func ifdLong(t []byte, bo binary.ByteOrder, off int, tag uint16) (uint32, bool) {
	typ, cnt, v, ok := entry(t, bo, off, tag)
	if !ok || typ != 4 || cnt != 1 {
		return 0, false
	}
	return bo.Uint32(v), true
}

func ifdTime(t []byte, bo binary.ByteOrder, off int, tag uint16) time.Time {
	typ, cnt, v, ok := entry(t, bo, off, tag)
	if !ok || typ != 2 || cnt < 19 || cnt > 64 {
		return time.Time{}
	}
	start := uint64(bo.Uint32(v))
	if start+19 > uint64(len(t)) {
		return time.Time{}
	}
	tm, err := time.Parse(layout, string(t[start:start+19]))
	if err != nil {
		return time.Time{}
	}
	return tm
}
