// Package visual decides whether two JPEGs look the same: matching
// dimensions (also with swapped axes) and a close 64-bit dHash.
package visual

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg"
	"math/bits"
)

const (
	dimTolerance = 2
	maxHamming   = 4
)

// Same reports whether a and b are visibly the same picture.
// Dimensions must match within ±2px, either directly or with w/h swapped
// (rotation); in the swapped case b is compared rotated 90° in both
// directions and the best match wins.
func Same(a, b []byte) (bool, error) {
	ia, _, err := image.Decode(bytes.NewReader(a))
	if err != nil {
		return false, fmt.Errorf("decodifica immagine a: %w", err)
	}
	ib, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return false, fmt.Errorf("decodifica immagine b: %w", err)
	}
	wa, ha := ia.Bounds().Dx(), ia.Bounds().Dy()
	wb, hb := ib.Bounds().Dx(), ib.Bounds().Dy()
	if wa == 0 || ha == 0 || wb == 0 || hb == 0 {
		return false, fmt.Errorf("immagine vuota")
	}

	direct := near(wa, wb) && near(ha, hb)
	swapped := near(wa, hb) && near(ha, wb)
	if !direct && !swapped {
		return false, nil
	}

	hashA := hashGrid(grid(ia, 9, 8))
	if direct {
		if bits.OnesCount64(hashA^hashGrid(grid(ib, 9, 8))) <= maxHamming {
			return true, nil
		}
	}
	if swapped {
		// 8 wide x 9 tall grid of b, rotated, gives a 9x8 grid.
		g := grid(ib, 8, 9)
		for _, cw := range []bool{true, false} {
			if bits.OnesCount64(hashA^hashGrid(rotate(g, cw))) <= maxHamming {
				return true, nil
			}
		}
	}
	return false, nil
}

func near(x, y int) bool {
	d := x - y
	if d < 0 {
		d = -d
	}
	return d <= dimTolerance
}

// grid box-averages the luma of img into cols x rows cells, g[row][col].
func grid(img image.Image, cols, rows int) [][]float64 {
	r := img.Bounds()
	w, h := r.Dx(), r.Dy()
	g := make([][]float64, rows)
	for gy := 0; gy < rows; gy++ {
		g[gy] = make([]float64, cols)
		y0, y1 := gy*h/rows, (gy+1)*h/rows
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for gx := 0; gx < cols; gx++ {
			x0, x1 := gx*w/cols, (gx+1)*w/cols
			if x1 <= x0 {
				x1 = x0 + 1
			}
			g[gy][gx] = avgLuma(img, r.Min.X+x0, r.Min.Y+y0, r.Min.X+x1, r.Min.Y+y1)
		}
	}
	return g
}

func avgLuma(img image.Image, x0, y0, x1, y1 int) float64 {
	var sum float64
	n := float64((x1 - x0) * (y1 - y0))
	switch m := img.(type) {
	case *image.YCbCr:
		for y := y0; y < y1; y++ {
			row := m.Y[m.YOffset(x0, y) : m.YOffset(x0, y)+(x1-x0)]
			for _, v := range row {
				sum += float64(v)
			}
		}
	case *image.Gray:
		for y := y0; y < y1; y++ {
			row := m.Pix[m.PixOffset(x0, y) : m.PixOffset(x0, y)+(x1-x0)]
			for _, v := range row {
				sum += float64(v)
			}
		}
	case *image.RGBA:
		for y := y0; y < y1; y++ {
			p := m.Pix[m.PixOffset(x0, y):]
			for x := 0; x < x1-x0; x++ {
				sum += 0.299*float64(p[4*x]) + 0.587*float64(p[4*x+1]) + 0.114*float64(p[4*x+2])
			}
		}
	default:
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				sum += (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 257
			}
		}
	}
	return sum / n
}

// rotate turns a rows x cols grid by 90°, giving cols x rows.
func rotate(g [][]float64, clockwise bool) [][]float64 {
	rows, cols := len(g), len(g[0])
	out := make([][]float64, cols)
	for i := range out {
		out[i] = make([]float64, rows)
	}
	for y := 0; y < rows; y++ {
		for x := 0; x < cols; x++ {
			if clockwise {
				out[x][rows-1-y] = g[y][x]
			} else {
				out[cols-1-x][y] = g[y][x]
			}
		}
	}
	return out
}

// hashGrid builds the dHash of a 9-wide, 8-tall grid: 1 where the left cell
// is brighter than its right neighbour.
func hashGrid(g [][]float64) uint64 {
	var h uint64
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			h <<= 1
			if g[y][x] > g[y][x+1] {
				h |= 1
			}
		}
	}
	return h
}
