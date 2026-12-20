package gallery

import (
	"image"
	"image/color"
	"testing"
)

// compareImages counts mismatches among the pixels covered by at least
// one of a or b — not generally a rectangle, since a and b need not be
// the same size (a baseline captured at a different viewport, for
// example) and can differ in both axes at once. A pixel covered by
// both is compared by exact RGBA value; a pixel covered by only one
// always counts as a mismatch, since the other image has nothing there
// to compare it to. mismatchRatio is mismatches over that covered-by-
// at-least-one count, never over the two images' bounding rectangle,
// which can include pixels neither image covers: a 2x1 image and a 1x2
// image bound a 2x2 rectangle but share only 1 pixel and cover 3 in
// total. diff spans that bounding rectangle for convenience: a neutral
// grey at a pixel neither image covers (excluded from both counts),
// magenta at a mismatch, a's own pixel where it matches.
func compareImages(a, b image.Image) (mismatchRatio float64, diff *image.NRGBA) {
	boundsA, boundsB := a.Bounds(), b.Bounds()
	bounding := boundsA.Union(boundsB)

	magenta := color.NRGBA{255, 0, 255, 255}
	neutral := color.NRGBA{128, 128, 128, 255}
	out := image.NewNRGBA(bounding)
	covered, mismatched := 0, 0
	for y := bounding.Min.Y; y < bounding.Max.Y; y++ {
		for x := bounding.Min.X; x < bounding.Max.X; x++ {
			pt := image.Point{X: x, Y: y}
			inA, inB := pt.In(boundsA), pt.In(boundsB)
			switch {
			case !inA && !inB:
				out.SetNRGBA(x, y, neutral)
			case inA != inB:
				covered++
				mismatched++
				out.SetNRGBA(x, y, magenta)
			default:
				covered++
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
	}

	return float64(mismatched) / float64(covered), out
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

	t.Run("dimensions mismatched in both axes only counts pixels either image actually covers", func(t *testing.T) {
		// a is 2x1 ({(0,0),(1,0)}), b is 1x2 ({(0,0),(0,1)}): they share
		// exactly 1 pixel and cover 3 in total, but their bounding
		// rectangle is 2x2 (4 pixels) — (1,1) lies in neither image.
		a := solidImage(2, 1, white)
		b := solidImage(1, 2, white)
		ratio, diff := compareImages(a, b)
		if want := 2.0 / 3.0; ratio != want {
			t.Errorf("ratio = %v, want %v", ratio, want)
		}
		if got, want := diff.Bounds(), image.Rect(0, 0, 2, 2); got != want {
			t.Errorf("diff bounds = %v, want %v (the bounding rectangle)", got, want)
		}
		magenta := color.NRGBA{255, 0, 255, 255}
		if got := diff.NRGBAAt(0, 0); got != white {
			t.Errorf("diff at the one pixel both images cover = %v, want the actual image's own pixel", got)
		}
		if got := diff.NRGBAAt(1, 0); got != magenta {
			t.Errorf("diff at the pixel only a covers = %v, want magenta", got)
		}
		if got := diff.NRGBAAt(0, 1); got != magenta {
			t.Errorf("diff at the pixel only b covers = %v, want magenta", got)
		}
		if got := diff.NRGBAAt(1, 1); got == magenta || got == white {
			t.Errorf("diff at the pixel neither image covers = %v, want a neutral colour excluded from the count", got)
		}
	})
}
