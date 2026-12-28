package store

import (
	"math"
	"testing"
)

func TestAllowedPictureNoteMIMEAndValidation(t *testing.T) {
	for _, okMime := range []string{"image/jpeg", "image/png", "image/gif", "IMAGE/PNG"} {
		if !AllowedPictureNoteMIME(okMime) {
			t.Fatalf("expected %q to be allowed", okMime)
		}
	}
	for _, badMime := range []string{"image/svg+xml", "application/pdf", "text/html", "", "image/webp"} {
		if AllowedPictureNoteMIME(badMime) {
			t.Fatalf("expected %q to be rejected (no SVG or non-raster)", badMime)
		}
	}
	if err := ValidatePictureNoteInput(50, 50, "Look at this corner"); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	for _, bad := range []struct {
		x, y float64
		body string
	}{
		{-1, 50, "neg x"},
		{101, 50, "over x"},
		{50, -0.1, "neg y"},
		{50, 100.1, "over y"},
		{math.NaN(), 50, "nan"},
		{50, math.Inf(1), "inf"},
		{50, 50, "   "},
	} {
		if err := ValidatePictureNoteInput(bad.x, bad.y, bad.body); err == nil {
			t.Fatalf("expected error for %+v", bad)
		}
	}
}
