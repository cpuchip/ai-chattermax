// Package media validates uploaded channel attachments using a strict
// magic-byte allowlist, strips all EXIF/GPS/camera metadata from images before
// storage, guards against pixel bombs, and generates safe thumbnails.
package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxPixels caps decoded image size at 50 megapixels (~200 MB RGBA max)
	// before decoding so a tiny compressed file cannot OOM the server.
	MaxPixels = 50_000_000
	// MaxGIFFrames caps animated GIF frame count to bound decode memory/time.
	MaxGIFFrames = 300
	// MaxGIFTotalPixels caps total pixels across all GIF frames.
	MaxGIFTotalPixels = 80_000_000
	// ThumbMaxDim is the maximum width or height of a generated thumbnail.
	ThumbMaxDim = 480
)

var (
	// ErrUnsupportedMedia is returned when a file's magic bytes are not on the
	// strict allowlist (including HEIC, MOV, MP4, voice memos, TIFF, RAW, etc.).
	ErrUnsupportedMedia = errors.New("unsupported file type")
	// ErrImageTooLarge is returned when an image exceeds MaxPixels or frame limits.
	ErrImageTooLarge = errors.New("image dimensions exceed limit")
	// ErrEmptyFile is returned when an uploaded file has zero bytes.
	ErrEmptyFile = errors.New("file is empty")
)

// decodeSem enforces one image decode at a time so concurrent uploads cannot
// stack memory.
var decodeSem = make(chan struct{}, 1)

// Result is a cleaned, validated attachment ready to store.
type Result struct {
	Kind              string // "image" | "file"
	MIME              string // server-sniffed MIME
	Name              string // sanitized display filename
	Data              []byte // cleaned bytes to store
	ThumbData         []byte // optional thumbnail bytes (JPEG/PNG)
	ThumbMIME         string
	Width             int
	Height            int
	SHA256            string
	HiddenDataWarning bool // true for PDF and zip/Office containers
}

// Process validates raw bytes against the strict magic-byte allowlist, strips
// metadata from supported images (JPEG, PNG, animated GIF), and returns a
// storage-ready Result.
func Process(ctx context.Context, rawName string, raw []byte) (Result, error) {
	if len(raw) == 0 {
		return Result{}, ErrEmptyFile
	}
	name := SanitizeName(rawName)

	// 1. Supported images by magic bytes: JPEG, PNG, GIF.
	if isJPEG(raw) {
		return processRaster(ctx, name, raw, "image/jpeg")
	}
	if isPNG(raw) {
		return processRaster(ctx, name, raw, "image/png")
	}
	if isGIF(raw) {
		return processGIF(ctx, name, raw)
	}

	// 2. Explicitly refuse ISO-BMFF (HEIC, HEIF, AVIF, MOV, MP4, M4A voice memos),
	// TIFF/RAW, WebP (not decoded without external module), and unknown binary.
	if isISOBMFF(raw) || isTIFF(raw) || isWebP(raw) {
		return Result{}, fmt.Errorf("%w: this photo, video, or audio format can't have its location removed here; please save or share photos as JPEG or PNG", ErrUnsupportedMedia)
	}

	// 3. Allowed downloadable documents: PDF, zip/Office, valid UTF-8 text (no NUL).
	if isPDF(raw) {
		return fileResult(name, "application/pdf", raw, true), nil
	}
	if isZIP(raw) {
		return fileResult(name, "application/zip", raw, true), nil
	}
	if isValidUTF8Text(raw) {
		// Note: SVG and HTML are valid UTF-8 text; they are always kind="file"
		// (never inline) and served with Content-Disposition: attachment + nosniff.
		return fileResult(name, "text/plain; charset=utf-8", raw, false), nil
	}

	return Result{}, fmt.Errorf("%w: only JPEG, PNG, GIF, PDF, ZIP/Office, and plain UTF-8 text files are supported", ErrUnsupportedMedia)
}

func fileResult(name, mime string, data []byte, warn bool) Result {
	sum := sha256.Sum256(data)
	return Result{
		Kind:              "file",
		MIME:              mime,
		Name:              name,
		Data:              data,
		SHA256:            hex.EncodeToString(sum[:]),
		HiddenDataWarning: warn,
	}
}

func acquireDecode(ctx context.Context) (func(), error) {
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	select {
	case decodeSem <- struct{}{}:
		return func() {
			<-decodeSem
			cancel()
		}, nil
	case <-tctx.Done():
		cancel()
		return nil, tctx.Err()
	}
}

func processRaster(ctx context.Context, name string, raw []byte, mime string) (Result, error) {
	release, err := acquireDecode(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()

	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return Result{}, fmt.Errorf("%w: invalid image header", ErrUnsupportedMedia)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return Result{}, fmt.Errorf("%w: image is %dx%d (max 50 megapixels)", ErrImageTooLarge, cfg.Width, cfg.Height)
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
		return Result{}, fmt.Errorf("%w: corrupt image data", ErrUnsupportedMedia)
	}
	if orient > 1 {
		img = applyOrientation(img, orient)
	}

	// Re-encode from decoded pixels only — discards ALL EXIF/GPS, XMP, IPTC,
	// tEXt/iTXt/zTXt chunks, camera serials, and embedded thumbnails.
	var out bytes.Buffer
	if mime == "image/jpeg" {
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 88})
	} else {
		err = png.Encode(&out, img)
	}
	if err != nil {
		return Result{}, fmt.Errorf("re-encode image: %w", err)
	}

	b := img.Bounds()
	clean := out.Bytes()
	sum := sha256.Sum256(clean)

	thumb, thumbMIME := makeThumb(img, mime)
	return Result{
		Kind:      "image",
		MIME:      mime,
		Name:      name,
		Data:      clean,
		ThumbData: thumb,
		ThumbMIME: thumbMIME,
		Width:     b.Dx(),
		Height:    b.Dy(),
		SHA256:    hex.EncodeToString(sum[:]),
	}, nil
}

func processGIF(ctx context.Context, name string, raw []byte) (Result, error) {
	release, err := acquireDecode(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()

	cfg, err := gif.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return Result{}, fmt.Errorf("%w: invalid GIF header", ErrUnsupportedMedia)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return Result{}, fmt.Errorf("%w: GIF is %dx%d (max 50 megapixels)", ErrImageTooLarge, cfg.Width, cfg.Height)
	}

	g, err := gif.DecodeAll(bytes.NewReader(raw))
	if err != nil || len(g.Image) == 0 {
		return Result{}, fmt.Errorf("%w: corrupt GIF data", ErrUnsupportedMedia)
	}
	if len(g.Image) > MaxGIFFrames {
		return Result{}, fmt.Errorf("%w: GIF has %d frames (max %d)", ErrImageTooLarge, len(g.Image), MaxGIFFrames)
	}
	if int64(cfg.Width)*int64(cfg.Height)*int64(len(g.Image)) > MaxGIFTotalPixels {
		return Result{}, fmt.Errorf("%w: animated GIF total pixels exceed limit", ErrImageTooLarge)
	}

	// Re-encode with gif.EncodeAll — strips all comment and application metadata extensions.
	cleanGIF := &gif.GIF{
		Image:           g.Image,
		Delay:           g.Delay,
		LoopCount:       g.LoopCount,
		Disposal:        g.Disposal,
		Config:          g.Config,
		BackgroundIndex: g.BackgroundIndex,
	}
	var out bytes.Buffer
	if err := gif.EncodeAll(&out, cleanGIF); err != nil {
		return Result{}, fmt.Errorf("re-encode gif: %w", err)
	}
	clean := out.Bytes()
	sum := sha256.Sum256(clean)

	// Static GIF gets a thumbnail; animated GIF (>1 frame) leaves ThumbData empty so animation plays directly.
	var thumb []byte
	var thumbMIME string
	if len(g.Image) == 1 {
		thumb, thumbMIME = makeThumb(g.Image[0], "image/png")
	}
	return Result{
		Kind:      "image",
		MIME:      "image/gif",
		Name:      name,
		Data:      clean,
		ThumbData: thumb,
		ThumbMIME: thumbMIME,
		Width:     cfg.Width,
		Height:    cfg.Height,
		SHA256:    hex.EncodeToString(sum[:]),
	}, nil
}

func makeThumb(img image.Image, mime string) ([]byte, string) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	nw, nh := w, h
	if w > ThumbMaxDim || h > ThumbMaxDim {
		if w >= h {
			nw = ThumbMaxDim
			nh = max(1, h*ThumbMaxDim/w)
		} else {
			nh = ThumbMaxDim
			nw = max(1, w*ThumbMaxDim/h)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	// Fast bilinear downscale in stdlib (no external deps).
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + y*h/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + x*w/nw
			dst.Set(x, y, img.At(sx, sy))
		}
	}
	var buf bytes.Buffer
	if mime == "image/png" {
		if err := png.Encode(&buf, dst); err == nil {
			return buf.Bytes(), "image/png"
		}
	}
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err == nil {
		return buf.Bytes(), "image/jpeg"
	}
	return nil, ""
}

// SanitizeName cleans a user-supplied filename for display only (never used as a storage path).
func SanitizeName(raw string) string {
	// Strip path prefixes.
	s := raw
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if strings.ContainsRune(`"'[]/\`, r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 120 {
			break
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		return "file"
	}
	return out
}

// --- Magic-byte sniffers ----------------------------------------------------

func isJPEG(b []byte) bool { return len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF }
func isPNG(b []byte) bool {
	return len(b) >= 8 && bytes.Equal(b[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
}
func isGIF(b []byte) bool {
	return len(b) >= 6 && (bytes.Equal(b[:6], []byte("GIF87a")) || bytes.Equal(b[:6], []byte("GIF89a")))
}
func isWebP(b []byte) bool {
	return len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP"))
}
func isISOBMFF(b []byte) bool {
	return len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp"))
}
func isTIFF(b []byte) bool {
	return len(b) >= 4 && ((b[0] == 'I' && b[1] == 'I' && b[2] == 42 && b[3] == 0) ||
		(b[0] == 'M' && b[1] == 'M' && b[2] == 0 && b[3] == 42))
}
func isPDF(b []byte) bool { return len(b) >= 5 && bytes.Equal(b[:5], []byte("%PDF-")) }
func isZIP(b []byte) bool {
	return len(b) >= 4 && b[0] == 'P' && b[1] == 'K' && b[2] == 0x03 && b[3] == 0x04
}
func isValidUTF8Text(b []byte) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return false
	}
	return utf8.Valid(b)
}

// --- EXIF orientation reader & pixel rotator --------------------------------

func readJPEGEXIFOrientation(b []byte) int {
	if !isJPEG(b) {
		return 1
	}
	pos := 2
	for pos+4 <= len(b) {
		if b[pos] != 0xFF {
			return 1
		}
		marker := b[pos+1]
		if marker == 0xDA || marker == 0xD9 { // SOS or EOI
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(b[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(b) {
			return 1
		}
		if marker == 0xE1 && segLen > 8 && bytes.Equal(b[pos+4:pos+10], []byte("Exif\x00\x00")) {
			return parseTIFFOrientation(b[pos+10 : pos+2+segLen])
		}
		pos += 2 + segLen
	}
	return 1
}

func parseTIFFOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch {
	case t[0] == 'I' && t[1] == 'I':
		bo = binary.LittleEndian
	case t[0] == 'M' && t[1] == 'M':
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(t[2:4]) != 42 {
		return 1
	}
	ifdOff := int(bo.Uint32(t[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(t) {
		return 1
	}
	count := int(bo.Uint16(t[ifdOff : ifdOff+2]))
	for i := 0; i < count; i++ {
		e := ifdOff + 2 + i*12
		if e+12 > len(t) {
			break
		}
		if bo.Uint16(t[e:e+2]) == 0x0112 {
			v := int(bo.Uint16(t[e+8 : e+10]))
			if v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

func applyOrientation(src image.Image, orient int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	switch orient {
	case 3: // 180 deg
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 6: // 90 deg CW
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 8: // 270 deg CW (90 CCW)
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 2: // flip horizontal
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(w-1-x, y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 4: // flip vertical
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(x, h-1-y, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	default:
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
		return dst
	}
}
