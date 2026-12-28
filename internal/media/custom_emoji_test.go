package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"strings"
	"testing"
)

func makeTestPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func makeTestGIF(w, h, frames int) []byte {
	pal := color.Palette{color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}}
	g := &gif.GIF{}
	for i := 0; i < frames; i++ {
		im := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		im.SetColorIndex(0, 0, uint8(i%2))
		g.Image = append(g.Image, im)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestValidateCustomEmojiName(t *testing.T) {
	for _, ok := range []string{"yay-fox", "a1", "crew_badge", "ship-2026"} {
		if err := ValidateCustomEmojiName(ok); err != nil {
			t.Errorf("expected %q valid, got %v", ok, err)
		}
	}
	for _, bad := range []string{"a", "30", "1234", "12-34", "-bad", "bad-", "Bad", "has space", "a:b", strings.Repeat("a", 33), "fox", "rocket"} {
		if err := ValidateCustomEmojiName(bad); err == nil {
			t.Errorf("expected %q rejected", bad)
		}
	}
}

func TestProcessCustomEmoji(t *testing.T) {
	ctx := context.Background()

	// Valid small PNG
	res, err := ProcessCustomEmoji(ctx, makeTestPNG(64, 64))
	if err != nil {
		t.Fatalf("valid PNG failed: %v", err)
	}
	if res.MIME != "image/png" || res.Animated || res.Width != 64 || res.Height != 64 {
		t.Fatalf("unexpected PNG result: %+v", res)
	}

	// Refuse SVG
	if _, err := ProcessCustomEmoji(ctx, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("expected SVG refused with ErrUnsupportedMedia, got %v", err)
	}

	// Refuse GIF > 256 KB with plain message naming 256 KB
	bigGIF := append([]byte("GIF89a"), make([]byte, MaxCustomEmojiBytes+10)...)
	_, err = ProcessCustomEmoji(ctx, bigGIF)
	if !errors.Is(err, ErrCustomEmojiTooBig) || !strings.Contains(err.Error(), "256 KB") {
		t.Fatalf("expected oversized GIF error naming 256 KB, got %v", err)
	}

	// Refuse > 256x256 PNG and GIF (never resize GIFs)
	if _, err := ProcessCustomEmoji(ctx, makeTestPNG(300, 100)); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected oversized PNG refused, got %v", err)
	}
	if _, err := ProcessCustomEmoji(ctx, makeTestGIF(260, 200, 2)); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected oversized GIF refused, got %v", err)
	}

	// 60 frames accepted with still frame; 61 frames refused
	anim, err := ProcessCustomEmoji(ctx, makeTestGIF(32, 32, 60))
	if err != nil {
		t.Fatalf("60-frame GIF failed: %v", err)
	}
	if !anim.Animated || len(anim.StillData) == 0 || anim.StillMIME != "image/png" {
		t.Fatalf("expected animated GIF with PNG still frame, got animated=%v still=%d", anim.Animated, len(anim.StillData))
	}
	if _, err := ProcessCustomEmoji(ctx, makeTestGIF(32, 32, 61)); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected 61-frame GIF refused, got %v", err)
	}

	// Animated GIF whose header/blocks pass block cleaning but first frame cannot decode must be refused
	goodAnim := makeTestGIF(32, 32, 2)
	corruptAnim := append([]byte(nil), goodAnim...)
	pos := 13
	if corruptAnim[10]&0x80 != 0 {
		pos += 3 * (1 << ((corruptAnim[10] & 0x07) + 1))
	}
	for pos < len(corruptAnim) && corruptAnim[pos] == 0x21 {
		pos += 2 // introducer + label
		for pos < len(corruptAnim) && corruptAnim[pos] != 0 {
			pos += 1 + int(corruptAnim[pos])
		}
		pos++ // block terminator
	}
	if pos >= len(corruptAnim) || corruptAnim[pos] != 0x2c || pos+10 >= len(corruptAnim) {
		t.Fatalf("could not locate first GIF image descriptor at pos=%d", pos)
	}
	lzwPos := pos + 10
	if corruptAnim[pos+9]&0x80 != 0 {
		lzwPos += 3 * (1 << ((corruptAnim[pos+9] & 0x07) + 1))
	}
	if lzwPos >= len(corruptAnim) {
		t.Fatalf("could not locate LZW byte at pos=%d", lzwPos)
	}
	corruptAnim[lzwPos] = 99 // impossible LZW min code size (> 8)
	if _, err := ProcessCustomEmoji(ctx, corruptAnim); err == nil {
		t.Fatalf("expected animated GIF with undecodable first frame to be refused")
	}
}
