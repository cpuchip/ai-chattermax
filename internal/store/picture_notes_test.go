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

func TestSpotRegionLabel(t *testing.T) {
	cases := []struct {
		x, y float64
		want string
	}{
		{10, 10, "top left"},
		{50, 10, "top center"},
		{90, 10, "top right"},
		{15, 50, "left middle"},
		{50, 50, "center"},
		{85, 50, "right middle"},
		{20, 85, "bottom left"},
		{50, 85, "bottom center"},
		{80, 85, "bottom right"},
	}
	for _, tc := range cases {
		if got := SpotRegionLabel(tc.x, tc.y); got != tc.want {
			t.Fatalf("SpotRegionLabel(%v, %v) = %q, want %q", tc.x, tc.y, got, tc.want)
		}
	}
	if !IsValidUUID("11111111-2222-3333-4444-555555555555") || IsValidUUID("not-a-uuid") || IsValidUUID("") {
		t.Fatal("IsValidUUID failed")
	}
}
