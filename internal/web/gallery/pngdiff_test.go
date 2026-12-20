package gallery

import (
	"fmt"
	"image"
	"image/color"
	"testing"
)

// compareImages counts the pixels where a and b differ by exact RGBA
// value. It returns an error instead of panicking when the two images
// have different dimensions, since that is itself a meaningful mismatch
// a screenshot comparison can hit (a baseline captured at a different
// viewport, for example). diff is the same size as a and b: magenta at
// every mismatching pixel, a's own pixel everywhere else.
func compareImages(a, b image.Image) (mismatchRatio float64, diff *image.NRGBA, err error) {
	bounds := a.Bounds()
	if bounds != b.Bounds() {
		return 0, nil, fmt.Errorf("image dimensions differ: %v vs %v", bounds, b.Bounds())
	}

	magenta := color.NRGBA{255, 0, 255, 255}
	out := image.NewNRGBA(bounds)
	mismatched := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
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

	total := bounds.Dx() * bounds.Dy()
	return float64(mismatched) / float64(total), out, nil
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
		ratio, diff, err := compareImages(a, b)
		if err != nil {
			t.Fatalf("compareImages: %v", err)
		}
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
		ratio, diff, err := compareImages(a, b)
		if err != nil {
			t.Fatalf("compareImages: %v", err)
		}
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

	t.Run("mismatched dimensions return an error, not a panic", func(t *testing.T) {
		a := solidImage(10, 10, white)
		b := solidImage(5, 5, white)
		if _, _, err := compareImages(a, b); err == nil {
			t.Error("compareImages with mismatched dimensions: want an error, got nil")
		}
	})
}
