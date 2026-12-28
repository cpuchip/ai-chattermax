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

// Nothing rides along behind the control block or the loop count.
func TestGIFNothingHiddenBehindKeptBlocks(t *testing.T) {
	pal := color.Palette{color.Black, color.White}
	g := &gif.GIF{LoopCount: 3}
	for range 2 {
		g.Image = append(g.Image, image.NewPaletted(image.Rect(0, 0, 8, 8), pal))
		g.Delay = append(g.Delay, 5)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	put := func(after string, skip int) []byte {
		i := bytes.Index(b.Bytes(), []byte(after)) + len(after) + skip
		return append(append(bytes.Clone(b.Bytes()[:i]), "\x06secret"...), b.Bytes()[i:]...)
	}
	r, err := Process(context.Background(), "l.gif", put("NETSCAPE2.0", 4))
	if err != nil || bytes.Contains(r.Data, []byte("secret")) {
		t.Fatalf("behind the loop count: %v", err)
	}
	if back, err := gif.DecodeAll(bytes.NewReader(r.Data)); err != nil || back.LoopCount != 3 || len(back.Image) != 2 {
		t.Fatalf("the clean GIF lost its loop or a frame: %v", err)
	}
	if _, err := Process(context.Background(), "c.gif", put("\x21\xf9\x04", 4)); err == nil {
		t.Fatal("a second block behind the control block was taken")
	}
}

// Regression from fuzzing: plain-text extensions with block size != 12 and
// unknown extension labels must be rejected so image/gif and cleanGIFBlocks never diverge.
func TestGIFPlainTextNon12AndUnknownExtRefused(t *testing.T) {
	badPlain := []byte{
		'G', 'I', 'F', '8', '9', 'a', 4, 0, 4, 0, 0x00, 0, 0,
		0x21, 0x01, 13, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
		0x2C, 0, 0, 0, 0, 4, 0, 4, 0, 0, 2, 2, 0x4C, 1, 0, 0x3B,
	}
	if _, err := Process(context.Background(), "pt.gif", badPlain); err == nil {
		t.Fatal("plain text extension with size 13 must be rejected")
	}
	badExt := []byte{
		'G', 'I', 'F', '8', '9', 'a', 4, 0, 4, 0, 0x00, 0, 0,
		0x21, 0x42, 1, 'x', 0,
		0x2C, 0, 0, 0, 0, 4, 0, 4, 0, 0, 2, 2, 0x4C, 1, 0, 0x3B,
	}
	if _, err := Process(context.Background(), "uk.gif", badExt); err == nil {
		t.Fatal("unknown extension label must be rejected")
	}
}

// What a picture needs is read from its header: the same number of pixels can
// cost three times as much. Headers only, nothing is unpacked here.
func TestCleaningBytesByKind(t *testing.T) {
	head := func(sof byte, w, h int, sampling ...byte) []byte {
		b := []byte{0xFF, 0xD8, 0xFF, 0xE1, 0, 4, 0, 0, 0xFF, 0xFF, sof, 0, byte(8 + 3*len(sampling)), 8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), byte(len(sampling))}
		for i, s := range sampling {
			b = append(b, byte(i+1), s, 0)
		}
		return b
	}
	for _, c := range []struct {
		name string
		raw  []byte
		mp   int64
		ok   bool
	}{
		{"24 MP phone photo", head(0xC0, 5712, 4284, 0x22, 0x11, 0x11), 5712 * 4284, true},
		{"24 MP phone photo, progressive", head(0xC2, 5712, 4284, 0x22, 0x11, 0x11), 5712 * 4284, true},
		{"16 MP progressive, full colour", head(0xC2, 4700, 3500, 0x11, 0x11, 0x11), 4700 * 3500, false},
		{"16 MP progressive, CMYK", head(0xC2, 4600, 3470, 0x11, 0x11, 0x11, 0x11), 4600 * 3470, false},
		{"no frame header: the costliest kind", []byte{0xFF, 0xD8, 0xFF, 0xD9, 0, 2}, 4600 * 3470, false},
	} {
		if got := cleaningBytes(c.raw, "image/jpeg", c.mp, color.YCbCrModel); (got <= MaxDecodedBytes) != c.ok {
			t.Errorf("%s: %d MB, want accepted = %v", c.name, got/1_000_000, c.ok)
		}
	}
}

// A marker without a length must not shift the reading of the header: the
// decoder skips it and finds another picture than the estimate was made for.
func TestCleaningBytesFillerMarker(t *testing.T) {
	small := []byte{0xFF, 0xC0, 0, 11, 8, 0, 8, 0, 8, 1, 1, 0x11, 0}
	for _, m := range []byte{0x00, 0xD0, 0xD7} {
		// Read as a length, the next marker (FF E1) points at the small header.
		b := append(bytes.Clone([]byte{0xFF, 0xD8, 0xFF, m, 0xFF, 0xE1, 0xFF, 0xFD}), make([]byte, 65531)...)
		copy(b[4+0xFFE1:], small)
		b = append(b, 0xFF, 0xC2, 0, 20, 8, 0x13, 0x7E, 0x13, 0x7E, 4, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0, 4, 0x11, 0)
		if got := cleaningBytes(b, "image/jpeg", 4990*4990, color.CMYKModel); got <= MaxDecodedBytes {
			t.Errorf("marker %#x: %d MB estimated for a picture that needs far more", m, got/1_000_000)
		}
	}
}
