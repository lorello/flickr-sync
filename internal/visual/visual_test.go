package visual

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

// synth builds a deterministic image with gradients and shapes.
func synth(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8(40 + (x*150)/w + (y*40)/h)
			img.Set(x, y, color.RGBA{v, v / 2, 255 - v, 255})
		}
	}
	// bright rectangle top-left, dark disc bottom-right
	for y := h / 10; y < h/3; y++ {
		for x := w / 10; x < w/3; x++ {
			img.Set(x, y, color.RGBA{250, 250, 250, 255})
		}
	}
	cx, cy, r := w*3/4, h*3/4, h/6
	for y := cy - r; y < cy+r; y++ {
		for x := cx - r; x < cx+r; x++ {
			if (x-cx)*(x-cx)+(y-cy)*(y-cy) < r*r {
				img.Set(x, y, color.RGBA{5, 5, 5, 255})
			}
		}
	}
	return img
}

func enc(t *testing.T, img image.Image, q int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func rot90(src *image.RGBA, clockwise bool) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewRGBA(image.Rect(0, 0, h, w))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if clockwise {
				dst.Set(h-1-y, x, src.At(x, y))
			} else {
				dst.Set(y, w-1-x, src.At(x, y))
			}
		}
	}
	return dst
}

func TestVisualSameReencoded(t *testing.T) {
	img := synth(320, 240)
	ok, err := Same(enc(t, img, 95), enc(t, img, 70))
	if err != nil || !ok {
		t.Fatalf("want same, got %v %v", ok, err)
	}
}

func TestVisualCropDiffers(t *testing.T) {
	img := synth(320, 240)
	crop := img.SubImage(image.Rect(32, 24, 288, 216))
	ok, err := Same(enc(t, img, 90), enc(t, crop, 90))
	if err != nil || ok {
		t.Fatalf("want differ, got %v %v", ok, err)
	}
}

func TestVisualCropSameSizeDiffers(t *testing.T) {
	// crop 10% then scaled back to same dims (nearest) must still differ
	img := synth(320, 240)
	zoom := image.NewRGBA(image.Rect(0, 0, 320, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			zoom.Set(x, y, img.At(32+x*256/320, 24+y*192/240))
		}
	}
	ok, err := Same(enc(t, img, 90), enc(t, zoom, 90))
	if err != nil || ok {
		t.Fatalf("want differ, got %v %v", ok, err)
	}
}

func TestVisualFilterDiffers(t *testing.T) {
	w, h := 320, 240
	a := image.NewRGBA(image.Rect(0, 0, w, h))
	b := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8(x * 255 / w)
			a.Set(x, y, color.RGBA{v, v, v, 255})
			// strong contrast + inversion of the right half
			if x > w/2 {
				v = 255 - v
			}
			b.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	ok, err := Same(enc(t, a, 90), enc(t, b, 90))
	if err != nil || ok {
		t.Fatalf("want differ, got %v %v", ok, err)
	}
}

func TestVisualRotatedPixelsSame(t *testing.T) {
	img := synth(320, 240)
	for _, cw := range []bool{true, false} {
		ok, err := Same(enc(t, img, 90), enc(t, rot90(img, cw), 90))
		if err != nil || !ok {
			t.Fatalf("cw=%v want same, got %v %v", cw, ok, err)
		}
	}
}

func TestVisualSwappedDimsDifferentContent(t *testing.T) {
	a := synth(320, 240)
	b := image.NewRGBA(image.Rect(0, 0, 240, 320)) // flat gray with a stripe
	for y := 0; y < 320; y++ {
		for x := 0; x < 240; x++ {
			v := uint8(128)
			if y%64 < 16 {
				v = 20
			}
			b.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	ok, err := Same(enc(t, a, 90), enc(t, b, 90))
	if err != nil || ok {
		t.Fatalf("want differ, got %v %v", ok, err)
	}
}

func TestVisualDimsWithinTolerance(t *testing.T) {
	ok, err := Same(enc(t, synth(320, 240), 90), enc(t, synth(322, 240), 90))
	if err != nil || !ok {
		t.Fatalf("±2px should be same, got %v %v", ok, err)
	}
	ok, err = Same(enc(t, synth(320, 240), 90), enc(t, synth(330, 240), 90))
	if err != nil || ok {
		t.Fatalf("10px should differ, got %v %v", ok, err)
	}
}

func TestVisualSameCorruptJPEG(t *testing.T) {
	good := enc(t, synth(320, 240), 90)
	if _, err := Same(good[:len(good)/2], good); err == nil {
		t.Fatal("want error for truncated a")
	}
	if _, err := Same(good, good[:len(good)/2]); err == nil {
		t.Fatal("want error for truncated b")
	}
	if _, err := Same(nil, good); err == nil {
		t.Fatal("want error for empty")
	}
}

// adjust returns a copy of img with f applied to each RGB channel triple.
func adjust(img *image.RGBA, f func(r, g, b float64) (float64, float64, float64)) *image.RGBA {
	out := image.NewRGBA(img.Bounds())
	cl := func(v float64) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v + 0.5)
	}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			c := img.RGBAAt(x, y)
			r, g, b := f(float64(c.R), float64(c.G), float64(c.B))
			out.SetRGBA(x, y, color.RGBA{cl(r), cl(g), cl(b), 255})
		}
	}
	return out
}

func TestVisualFilterOnlyDiffers(t *testing.T) {
	base := synth(320, 240)
	cases := map[string]func(r, g, b float64) (float64, float64, float64){
		"brightness+15": func(r, g, b float64) (float64, float64, float64) { return r + 15, g + 15, b + 15 },
		"contrast x1.2": func(r, g, b float64) (float64, float64, float64) {
			return (r-128)*1.2 + 128, (g-128)*1.2 + 128, (b-128)*1.2 + 128
		},
		"warm tint": func(r, g, b float64) (float64, float64, float64) { return r + 10, g, b - 10 },
	}
	for name, f := range cases {
		ok, err := Same(enc(t, base, 95), enc(t, adjust(base, f), 95))
		if err != nil || ok {
			t.Errorf("%s: want differ, got %v %v", name, ok, err)
		}
	}
}
