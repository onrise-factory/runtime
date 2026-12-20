package gallery

import (
	"image"
	"image/color"
	"testing"
)

// compareImages counts the pixels where a and b differ by exact RGBA
// value. a and b need not be the same size (a baseline captured at a
// different viewport, for example): every pixel outside their overlap
// counts as a mismatch too, and the ratio is over the union's pixel
// count — the larger image's, since both always start at (0,0) here.
// diff covers that same union: magenta at every mismatching or
// out-of-overlap pixel, a's own pixel everywhere else.
func compareImages(a, b image.Image) (mismatchRatio float64, diff *image.NRGBA) {
	union := a.Bounds().Union(b.Bounds())
	overlap := a.Bounds().Intersect(b.Bounds())

	magenta := color.NRGBA{255, 0, 255, 255}
	out := image.NewNRGBA(union)
	mismatched := 0
	for y := union.Min.Y; y < union.Max.Y; y++ {
		for x := union.Min.X; x < union.Max.X; x++ {
			if !(image.Point{X: x, Y: y}).In(overlap) {
				mismatched++
				out.SetNRGBA(x, y, magenta)
				continue
			}
			ar, ag, ab, aa := a.At(x, y).RGBA()
			br, bg, bb, ba := b.At(x, y).RGBA()
			if ar != br || ag != bg || ab != bb || aa != ba {
				mismatched++
				out.SetNRGBA(x, y, magenta)
				continue
			}
			out.Set(x, y, a.At(x, y))
		}
	}

	total := union.Dx() * union.Dy()
	return float64(mismatched) / float64(total), out
}

func solidImage(width, height int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func TestPNGDiff_ComputesMismatchRatio(t *testing.T) {
	white := color.NRGBA{255, 255, 255, 255}
	black := color.NRGBA{0, 0, 0, 255}

	t.Run("identical", func(t *testing.T) {
		a := solidImage(10, 10, white)
		b := solidImage(10, 10, white)
		ratio, diff := compareImages(a, b)
		if ratio != 0 {
			t.Errorf("ratio = %v, want 0", ratio)
		}
		if diff == nil {
			t.Fatal("diff image is nil")
		}
	})

	t.Run("one pixel in a hundred differs", func(t *testing.T) {
		a := solidImage(10, 10, white)
		b := solidImage(10, 10, white)
		b.SetNRGBA(0, 0, black)
		ratio, diff := compareImages(a, b)
		if ratio != 0.01 {
			t.Errorf("ratio = %v, want 0.01", ratio)
		}
		if got := diff.NRGBAAt(0, 0); got != (color.NRGBA{255, 0, 255, 255}) {
			t.Errorf("diff at mismatching pixel = %v, want magenta", got)
		}
		if got := diff.NRGBAAt(1, 0); got != white {
			t.Errorf("diff at matching pixel = %v, want the actual image's own pixel", got)
		}
	})

	t.Run("mismatched dimensions count every pixel outside the overlap as differing", func(t *testing.T) {
		a := solidImage(4, 4, white)
		b := solidImage(4, 5, white)
		ratio, diff := compareImages(a, b)
		// Union is 4x5 (20 pixels); only the one extra row (4 pixels) lies
		// outside the 4x4 overlap, and that overlap is pixel-identical.
		if want := 4.0 / 20.0; ratio != want {
			t.Errorf("ratio = %v, want %v", ratio, want)
		}
		if got, want := diff.Bounds(), image.Rect(0, 0, 4, 5); got != want {
			t.Errorf("diff bounds = %v, want %v (the union of both images)", got, want)
		}
		for x := 0; x < 4; x++ {
			if got := diff.NRGBAAt(x, 4); got != (color.NRGBA{255, 0, 255, 255}) {
				t.Errorf("diff at out-of-overlap pixel (%d, 4) = %v, want magenta", x, got)
			}
		}
		if got := diff.NRGBAAt(0, 0); got != white {
			t.Errorf("diff at matching overlap pixel = %v, want the actual image's own pixel", got)
		}
	})
}
