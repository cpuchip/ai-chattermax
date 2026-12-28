// Package giphy validates GIPHY GIF attachments and settings for browser-direct
// GIF search. Requests and media go straight from browsers to GIPHY; the server
// stores only the server's key/rating setting and each message's id, title, and
// validated GIPHY media URL.
package giphy

import (
	"errors"
	"net/url"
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

	// MaxTitleRunes bounds the cleaned title stored alongside a GIF reference.
	MaxTitleRunes = 200

	// MaxURLLen bounds the stored GIPHY media URL length.
	MaxURLLen = 1024
)

var (
	// GIPHY serves GIF media from media.giphy.com, i.giphy.com, and media0..9.giphy.com.
	allowedHostRe = regexp.MustCompile(`^(?:media[0-9]?|i)\.giphy\.com$`)
	externalIDRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// GIF holds the minimal reference stored for a GIF message attachment:
// provider ("giphy"), GIPHY's id, cleaned title, and exact validated media URL.
type GIF struct {
	Provider   string `json:"provider"`
	ExternalID string `json:"externalId"`
	Title      string `json:"title"`
	URL        string `json:"url"`
}

// Config is the per-server GIPHY configuration exposed to server members so
// browsers can query GIPHY directly without proxying through this server.
type Config struct {
	Enabled bool   `json:"enabled"`
	APIKey  string `json:"apiKey,omitempty"`
	Rating  string `json:"rating"`
}

// IsAllowedMediaHost reports whether host is one of GIPHY's own media CDN hosts.
func IsAllowedMediaHost(host string) bool {
	return allowedHostRe.MatchString(strings.ToLower(strings.TrimSpace(host)))
}

// ValidRating normalizes a requested rating to "pg" when explicitly set, and
// "g" for every other value (including empty or stricter/looser inputs).
func ValidRating(r string) string {
	if strings.EqualFold(strings.TrimSpace(r), RatingPG) {
		return RatingPG
	}
	return RatingG
}

// CleanTitle strips control characters, bidi override/isolate codepoints, and
// collapses surrounding/internal whitespace while keeping human-readable text.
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

// ValidateGIF checks that a GIF attachment references GIPHY only, uses a valid
// GIPHY id, and points to an HTTPS URL on one of GIPHY's own media hosts with
// no userinfo or custom port. The URL itself is preserved verbatim.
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

	rawURL := in.URL
	if rawURL == "" || len(rawURL) > MaxURLLen || strings.TrimSpace(rawURL) != rawURL {
		return GIF{}, errors.New("invalid GIPHY media URL")
	}
	if strings.ContainsFunc(rawURL, isUnsafeRune) {
		return GIF{}, errors.New("invalid GIPHY media URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return GIF{}, errors.New("invalid GIPHY media URL")
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" || !IsAllowedMediaHost(u.Hostname()) {
		return GIF{}, errors.New("GIF media URL must use https on a GIPHY media host")
	}

	return GIF{
		Provider:   ProviderGiphy,
		ExternalID: id,
		Title:      CleanTitle(in.Title),
		URL:        rawURL, // preserve GIPHY's exact address unchanged
	}, nil
}

// FormatForAgent renders a GIF attachment as plain text for agent clients.
func FormatForAgent(title string) string {
	clean := CleanTitle(title)
	if clean == "" {
		return "GIF: (untitled)"
	}
	return "GIF: " + clean
}
