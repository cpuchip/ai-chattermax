package giphy

import (
	"strings"
	"testing"
)

func TestValidateGIF(t *testing.T) {
	got, err := ValidateGIF(GIF{
		Provider:   "giphy",
		ExternalID: "3o7aD2saalBwwftBIY",
		Title:      "  Happy Cat \u202e\n\x00GIF  ",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Provider != "giphy" {
		t.Errorf("provider = %q, want giphy", got.Provider)
	}
	if got.ExternalID != "3o7aD2saalBwwftBIY" {
		t.Errorf("externalId = %q", got.ExternalID)
	}
	if strings.ContainsAny(got.Title, "\x00\n\u202e") || got.Title != "Happy Cat GIF" {
		t.Errorf("title not cleaned: %q", got.Title)
	}

	// Title must be capped at 100 runes (MaxTitleRunes).
	longTitle := strings.Repeat("x", 150)
	gotLong, err := ValidateGIF(GIF{ExternalID: "abc123", Title: longTitle})
	if err != nil {
		t.Fatalf("unexpected error on long title: %v", err)
	}
	if len([]rune(gotLong.Title)) != MaxTitleRunes || MaxTitleRunes != 100 {
		t.Errorf("title len = %d (MaxTitleRunes=%d), want 100", len([]rune(gotLong.Title)), MaxTitleRunes)
	}

	// Empty provider defaults to giphy; any other provider rejected.
	if _, err := ValidateGIF(GIF{ExternalID: "abc123", Title: "Wave"}); err != nil {
		t.Errorf("empty provider should default to giphy: %v", err)
	}
	if _, err := ValidateGIF(GIF{Provider: "tenor", ExternalID: "abc123", Title: "Wave"}); err == nil {
		t.Error("expected non-giphy provider to fail")
	}

	badIDs := []string{"", "has space", "../evil", "https://media.giphy.com/abc.gif", strings.Repeat("a", 65)}
	for _, id := range badIDs {
		if _, err := ValidateGIF(GIF{ExternalID: id, Title: "Bad"}); err == nil {
			t.Errorf("expected externalId %q to be rejected", id)
		}
	}
}

func TestValidRatingAndAllowed(t *testing.T) {
	cases := map[string]string{
		"":        "g",
		"g":       "g",
		"G":       "g",
		"pg":      "pg",
		"PG":      "pg",
		"pg-13":   "g",
		"r":       "g",
		"y":       "g",
		"unrated": "g",
	}
	for in, want := range cases {
		if got := ValidRating(in); got != want {
			t.Errorf("ValidRating(%q) = %q, want %q", in, got, want)
		}
	}

	if !IsRatingAllowed("g", "g") || !IsRatingAllowed("y", "g") || !IsRatingAllowed("y", "pg") {
		t.Error("y and g must be allowed under g and pg")
	}
	if IsRatingAllowed("pg", "g") {
		t.Error("pg must not be allowed under g")
	}
	if IsRatingAllowed("pg-13", "pg") {
		t.Error("pg-13 must not be allowed under pg")
	}
	if !IsRatingAllowed("g", "pg") || !IsRatingAllowed("pg", "pg") {
		t.Error("g and pg must be allowed under pg")
	}
	if IsRatingAllowed("r", "pg") || IsRatingAllowed("", "g") {
		t.Error("r and empty rating must not be allowed")
	}
}

func TestFormatForAgent(t *testing.T) {
	want := "GIF, described by the sender as: Happy Cat"
	if got := FormatForAgent("Happy Cat"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := FormatForAgent("  \u202e\n\u200b\U000E0061"); got != "GIF (no description from sender)" {
		t.Errorf("got %q", got)
	}
}
