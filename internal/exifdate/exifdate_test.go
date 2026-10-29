package exifdate

import (
	"encoding/binary"
	"testing"
	"time"
)

// blob costruisce un JPEG sintetico (SOI + APP1 Exif) con byte order bo.
// modify/orig vuoti = tag omesso; noExifIFD omette il puntatore ExifIFD.
func blob(bo interface {
	binary.ByteOrder
	binary.AppendByteOrder
}, modify, orig string) []byte {
	le := bo == binary.ByteOrder(binary.LittleEndian)
	var t []byte
	u16 := func(v uint16) { t = bo.AppendUint16(t, v) }
	u32 := func(v uint32) { t = bo.AppendUint32(t, v) }
	if le {
		t = append(t, 'I', 'I')
	} else {
		t = append(t, 'M', 'M')
	}
	u16(42)
	u32(8)
	// IFD0: n entry (0x0132 se modify, 0x8769 se orig)
	ifd0Entries := 0
	if modify != "" {
		ifd0Entries++
	}
	if orig != "" {
		ifd0Entries++
	}
	u16(uint16(ifd0Entries))
	dataOff := 8 + 2 + ifd0Entries*12 + 4
	modOff := dataOff
	exifOff := modOff
	if modify != "" {
		exifOff += 20
	}
	if modify != "" {
		u16(0x0132)
		u16(2)
		u32(20)
		u32(uint32(modOff))
	}
	if orig != "" {
		u16(0x8769)
		u16(4)
		u32(1)
		u32(uint32(exifOff))
	}
	u32(0)
	if modify != "" {
		t = append(t, modify...)
		t = append(t, 0)
	}
	if orig != "" {
		u16(1)
		u16(0x9003)
		u16(2)
		u32(20)
		u32(uint32(exifOff + 2 + 12 + 4))
		u32(0)
		t = append(t, orig...)
		t = append(t, 0)
	}
	app := append([]byte("Exif\x00\x00"), t...)
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1, byte((len(app) + 2) >> 8), byte(len(app) + 2)}
	out = append(out, app...)
	return append(out, 0xFF, 0xD9)
}

func TestReadBothByteOrders(t *testing.T) {
	for name, bo := range map[string]interface {
		binary.ByteOrder
		binary.AppendByteOrder
	}{"II": binary.LittleEndian, "MM": binary.BigEndian} {
		d := Read(blob(bo, "2026:10:02 09:30:00", "2026:09:13 16:23:29"))
		if want := time.Date(2026, 10, 2, 9, 30, 0, 0, time.UTC); !d.Modify.Equal(want) {
			t.Errorf("%s modify %v", name, d.Modify)
		}
		if want := time.Date(2026, 9, 13, 16, 23, 29, 0, time.UTC); !d.Original.Equal(want) {
			t.Errorf("%s original %v", name, d.Original)
		}
	}
}

func TestReadMissingExifIFD(t *testing.T) {
	d := Read(blob(binary.LittleEndian, "2026:10:02 09:30:00", ""))
	if d.Modify.IsZero() || !d.Original.IsZero() {
		t.Fatalf("%+v", d)
	}
	d = Read(blob(binary.BigEndian, "", "2026:09:13 16:23:29"))
	if !d.Modify.IsZero() || d.Original.IsZero() {
		t.Fatalf("%+v", d)
	}
}

func TestReadGarbageNoPanic(t *testing.T) {
	good := blob(binary.LittleEndian, "2026:10:02 09:30:00", "2026:09:13 16:23:29")
	inputs := [][]byte{nil, {}, {0xFF}, []byte("not a jpeg at all"), {0xFF, 0xD8}, {0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF, 'E'}}
	for i := 0; i < len(good); i++ {
		inputs = append(inputs, good[:i])
		c := append([]byte(nil), good...)
		for j := 12; j < len(c) && j < i+13; j++ {
			c[j] = 0xFF
		}
		inputs = append(inputs, c)
	}
	for _, in := range inputs {
		d := Read(in)
		_ = d
	}
	if d := Read([]byte("garbage")); !d.Original.IsZero() || !d.Modify.IsZero() {
		t.Fatalf("%+v", d)
	}
}
