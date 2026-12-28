package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"runtime"
	"strings"
	"testing"
)

// makeJPEGWithEXIF builds a real JPEG (40x20) containing an APP1 Exif segment
// with Orientation=6 (90 CW) and an embedded GPS/location string.
func makeJPEGWithEXIF(t *testing.T, secret string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{R: 210, G: 140, B: 80, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	jb := raw.Bytes()
	// Build a minimal valid little-endian TIFF Exif APP1 payload with Orientation=6 + secret ASCII tag.
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))
	// IFD0: 2 entries (Orientation=0x0112, ImageDescription=0x010E)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2))
	// Entry 1: Orientation = 6 (SHORT, count 1, value 6)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(6))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0))
	// Entry 2: ImageDescription (ASCII, offset right after IFD = 8 + 2 + 24 + 4 = 38)
	secBytes := append([]byte(secret), 0)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x010E))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(len(secBytes)))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(38))
	// Next IFD = 0
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	tiff.Write(secBytes)

	app1Body := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(jb[:2]) // SOI 0xFF 0xD8
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(app1Body)+2))
	out.Write(app1Body)
	out.Write(jb[2:])
	return out.Bytes()
}

func makePNGWithText(t *testing.T, secret string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 24))
	img.Set(0, 0, color.RGBA{R: 50, G: 120, B: 200, A: 255})
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	pb := raw.Bytes()
	// Inject a tEXt chunk right before IEND (last 12 bytes).
	textData := append([]byte("Location\x00"), []byte(secret)...)
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(textData)))
	chunk.WriteString("tEXt")
	chunk.Write(textData)
	crc := crc32.ChecksumIEEE(append([]byte("tEXt"), textData...))
	_ = binary.Write(&chunk, binary.BigEndian, crc)

	var out bytes.Buffer
	out.Write(pb[:len(pb)-12])
	out.Write(chunk.Bytes())
	out.Write(pb[len(pb)-12:])
	return out.Bytes()
}

func makeAnimatedGIFWithComment(t *testing.T, secret string) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White, color.RGBA{R: 220, G: 60, B: 40, A: 255}}
	g := &gif.GIF{Delay: []int{10, 15, 20}}
	for i := 0; i < 3; i++ {
		fr := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
		fr.SetColorIndex(i, i, 2)
		g.Image = append(g.Image, fr)
	}
	var raw bytes.Buffer
	if err := gif.EncodeAll(&raw, g); err != nil {
		t.Fatalf("gif.EncodeAll: %v", err)
	}
	gb := raw.Bytes()
	// Insert GIF comment extension (0x21 0xFE <len> <bytes> 0x00) before trailer (0x3B).
	var out bytes.Buffer
	out.Write(gb[:len(gb)-1])
	out.Write([]byte{0x21, 0xFE, byte(len(secret))})
	out.WriteString(secret)
	out.WriteByte(0x00)
	out.WriteByte(0x3B)
	return out.Bytes()
}

// makePixelBombPNG crafts a tiny valid PNG header claiming 16000x16000 pixels.
func makePixelBombPNG() []byte {
	var b bytes.Buffer
	b.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], 16000)
	binary.BigEndian.PutUint32(ihdr[4:8], 16000)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	_ = binary.Write(&b, binary.BigEndian, uint32(13))
	b.WriteString("IHDR")
	b.Write(ihdr[:])
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr[:]...))
	_ = binary.Write(&b, binary.BigEndian, crc)
	return b.Bytes()
}

func TestCleanJPEGStripsEXIFAndRotates(t *testing.T) {
	secret := "GPS-40.1234N-111.5678W-HOME"
	raw := makeJPEGWithEXIF(t, secret)
	if !bytes.Contains(raw, []byte(secret)) {
		t.Fatal("test fixture missing secret")
	}
	res, err := Process(context.Background(), "photo.jpg", raw)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if res.Kind != "image" || res.MIME != "image/jpeg" {
		t.Fatalf("got kind=%q mime=%q", res.Kind, res.MIME)
	}
	// Orientation 6 rotates 40x20 -> 20x40.
	if res.Width != 20 || res.Height != 40 {
		t.Fatalf("expected rotated 20x40, got %dx%d", res.Width, res.Height)
	}
	if bytes.Contains(res.Data, []byte(secret)) || bytes.Contains(res.Data, []byte("Exif")) {
		t.Fatal("cleaned JPEG still contains EXIF or secret bytes")
	}
	if len(res.ThumbData) == 0 {
		t.Fatal("expected thumbnail bytes for JPEG")
	}
}

func TestCleanPNGStripsMetadata(t *testing.T) {
	secret := "HOME-COORDS-PNG"
	raw := makePNGWithText(t, secret)
	res, err := Process(context.Background(), "sketch.png", raw)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if res.Kind != "image" || res.MIME != "image/png" {
		t.Fatalf("got kind=%q mime=%q", res.Kind, res.MIME)
	}
	if bytes.Contains(res.Data, []byte(secret)) || bytes.Contains(res.Data, []byte("tEXt")) {
		t.Fatal("cleaned PNG still contains metadata")
	}
}

func TestCleanAnimatedGIFPreservesFramesAndStripsComments(t *testing.T) {
	secret := "GIF-LOCATION-SECRET"
	raw := makeAnimatedGIFWithComment(t, secret)
	res, err := Process(context.Background(), "wave.gif", raw)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if res.Kind != "image" || res.MIME != "image/gif" {
		t.Fatalf("got kind=%q mime=%q", res.Kind, res.MIME)
	}
	if bytes.Contains(res.Data, []byte(secret)) {
		t.Fatal("cleaned GIF still contains comment secret")
	}
	decoded, err := gif.DecodeAll(bytes.NewReader(res.Data))
	if err != nil {
		t.Fatalf("gif.DecodeAll: %v", err)
	}
	if len(decoded.Image) != 3 {
		t.Fatalf("expected 3 frames, got %d", len(decoded.Image))
	}
	if len(res.ThumbData) != 0 {
		t.Fatal("animated GIF should not generate static thumb so animation plays")
	}
}

func TestPixelBombRejected(t *testing.T) {
	bomb := makePixelBombPNG()
	_, err := Process(context.Background(), "bomb.png", bomb)
	if !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected ErrImageTooLarge, got %v", err)
	}
}

func TestRefusesHEICMovVoiceMemoEvenRenamedToBin(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"iphone.heic", []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c', 0, 0, 0, 0}},
		{"iphone.bin", []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c', 0, 0, 0, 0}},
		{"clip.mov", []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'q', 't', ' ', ' ', 0, 0, 0, 0}},
		{"clip.bin", []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'q', 't', ' ', ' ', 0, 0, 0, 0}},
		{"memo.m4a", []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' ', 0, 0, 0, 0}},
		{"memo.bin", []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'M', '4', 'A', ' ', 0, 0, 0, 0}},
		{"scan.tif", []byte{'I', 'I', 42, 0, 8, 0, 0, 0}},
		{"raw.bin", []byte{0x00, 0x01, 0x02, 0x03, 0xff, 0xfe, 0x00}},
	}
	for _, tc := range cases {
		_, err := Process(context.Background(), tc.name, tc.data)
		if !errors.Is(err, ErrUnsupportedMedia) {
			t.Errorf("%s: expected ErrUnsupportedMedia, got %v", tc.name, err)
		}
		if strings.HasPrefix(tc.name, "iphone.") && !strings.Contains(err.Error(), "Settings, Camera, Formats, Most Compatible") {
			t.Errorf("%s: expected helpful iPhone setting hint, got %q", tc.name, err.Error())
		}
	}
}

func TestAllowedFilesAndNeverInlineSVG(t *testing.T) {
	pdf, err := Process(context.Background(), "doc.pdf", []byte("%PDF-1.7\n1 0 obj\n"))
	if err != nil || pdf.Kind != "file" || pdf.MIME != "application/pdf" || !pdf.HiddenDataWarning {
		t.Fatalf("pdf: got %+v err=%v", pdf, err)
	}
	zipf, err := Process(context.Background(), "notes.docx", []byte{'P', 'K', 3, 4, 20, 0, 0, 0})
	if err != nil || zipf.Kind != "file" || zipf.MIME != "application/zip" || !zipf.HiddenDataWarning {
		t.Fatalf("zip: got %+v err=%v", zipf, err)
	}
	txt, err := Process(context.Background(), "log.txt", []byte("plain utf8 text\nline 2\n"))
	if err != nil || txt.Kind != "file" || txt.MIME != "text/plain; charset=utf-8" || txt.HiddenDataWarning {
		t.Fatalf("txt: got %+v err=%v", txt, err)
	}
	svg, err := Process(context.Background(), "pic.svg", []byte("<svg xmlns='http://www.w3.org/2000/svg'><script>alert(1)</script></svg>"))
	if err != nil {
		t.Fatalf("svg: %v", err)
	}
	if svg.Kind != "file" {
		t.Fatalf("SVG must NEVER be kind=image, got %q", svg.Kind)
	}
}

func TestSanitizeName(t *testing.T) {
	got := SanitizeName("../dir/photo_\u202egpj.exe \"[bad]\"\n")
	if strings.ContainsAny(got, `/\"'[]`+"\n\u202e") {
		t.Fatalf("unsafe chars survived: %q", got)
	}
	if got == "" {
		t.Fatal("empty sanitized name")
	}
}

func make16BitPNGHeader(w, h uint32) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 16 // 16-bit depth
	ihdr[9] = 6  // RGBA
	_ = binary.Write(&b, binary.BigEndian, uint32(13))
	b.WriteString("IHDR")
	b.Write(ihdr[:])
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr[:]...))
	_ = binary.Write(&b, binary.BigEndian, crc)
	return b.Bytes()
}

func TestPNG16OverByteLimitRejected(t *testing.T) {
	// 4900x4900 16-bit RGBA: under the pixel limit, but 2 * 24 MP * 8 B = 384 MB to clean.
	hdr := make16BitPNGHeader(4900, 4900)
	_, err := Process(context.Background(), "wide16.png", hdr)
	if !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected ErrImageTooLarge for 16-bit 4900x4900 PNG, got %v", err)
	}
}

func TestGIFBlockWalkerStripsAppExtAndKeepsLoop(t *testing.T) {
	pal := color.Palette{color.Black, color.White}
	g := &gif.GIF{Delay: []int{10, 10}, LoopCount: 0}
	for i := 0; i < 2; i++ {
		fr := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
		fr.SetColorIndex(i, i, 1)
		g.Image = append(g.Image, fr)
	}
	var raw bytes.Buffer
	if err := gif.EncodeAll(&raw, g); err != nil {
		t.Fatalf("gif.EncodeAll: %v", err)
	}
	gb := raw.Bytes()
	// Inject XMP Application Extension + Comment Extension before trailer (0x3B).
	xmp := "XMP-SECRET-GPS-DATA"
	var out bytes.Buffer
	out.Write(gb[:len(gb)-1])
	out.Write([]byte{0x21, 0xFF, 11})
	out.WriteString("XMP DataXMP")
	out.WriteByte(byte(len(xmp)))
	out.WriteString(xmp)
	out.WriteByte(0x00)
	out.Write([]byte{0x21, 0xFE, 6})
	out.WriteString("SECRET")
	out.WriteByte(0x00)
	out.WriteByte(0x3B)

	res, err := Process(context.Background(), "loop.gif", out.Bytes())
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if bytes.Contains(res.Data, []byte(xmp)) || bytes.Contains(res.Data, []byte("SECRET")) || bytes.Contains(res.Data, []byte("XMP DataXMP")) {
		t.Fatal("cleaned GIF retained XMP or comment extension")
	}
	if !bytes.Contains(res.Data, []byte("NETSCAPE2.0")) {
		t.Fatal("cleaned GIF dropped NETSCAPE2.0 loop extension")
	}
}

func TestGIFBombRejectedBeforeDecodingFrames(t *testing.T) {
	// 40 valid 7000x7000 frame descriptors with minimal 2-byte LZW payload (tiny file, huge decoded footprint).
	// Wait: use 40 frames claiming 4000x4000 so total = 640 MP (>> 80 MP) with zero decoding!
	var b bytes.Buffer
	b.WriteString("GIF89a")
	_ = binary.Write(&b, binary.LittleEndian, uint16(4000))
	_ = binary.Write(&b, binary.LittleEndian, uint16(4000))
	b.Write([]byte{0x80, 0, 0})       // GCT flag=1, size=0 -> 2 colors (6 bytes)
	b.Write([]byte{0, 0, 0, 255, 255, 255})
	for i := 0; i < 40; i++ {
		b.WriteByte(0x2C)
		_ = binary.Write(&b, binary.LittleEndian, uint16(0))
		_ = binary.Write(&b, binary.LittleEndian, uint16(0))
		_ = binary.Write(&b, binary.LittleEndian, uint16(4000))
		_ = binary.Write(&b, binary.LittleEndian, uint16(4000))
		b.WriteByte(0x00)       // no LCT
		b.Write([]byte{0x02, 0x02, 0x4C, 0x01, 0x00}) // tiny LZW sub-block + terminator
	}
	b.WriteByte(0x3B)

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, err := Process(context.Background(), "bomb.gif", b.Bytes())
	runtime.ReadMemStats(&m1)
	if !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("expected ErrImageTooLarge, got %v", err)
	}
	allocMB := (m1.TotalAlloc - m0.TotalAlloc) >> 20
	if allocMB > 20 {
		t.Fatalf("GIF bomb allocated %d MB before rejection (expected < 20 MB without DecodeAll)", allocMB)
	}
}

func Test12MPPhonePhotoPassesUnder250MB(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4000, 3000))
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	jb := raw.Bytes()
	// Add Orientation=6 EXIF segment to exercise rotation peak memory too.
	ex := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(ex)+2))
	withExif := make([]byte, 0, len(jb)+len(seg)+len(ex))
	withExif = append(withExif, jb[:2]...)
	withExif = append(withExif, seg...)
	withExif = append(withExif, ex...)
	withExif = append(withExif, jb[2:]...)
	img = nil
	raw.Reset()
	runtime.GC()

	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	res, err := Process(context.Background(), "phone12mp.jpg", withExif)
	runtime.ReadMemStats(&m1)
	if err != nil {
		t.Fatalf("12 MP phone photo must pass, got %v", err)
	}
	if res.Width != 3000 || res.Height != 4000 {
		t.Fatalf("expected rotated 3000x4000, got %dx%d", res.Width, res.Height)
	}
	peakDeltaMB := (m1.HeapAlloc - m0.HeapAlloc) >> 20
	if m1.HeapAlloc < m0.HeapAlloc {
		peakDeltaMB = 0
	}
	allocMB := (m1.TotalAlloc - m0.TotalAlloc) >> 20
	t.Logf("12 MP rotated JPEG: TotalAlloc=%d MB, HeapDelta=%d MB, HeapInuse=%d MB", allocMB, peakDeltaMB, m1.HeapInuse>>20)
	if allocMB > 250 {
		t.Fatalf("12 MP rotated JPEG allocated %d MB (> 250 MB)", allocMB)
	}
}
