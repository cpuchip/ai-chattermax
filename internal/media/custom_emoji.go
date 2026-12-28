package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"regexp"
)

const (
	// MaxCustomEmojiBytes caps the raw and cleaned size of a custom server emoji.
	MaxCustomEmojiBytes = 256 * 1024
	// MaxCustomEmojiDim caps width and height in pixels for custom server emoji.
	MaxCustomEmojiDim = 256
	// MaxCustomEmojiGIFFrames caps animation frames for custom emoji GIFs.
	MaxCustomEmojiGIFFrames = 60
	// MaxCustomEmojiGIFTotalPixels caps summed pixels across all frames of a custom emoji GIF.
	MaxCustomEmojiGIFTotalPixels = MaxCustomEmojiDim * MaxCustomEmojiDim * MaxCustomEmojiGIFFrames
)

// CustomEmojiNameRe is the single canonical shortcode pattern shared across backend and frontend.
var CustomEmojiNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,30}[a-z0-9]$`)
var customEmojiHasLetterRe = regexp.MustCompile(`[a-z]`)

// reservedEmojiNames prevents custom emoji from shadowing common built-in shortcodes.
var reservedEmojiNames = map[string]struct{}{
	"thumbsup": {}, "thumbsdown": {}, "heart": {}, "smile": {}, "grin": {},
	"joy": {}, "rofl": {}, "wink": {}, "fire": {}, "tada": {}, "party": {},
	"eyes": {}, "thinking": {}, "fox": {}, "rocket": {}, "star": {}, "100": {},
	"clap": {}, "coffee": {}, "dice": {}, "ghost": {}, "robot": {}, "alien": {},
	"ok": {}, "check": {}, "warning": {}, "sparkles": {},
}

// ValidateCustomEmojiName checks shortcode syntax, requires at least one letter,
// and blocks reserved names.
func ValidateCustomEmojiName(name string) error {
	if !CustomEmojiNameRe.MatchString(name) || !customEmojiHasLetterRe.MatchString(name) {
		return fmt.Errorf("emoji name must be 2 to 32 lowercase letters, numbers, underscores, or hyphens, including at least one letter, starting and ending with a letter or number")
	}
	if _, reserved := reservedEmojiNames[name]; reserved {
		return fmt.Errorf("the name :%s: is reserved for a standard emoji", name)
	}
	return nil
}

// CustomEmojiResult is a cleaned, validated custom emoji ready for storage.
type CustomEmojiResult struct {
	MIME      string
	Ext       string
	Data      []byte
	StillData []byte // first-frame PNG for animated GIFs
	StillMIME string
	Width     int
	Height    int
	Animated  bool
}

// ErrCustomEmojiTooBig is returned when a custom emoji exceeds MaxCustomEmojiBytes.
var ErrCustomEmojiTooBig = errors.New("custom emoji exceeds size limit")

// ProcessCustomEmoji strictly validates JPEG, PNG, or GIF custom emoji bytes
// (never SVG, never resizing GIFs), enforces 256 KB / 256x256 px / 60 frame limits,
// strips metadata, and produces a static first-frame PNG for animated GIFs.
func ProcessCustomEmoji(ctx context.Context, raw []byte) (CustomEmojiResult, error) {
	if len(raw) == 0 {
		return CustomEmojiResult{}, ErrEmptyFile
	}
	isGif := isGIF(raw)
	if len(raw) > MaxCustomEmojiBytes {
		if isGif {
			return CustomEmojiResult{}, fmt.Errorf("%w: This GIF is too big for a custom emoji (max 256 KB).", ErrCustomEmojiTooBig)
		}
		return CustomEmojiResult{}, fmt.Errorf("%w: This image is too big for a custom emoji (max 256 KB).", ErrCustomEmojiTooBig)
	}

	if isGif {
		return processCustomEmojiGIF(ctx, raw)
	}
	if isJPEG(raw) {
		return processCustomEmojiRaster(ctx, raw, "image/jpeg", ".jpg")
	}
	if isPNG(raw) {
		return processCustomEmojiRaster(ctx, raw, "image/png", ".png")
	}
	return CustomEmojiResult{}, fmt.Errorf("%w: custom emoji must be a JPEG, PNG, or GIF image (no SVG)", ErrUnsupportedMedia)
}

func processCustomEmojiGIF(ctx context.Context, raw []byte) (CustomEmojiResult, error) {
	release, err := acquireDecode(ctx)
	if err != nil {
		return CustomEmojiResult{}, err
	}
	defer release()

	clean, w, h, frames, err := cleanGIFBlocksWithLimits(
		raw,
		int64(MaxCustomEmojiDim)*int64(MaxCustomEmojiDim),
		MaxCustomEmojiGIFFrames,
		MaxCustomEmojiGIFTotalPixels,
		MaxCustomEmojiDim,
	)
	if err != nil {
		return CustomEmojiResult{}, err
	}
	if len(clean) > MaxCustomEmojiBytes {
		return CustomEmojiResult{}, fmt.Errorf("%w: This GIF is too big for a custom emoji (max 256 KB).", ErrCustomEmojiTooBig)
	}
	animated := frames > 1
	var stillData []byte
	var stillMIME string
	if animated {
		first, derr := gif.Decode(bytes.NewReader(clean))
		if derr != nil {
			return CustomEmojiResult{}, fmt.Errorf("%w: could not decode first frame of animated GIF", ErrUnsupportedMedia)
		}
		var buf bytes.Buffer
		if perr := png.Encode(&buf, first); perr != nil {
			return CustomEmojiResult{}, fmt.Errorf("%w: could not create still picture for animated GIF", ErrUnsupportedMedia)
		}
		stillData = buf.Bytes()
		stillMIME = "image/png"
	}
	return CustomEmojiResult{
		MIME:      "image/gif",
		Ext:       ".gif",
		Data:      clean,
		StillData: stillData,
		StillMIME: stillMIME,
		Width:     w,
		Height:    h,
		Animated:  animated,
	}, nil
}

func processCustomEmojiRaster(ctx context.Context, raw []byte, mime, ext string) (CustomEmojiResult, error) {
	release, err := acquireDecode(ctx)
	if err != nil {
		return CustomEmojiResult{}, err
	}
	defer release()

	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return CustomEmojiResult{}, fmt.Errorf("%w: invalid image header", ErrUnsupportedMedia)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxCustomEmojiDim || cfg.Height > MaxCustomEmojiDim {
		return CustomEmojiResult{}, fmt.Errorf("%w: This image is %dx%d px (max 256x256 px).", ErrImageTooLarge, cfg.Width, cfg.Height)
	}
	orient := 1
	if mime == "image/jpeg" {
		orient = readJPEGEXIFOrientation(raw)
	}
	var img image.Image
	if mime == "image/jpeg" {
		img, err = jpeg.Decode(bytes.NewReader(raw))
	} else {
		img, err = png.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		return CustomEmojiResult{}, fmt.Errorf("%w: corrupt image data", ErrUnsupportedMedia)
	}
	if orient > 1 {
		img = applyOrientation(img, orient)
	}
	var out bytes.Buffer
	if mime == "image/jpeg" {
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 88})
	} else {
		err = png.Encode(&out, img)
	}
	if err != nil {
		return CustomEmojiResult{}, fmt.Errorf("re-encode custom emoji: %w", err)
	}
	clean := out.Bytes()
	if len(clean) > MaxCustomEmojiBytes {
		return CustomEmojiResult{}, fmt.Errorf("%w: This image is too big for a custom emoji (max 256 KB).", ErrCustomEmojiTooBig)
	}
	b := img.Bounds()
	return CustomEmojiResult{
		MIME:     mime,
		Ext:      ext,
		Data:     clean,
		Width:    b.Dx(),
		Height:   b.Dy(),
		Animated: false,
	}, nil
}
