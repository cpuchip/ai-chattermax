package giphy

import (
	"strings"
	"testing"
)

func TestIsAllowedMediaHost(t *testing.T) {
	allowed := []string{
		"media.giphy.com",
		"media0.giphy.com",
		"media1.giphy.com",
		"media2.giphy.com",
		"media3.giphy.com",
		"media4.giphy.com",
		"media9.giphy.com",
		"i.giphy.com",
		"MEDIA.GIPHY.COM",
	}
	for _, h := range allowed {
		if !IsAllowedMediaHost(h) {
			t.Errorf("expected host %q to be allowed", h)
		}
	}

	denied := []string{
		"",
		"giphy.com",
		"www.giphy.com",
		"api.giphy.com",
		"media.giphy.com.evil.example",
		"evil-media.giphy.com",
		"media10.giphy.com",
		"foo.media.giphy.com",
		"evil.example",
		"localhost",
		"127.0.0.1",
	}
	for _, h := range denied {
		if IsAllowedMediaHost(h) {
			t.Errorf("expected host %q to be denied", h)
		}
	}
}

func TestValidateGIF(t *testing.T) {
	okURL := "https://media2.giphy.com/media/v1.Y2lkPTc5MGI3NjEx/3o7aD2saalBwwftBIY/giphy.gif?cid=abc123&rid=giphy.gif"
	got, err := ValidateGIF(GIF{
		Provider:   "giphy",
		ExternalID: "3o7aD2saalBwwftBIY",
		Title:      "  Happy Cat \u202e\x00GIF  ",
		URL:        okURL,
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
	// Address must stay byte-for-byte unchanged (including query parameters).
	if got.URL != okURL {
		t.Errorf("url changed: got %q want %q", got.URL, okURL)
	}
	// Control chars and bidi overrides must be stripped from title.
	if strings.ContainsAny(got.Title, "\x00\u202e") || got.Title != "Happy Cat GIF" {
		t.Errorf("title not cleaned: %q", got.Title)
	}

	// Default provider allowed when omitted; any other provider rejected.
	if _, err := ValidateGIF(GIF{ExternalID: "abc123", Title: "Wave", URL: "https://i.giphy.com/abc123.gif"}); err != nil {
		t.Errorf("empty provider should default to giphy: %v", err)
	}
	if _, err := ValidateGIF(GIF{Provider: "tenor", ExternalID: "abc123", Title: "Wave", URL: "https://i.giphy.com/abc123.gif"}); err == nil {
		t.Error("expected non-giphy provider to fail")
	}

	badURLs := []string{
		"",
		"http://media.giphy.com/media/abc/giphy.gif",
		"https://media.giphy.com:8443/media/abc/giphy.gif",
		"https://user:pass@media.giphy.com/media/abc/giphy.gif",
		"https://media.giphy.com.evil.example/media/abc/giphy.gif",
		"https://evil.example/giphy.gif",
		"javascript:alert(1)",
		"data:image/gif;base64,R0lGODlh",
	}
	for _, u := range badURLs {
		if _, err := ValidateGIF(GIF{ExternalID: "abc123", Title: "Bad", URL: u}); err == nil {
			t.Errorf("expected URL %q to be rejected", u)
		}
	}

	badIDs := []string{"", "has space", "../evil", strings.Repeat("a", 65)}
	for _, id := range badIDs {
		if _, err := ValidateGIF(GIF{ExternalID: id, Title: "Bad", URL: "https://i.giphy.com/abc.gif"}); err == nil {
			t.Errorf("expected externalId %q to be rejected", id)
		}
	}
}

func TestValidRating(t *testing.T) {
	cases := map[string]string{
		"":       "g",
		"g":      "g",
		"G":      "g",
		"pg":     "pg",
		"PG":     "pg",
		"pg-13":  "g",
		"r":      "g",
		"y":      "g",
		"unrated": "g",
	}
	for in, want := range cases {
		if got := ValidRating(in); got != want {
			t.Errorf("ValidRating(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatForAgent(t *testing.T) {
	if got := FormatForAgent("Happy Cat"); got != "GIF: Happy Cat" {
		t.Errorf("got %q", got)
	}
	if got := FormatForAgent("  \u202e\n"); got != "GIF: (untitled)" {
		t.Errorf("got %q", got)
	}
}
