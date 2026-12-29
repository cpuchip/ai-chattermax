package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
)

const (
	// MaxAvatarInputBytes caps raw uploaded avatar files at 5 MiB.
	MaxAvatarInputBytes = 5 * 1024 * 1024
	// AvatarDim is the canonical square output dimension in pixels.
	AvatarDim = 256
	// MaxAvatarOutputBytes caps the re-encoded JPEG avatar size.
	MaxAvatarOutputBytes = 256 * 1024
)

// ErrAvatarTooBig is returned when an avatar exceeds size caps.
var ErrAvatarTooBig = errors.New("avatar image exceeds size limit")

// AvatarResult holds a cleaned, EXIF-stripped 256x256 square JPEG avatar.
type AvatarResult struct {
	MIME   string
	Ext    string
	Data   []byte
	Width  int
	Height int
}

// ProcessAvatar validates JPEG or PNG bytes (never SVG/GIF), strips all EXIF
// and metadata, applies EXIF orientation, center-crops to a square, scales to
// 256x256, and re-encodes as clean JPEG.
func ProcessAvatar(ctx context.Context, raw []byte) (AvatarResult, error) {
	if len(raw) == 0 {
		return AvatarResult{}, ErrEmptyFile
	}
	if len(raw) > MaxAvatarInputBytes {
		return AvatarResult{}, fmt.Errorf("%w: Picture must be 5 MB or smaller.", ErrAvatarTooBig)
	}
	var mime string
	switch {
	case isJPEG(raw):
		mime = "image/jpeg"
	case isPNG(raw):
		mime = "image/png"
	default:
		return AvatarResult{}, fmt.Errorf("%w: Profile picture must be a JPEG or PNG image.", ErrUnsupportedMedia)
	}

	release, err := acquireDecode(ctx)
	if err != nil {
		return AvatarResult{}, err
	}
	defer release()

	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return AvatarResult{}, fmt.Errorf("%w: invalid image header", ErrUnsupportedMedia)
	}
	pixels := int64(cfg.Width) * int64(cfg.Height)
	if cfg.Width <= 0 || cfg.Height <= 0 || pixels > MaxPixels || cleaningBytes(raw, mime, pixels, cfg.ColorModel) > MaxDecodedBytes {
		return AvatarResult{}, fmt.Errorf("%w: Picture dimensions are too large.", ErrImageTooLarge)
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
		return AvatarResult{}, fmt.Errorf("%w: corrupt image data", ErrUnsupportedMedia)
	}
	if orient > 1 {
		img = applyOrientation(img, orient)
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	side := w
	if h < side {
		side = h
	}
	if side <= 0 {
		return AvatarResult{}, fmt.Errorf("%w: invalid image bounds", ErrUnsupportedMedia)
	}
	ox := b.Min.X + (w-side)/2
	oy := b.Min.Y + (h-side)/2

	dst := image.NewRGBA(image.Rect(0, 0, AvatarDim, AvatarDim))
	// Background fill (#111f38) used when compositing transparent PNG avatars.
	const bgR, bgG, bgB uint32 = 0x11 << 8, 0x1f << 8, 0x38 << 8
	for y := 0; y < AvatarDim; y++ {
		y0 := oy + y*side/AvatarDim
		y1 := oy + (y+1)*side/AvatarDim
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < AvatarDim; x++ {
			x0 := ox + x*side/AvatarDim
			x1 := ox + (x+1)*side/AvatarDim
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var sumR, sumG, sumB, count uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					r, g, b, a := img.At(sx, sy).RGBA()
					if a < 0xffff {
						inv := 0xffff - a
						r = r + (bgR*inv)/0xffff
						g = g + (bgG*inv)/0xffff
						b = b + (bgB*inv)/0xffff
					}
					sumR += uint64(r)
					sumG += uint64(g)
					sumB += uint64(b)
					count++
				}
			}
			off := dst.PixOffset(x, y)
			dst.Pix[off+0] = uint8((sumR / count) >> 8)
			dst.Pix[off+1] = uint8((sumG / count) >> 8)
			dst.Pix[off+2] = uint8((sumB / count) >> 8)
			dst.Pix[off+3] = 0xff
		}
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 86}); err != nil {
		return AvatarResult{}, fmt.Errorf("encode avatar: %w", err)
	}
	if out.Len() > MaxAvatarOutputBytes {
		out.Reset()
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 72}); err != nil {
			return AvatarResult{}, fmt.Errorf("encode avatar: %w", err)
		}
	}
	return AvatarResult{
		MIME:   "image/jpeg",
		Ext:    ".jpg",
		Data:   out.Bytes(),
		Width:  AvatarDim,
		Height: AvatarDim,
	}, nil
}
