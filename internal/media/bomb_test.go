package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"runtime"
	"testing"
)

// A small animated GIF whose frames would take 320 MB must be refused before
// a single frame is unpacked.
func TestGIFBombRefusedBeforeDecoding(t *testing.T) {
	pal := color.Palette{color.Black, color.White}
	frame := image.NewPaletted(image.Rect(0, 0, 4000, 4000), pal)
	g := &gif.GIF{}
	for range 20 {
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, 5)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Process(context.Background(), "b.gif", b.Bytes())
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("want ErrImageTooLarge, got %v", err)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 20<<20 {
		t.Fatalf("%d MB were unpacked to refuse a %d KB file", used>>20, b.Len()>>10)
	}
}

// All eight EXIF orientations: the pixel that belongs top left gets there.
func TestAllOrientations(t *testing.T) {
	const w, h = 6, 4
	at := map[int][2]int{1: {0, 0}, 2: {w - 1, 0}, 3: {w - 1, h - 1}, 4: {0, h - 1}, 5: {0, 0}, 6: {0, h - 1}, 7: {w - 1, h - 1}, 8: {w - 1, 0}}
	for o, p := range at {
		src := image.NewRGBA(image.Rect(0, 0, w, h))
		src.Set(p[0], p[1], color.White)
		got := applyOrientation(src, o)
		if r, _, _, _ := got.At(0, 0).RGBA(); r == 0 {
			t.Errorf("orientation %d: wrong corner on top left", o)
		}
		if turned := got.Bounds().Dx() == h; turned != (o >= 5) {
			t.Errorf("orientation %d: size %v", o, got.Bounds())
		}
	}
}
