// Package giphy validates GIPHY GIF references and settings for browser-direct
// GIF search. Requests and media go straight from browsers to GIPHY; the server
// stores only the server's key/rating setting and each message's GIPHY id plus
// an optional sender-supplied description. Media URLs are never stored.
package giphy

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// ProviderGiphy is the canonical provider tag stored on GIF attachments.
	ProviderGiphy = "giphy"

	// RatingG is the default and safest rating; RatingPG may be opted into by a server owner.
	RatingG  = "g"
	RatingPG = "pg"

	// MaxAPIKeyLen bounds the stored GIPHY API key length.
	MaxAPIKeyLen = 128

	// MaxTitleRunes bounds the cleaned sender-supplied description stored alongside a GIF id.
	MaxTitleRunes = 100
)

var externalIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// GIF holds the minimal reference stored for a GIF message attachment:
// provider ("giphy"), GIPHY's id, and an optional cleaned sender description.
// Media URLs are never stored; readers resolve ids directly with GIPHY under
// the server's configured rating.
type GIF struct {
	Provider   string `json:"provider"`
	ExternalID string `json:"externalId"`
	Title      string `json:"title,omitempty"`
}

// Config is the per-server GIPHY configuration exposed to authenticated server
// members so browsers can query GIPHY directly without proxying through this server.
type Config struct {
	Enabled bool   `json:"enabled"`
	APIKey  string `json:"apiKey,omitempty"`
	Rating  string `json:"rating"`
}

// ValidRating normalizes a requested rating to "pg" when explicitly set, and
// "g" for every other value (including empty or looser ratings).
func ValidRating(r string) string {
	if strings.EqualFold(strings.TrimSpace(r), RatingPG) {
		return RatingPG
	}
	return RatingG
}

// IsRatingAllowed reports whether an item's GIPHY rating fits within the
// server's configured maximum rating ("g" allows only "g"; "pg" allows "g" or "pg").
func IsRatingAllowed(itemRating, maxRating string) bool {
	item := strings.ToLower(strings.TrimSpace(itemRating))
	if item == RatingG {
		return true
	}
	return item == RatingPG && ValidRating(maxRating) == RatingPG
}

// CleanTitle strips control characters, bidi override/isolate codepoints, and
// collapses whitespace onto a single line capped at MaxTitleRunes runes.
func CleanTitle(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if isUnsafeRune(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > MaxTitleRunes {
		runes := []rune(out)
		out = strings.TrimSpace(string(runes[:MaxTitleRunes]))
	}
	return out
}

func isUnsafeRune(r rune) bool {
	if unicode.IsControl(r) {
		return true
	}
	// Strip Unicode bidi formatting/override controls (U+202A..U+202E, U+2066..U+2069, U+200E..U+200F, U+061C).
	switch r {
	case 0x061C, 0x200E, 0x200F:
		return true
	}
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

// ValidateGIF checks that a GIF attachment references GIPHY only and uses a
// valid GIPHY id, then cleans the optional sender description.
func ValidateGIF(in GIF) (GIF, error) {
	prov := strings.ToLower(strings.TrimSpace(in.Provider))
	if prov == "" {
		prov = ProviderGiphy
	}
	if prov != ProviderGiphy {
		return GIF{}, errors.New("unsupported GIF provider")
	}

	id := strings.TrimSpace(in.ExternalID)
	if !externalIDRe.MatchString(id) {
		return GIF{}, errors.New("invalid GIPHY id")
	}

	return GIF{
		Provider:   ProviderGiphy,
		ExternalID: id,
		Title:      CleanTitle(in.Title),
	}, nil
}

// FormatForAgent renders a GIF attachment as framed sender-supplied text for
// agent clients (never presenting sender words as GIPHY's verified label).
func FormatForAgent(title string) string {
	clean := CleanTitle(title)
	if clean == "" {
		return "GIF (no description from sender)"
	}
	return "GIF, described by the sender as: " + clean
}
