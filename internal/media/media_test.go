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
