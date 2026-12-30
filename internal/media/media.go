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
	"image/color"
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
	// MaxPixels passes the 24 megapixel photos newer phones take by default.
	MaxPixels = 25_000_000
	// MaxDecodedBytes caps what a picture needs in memory while it is cleaned,
	// estimated from its header before anything is unpacked. Pixels alone say too
	// little: a progressive JPEG with full colour needs three times as much as an
	// ordinary phone photo of the same size. Measured in a 512 MB container with
	// GOMEMLIMIT=400MiB; see cleaningBytes.
	MaxDecodedBytes = 300_000_000
	// MaxGIFPixels caps the logical screen and per-frame dimensions of a GIF.
	MaxGIFPixels = 12_000_000
	// MaxGIFFrames caps animated GIF frame count read from block headers.
	MaxGIFFrames = 150
	// MaxGIFTotalPixels caps total pixels summed across all GIF frame headers.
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
	if isHEIC(raw) {
		return Result{}, fmt.Errorf("%w: this photo format can't have its location removed here. On iPhone: Settings, Camera, Formats, Most Compatible to save photos as JPEG", ErrUnsupportedMedia)
	}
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

// HasHiddenDataWarning reports whether server-sniffed MIME types carry hidden
// metadata that Process cannot strip (PDF and ZIP/Office containers).
func HasHiddenDataWarning(mime string) bool {
	return mime == "application/pdf" || mime == "application/zip"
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
	pixels := int64(cfg.Width) * int64(cfg.Height)
	if cfg.Width <= 0 || cfg.Height <= 0 || pixels > MaxPixels {
		return Result{}, fmt.Errorf("%w: image is %dx%d (max 25 megapixels; please resize smaller)", ErrImageTooLarge, cfg.Width, cfg.Height)
	}
	if cleaningBytes(raw, mime, pixels, cfg.ColorModel) > MaxDecodedBytes {
		return Result{}, fmt.Errorf("%w: this kind of image needs too much memory to clean at %dx%d; please resize smaller or save it as an ordinary JPEG", ErrImageTooLarge, cfg.Width, cfg.Height)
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
		rotated := applyOrientation(img, orient)
		img = rotated // drop reference to unturned image before encoding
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

// cleaningBytes estimates the memory needed to decode, turn and re-encode an
// image: the decoded planes, the coefficients a progressive JPEG keeps until its
// last scan (four bytes per sample), and the RGBA copy a turned photo needs.
func cleaningBytes(raw []byte, mime string, pixels int64, cm color.Model) int64 {
	if mime != "image/jpeg" {
		if cm == color.RGBA64Model || cm == color.NRGBA64Model || cm == color.Gray16Model {
			return 2 * 8 * pixels
		}
		return 2 * 4 * pixels
	}
	perSample, samples16 := int64(5), int64(4*16) // unknown header: the costliest kind
	for pos := 2; pos+4 <= len(raw) && raw[pos] == 0xFF; {
		m := raw[pos+1]
		if m == 0xFF { // fill byte
			pos++
			continue
		}
		if m == 0 || m >= 0xD0 && m <= 0xD9 {
			break // no length behind these: the decoder reads on elsewhere than this loop would
		}
		seg := raw[pos+4:]
		if m >= 0xC0 && m <= 0xC2 && len(seg) >= 6 && len(seg) >= 6+3*int(seg[5]) {
			if m != 0xC2 {
				perSample = 1
			}
			var hMax, vMax, sum int64 = 1, 1, 0
			for c := range int(seg[5]) {
				h, v := int64(seg[7+3*c]>>4), int64(seg[7+3*c]&15)
				hMax, vMax, sum = max(hMax, h), max(vMax, v), sum+h*v
			}
			samples16 = sum * 16 / (hMax * vMax)
			break
		}
		pos += 2 + int(binary.BigEndian.Uint16(raw[pos+2:]))
	}
	return pixels*samples16/16*perSample + 4*pixels
}

func processGIF(ctx context.Context, name string, raw []byte) (Result, error) {
	release, err := acquireDecode(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()

	// Clean GIF block-by-block without calling gif.DecodeAll, so a small
	// compressed GIF with huge or numerous frames cannot spike memory.
	clean, width, height, frames, err := cleanGIFBlocks(raw)
	if err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(clean)

	// Static GIF gets a thumbnail decoded safely from the first frame only.
	// Animated GIF (>1 frame) leaves ThumbData empty so animation plays directly.
	var thumb []byte
	var thumbMIME string
	if frames == 1 {
		if first, derr := gif.Decode(bytes.NewReader(clean)); derr == nil {
			thumb, thumbMIME = makeThumb(first, "image/png")
		}
	}
	return Result{
		Kind:      "image",
		MIME:      "image/gif",
		Name:      name,
		Data:      clean,
		ThumbData: thumb,
		ThumbMIME: thumbMIME,
		Width:     width,
		Height:    height,
		SHA256:    hex.EncodeToString(sum[:]),
	}, nil
}

// cleanGIFBlocks walks a GIF87a/GIF89a byte stream without decoding image data,
// enforces screen/frame dimension, frame count, and total pixel limits, drops
// comment/plain-text/non-loop application extensions, and preserves NETSCAPE2.0
// / ANIMEXTS1.0 loop extensions plus Graphic Control Extensions verbatim.
func cleanGIFBlocks(raw []byte) ([]byte, int, int, int, error) {
	return cleanGIFBlocksWithLimits(raw, MaxGIFPixels, MaxGIFFrames, MaxGIFTotalPixels, 0)
}

// cleanGIFBlocksWithLimits walks a GIF87a/GIF89a byte stream without decoding
// image data, enforces dimension/frame/pixel limits, drops comment/plain-text/
// non-loop application extensions, and preserves NETSCAPE2.0/ANIMEXTS1.0 loop
// extensions plus Graphic Control Extensions verbatim. When maxDim > 0, both
// width and height of the logical screen and every frame must be <= maxDim.
func cleanGIFBlocksWithLimits(raw []byte, maxPixels int64, maxFrames int, maxTotalPixels int64, maxDim int) ([]byte, int, int, int, error) {
	if len(raw) < 13 || (!bytes.Equal(raw[:6], []byte("GIF87a")) && !bytes.Equal(raw[:6], []byte("GIF89a"))) {
		return nil, 0, 0, 0, fmt.Errorf("%w: invalid GIF header", ErrUnsupportedMedia)
	}
	w := int(binary.LittleEndian.Uint16(raw[6:8]))
	h := int(binary.LittleEndian.Uint16(raw[8:10]))
	if maxDim > 0 && (w > maxDim || h > maxDim) {
		return nil, 0, 0, 0, fmt.Errorf("%w: GIF is %dx%d (max %dx%d px)", ErrImageTooLarge, w, h, maxDim, maxDim)
	}
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxPixels {
		return nil, 0, 0, 0, fmt.Errorf("%w: GIF is %dx%d (max 12 megapixels)", ErrImageTooLarge, w, h)
	}
	packed := raw[10]
	pos := 13
	if packed&0x80 != 0 {
		gctBytes := 3 * (1 << ((packed & 0x07) + 1))
		if pos+gctBytes > len(raw) {
			return nil, 0, 0, 0, fmt.Errorf("%w: truncated GIF color table", ErrUnsupportedMedia)
		}
		pos += gctBytes
	}

	var out bytes.Buffer
	out.Grow(len(raw))
	out.Write(raw[:pos])

	frames := 0
	var totalPixels int64

	skipSubBlocks := func(start int, copyOut bool) (int, error) {
		p := start
		for {
			if p >= len(raw) {
				return 0, fmt.Errorf("%w: truncated GIF block", ErrUnsupportedMedia)
			}
			sz := int(raw[p])
			p++
			if sz == 0 {
				if copyOut {
					out.WriteByte(0)
				}
				return p, nil
			}
			if p+sz > len(raw) {
				return 0, fmt.Errorf("%w: truncated GIF sub-block", ErrUnsupportedMedia)
			}
			if copyOut {
				out.WriteByte(byte(sz))
				out.Write(raw[p : p+sz])
			}
			p += sz
		}
	}

	for {
		if pos >= len(raw) {
			return nil, 0, 0, 0, fmt.Errorf("%w: missing GIF trailer", ErrUnsupportedMedia)
		}
		intro := raw[pos]
		pos++
		switch intro {
		case 0x3B: // Trailer
			if frames == 0 {
				return nil, 0, 0, 0, fmt.Errorf("%w: GIF contains no frames", ErrUnsupportedMedia)
			}
			out.WriteByte(0x3B)
			return out.Bytes(), w, h, frames, nil

		case 0x2C: // Image Descriptor
			if pos+9 > len(raw) {
				return nil, 0, 0, 0, fmt.Errorf("%w: truncated GIF frame header", ErrUnsupportedMedia)
			}
			fw := int(binary.LittleEndian.Uint16(raw[pos+4 : pos+6]))
			fh := int(binary.LittleEndian.Uint16(raw[pos+6 : pos+8]))
			fp := raw[pos+8]
			if maxDim > 0 && (fw > maxDim || fh > maxDim) {
				return nil, 0, 0, 0, fmt.Errorf("%w: GIF frame is %dx%d (max %dx%d px)", ErrImageTooLarge, fw, fh, maxDim, maxDim)
			}
			if fw <= 0 || fh <= 0 || int64(fw)*int64(fh) > maxPixels {
				return nil, 0, 0, 0, fmt.Errorf("%w: GIF frame is %dx%d (max 12 megapixels)", ErrImageTooLarge, fw, fh)
			}
			frames++
			if frames > maxFrames {
				return nil, 0, 0, 0, fmt.Errorf("%w: GIF has more than %d frames", ErrImageTooLarge, maxFrames)
			}
			totalPixels += max(int64(w)*int64(h), int64(fw)*int64(fh))
			if totalPixels > maxTotalPixels {
				return nil, 0, 0, 0, fmt.Errorf("%w: animated GIF total pixels exceed limit", ErrImageTooLarge)
			}
			hdrEnd := pos + 9
			if fp&0x80 != 0 {
				lctBytes := 3 * (1 << ((fp & 0x07) + 1))
				if hdrEnd+lctBytes > len(raw) {
					return nil, 0, 0, 0, fmt.Errorf("%w: truncated GIF local color table", ErrUnsupportedMedia)
				}
				hdrEnd += lctBytes
			}
			if hdrEnd >= len(raw) {
				return nil, 0, 0, 0, fmt.Errorf("%w: missing GIF LZW byte", ErrUnsupportedMedia)
			}
			out.WriteByte(0x2C)
			out.Write(raw[pos : hdrEnd+1])
			nextPos, err := skipSubBlocks(hdrEnd+1, true)
			if err != nil {
				return nil, 0, 0, 0, err
			}
			pos = nextPos

		case 0x21: // Extension
			if pos >= len(raw) {
				return nil, 0, 0, 0, fmt.Errorf("%w: truncated GIF extension", ErrUnsupportedMedia)
			}
			label := raw[pos]
			pos++
			switch label {
			case 0xF9: // Graphic Control Extension (must be fixed 4-byte sub-block; keep verbatim)
				// exactly one sub-block: whatever stands behind it would be carried along unseen
				if pos+5 >= len(raw) || raw[pos] != 4 || raw[pos+5] != 0 {
					return nil, 0, 0, 0, fmt.Errorf("%w: invalid GIF graphic control block", ErrUnsupportedMedia)
				}
				out.WriteByte(0x21)
				out.WriteByte(0xF9)
				nextPos, err := skipSubBlocks(pos, true)
				if err != nil {
					return nil, 0, 0, 0, err
				}
				pos = nextPos
			case 0xFE: // Comment Extension (drop)
				nextPos, err := skipSubBlocks(pos, false)
				if err != nil {
					return nil, 0, 0, 0, err
				}
				pos = nextPos
			case 0x01: // Plain Text Extension: fixed 12-byte header block, then sub-blocks (drop)
				if pos >= len(raw) || raw[pos] != 12 {
					return nil, 0, 0, 0, fmt.Errorf("%w: invalid GIF plain text block", ErrUnsupportedMedia)
				}
				nextPos, err := skipSubBlocks(pos, false)
				if err != nil {
					return nil, 0, 0, 0, err
				}
				pos = nextPos
			case 0xFF: // Application Extension: keep NETSCAPE2.0 / ANIMEXTS1.0 loop count only
				if pos >= len(raw) || raw[pos] == 0 {
					return nil, 0, 0, 0, fmt.Errorf("%w: truncated GIF app extension", ErrUnsupportedMedia)
				}
				appLen := int(raw[pos])
				if appLen != 11 || pos+1+appLen > len(raw) {
					nextPos, err := skipSubBlocks(pos, false)
					if err != nil {
						return nil, 0, 0, 0, err
					}
					pos = nextPos
					continue
				}
				appID := raw[pos+1 : pos+1+appLen]
				loop := pos + 1 + appLen
				if (bytes.Equal(appID, []byte("NETSCAPE2.0")) || bytes.Equal(appID, []byte("ANIMEXTS1.0"))) &&
					loop+4 <= len(raw) && raw[loop] == 3 && raw[loop+1] == 1 {
					// only the loop count itself, not what may stand behind it
					out.Write([]byte{0x21, 0xFF, byte(appLen)})
					out.Write(appID)
					out.Write(raw[loop : loop+4])
					out.WriteByte(0)
				}
				nextPos, err := skipSubBlocks(loop, false)
				if err != nil {
					return nil, 0, 0, 0, err
				}
				pos = nextPos
			default:
				// Refuse unknown extension labels so image/gif and this walker cannot diverge.
				return nil, 0, 0, 0, fmt.Errorf("%w: unknown GIF extension 0x%02x", ErrUnsupportedMedia, label)
			}

		default:
			return nil, 0, 0, 0, fmt.Errorf("%w: invalid GIF block byte 0x%02x", ErrUnsupportedMedia, intro)
		}
	}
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
func isHEIC(b []byte) bool {
	if !isISOBMFF(b) {
		return false
	}
	switch string(b[8:12]) {
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs", "mif1", "msf1":
		return true
	default:
		return false
	}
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
	case 5: // mirrored, then 270 deg CW
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(y, x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
	case 7: // mirrored, then 90 deg CW
		dst := image.NewRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.Set(h-1-y, w-1-x, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return dst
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
