// Package bridge projects untrusted GitHub issue lists into plain-text cards
// for the Chattermax Bridge page, authenticated with an Ed25519 signature and
// kept strictly in memory.
package bridge

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	htmlCommentRe     = regexp.MustCompile(`(?s)<!--.*?-->`)
	refCommentParenRe = regexp.MustCompile(`\[//\]:\s*#\s*\([^)]*\)`)
	refCommentQuoteRe = regexp.MustCompile(`\[//\]:\s*#\s*(?:"[^"]*"|'[^']*')`)
	fencedBacktickRe  = regexp.MustCompile("(?s)```.*?```")
	fencedTildeRe     = regexp.MustCompile(`(?ms)^[ \t]*~~~.*?^[ \t]*~~~[ \t]*$`)
	fencedTildeOpenRe = regexp.MustCompile(`(?ms)^[ \t]*~~~.*`)
	inlineCodeRe      = regexp.MustCompile("`([^`\n]+)`")
	mdImageRe         = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLinkRe          = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdRefDefRe        = regexp.MustCompile(`(?m)^\[[^\]]+\]:\s+https?://\S.*$`)
	mdRefLinkRe       = regexp.MustCompile(`(^|[^A-Za-z0-9_])\[([^\]]+)\]\[[A-Za-z][^\]]*\]`)
	autolinkRe        = regexp.MustCompile(`<(?:https?|ftp)://[^>]*>`)
	bareURLRe         = regexp.MustCompile(`https?://\S+`)
	htmlTagRe         = regexp.MustCompile(`(?s)</?[A-Za-z][^>]*>`)
	inlineSpaceRe     = regexp.MustCompile(`[ \t\f\v]+`)
	mdHeadingPrefixRe = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	mdQuotePrefixRe   = regexp.MustCompile(`(?m)^[ \t]*(?:>[ \t]?)+`)
)

// CleanPlainText strips comments (including unclosed HTML comments and unclosed
// fenced code blocks), fenced code blocks, images, links in every form, HTML
// tags (only where a letter or '/' follows '<'), control chars, and invisible/bidi
// characters in a true fixed-point loop. Inline code contents are kept as plain
// text so literals like `<!--` do not erase the rest of a sentence, and ordinary
// math/identifiers like "x < 5", "2*3 = 6", and "__init__" are preserved.
func CleanPlainText(raw string, maxRunes int, singleLine bool) string {
	// Cap raw input defensively before regex work so pathological payloads stay fast.
	s := truncateRunes(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), 2000)
	s = stripInvisibleAndControl(s)

	// Strip fenced code blocks before preserving inline code spans.
	s = fencedBacktickRe.ReplaceAllString(s, " ")
	if idx := strings.Index(s, "```"); idx >= 0 {
		s = s[:idx]
	}
	s = fencedTildeRe.ReplaceAllString(s, " ")
	s = fencedTildeOpenRe.ReplaceAllString(s, " ")

	// Extract inline code contents first so literal markers inside backticks stay intact.
	var savedCode []string
	s = inlineCodeRe.ReplaceAllStringFunc(s, func(match string) string {
		inner := match[1 : len(match)-1]
		token := "\x00IC" + itoa(len(savedCode)) + "\x00"
		savedCode = append(savedCode, inner)
		return token
	})

	// Run strip pass until nothing changes; bail out cleanly after 50 rounds
	// so pathological input can never stall the server.
	for pass := 0; ; pass++ {
		if pass >= 50 {
			return ""
		}
		prev := s
		s = htmlCommentRe.ReplaceAllString(s, " ")
		if idx := strings.Index(s, "<!--"); idx >= 0 {
			s = s[:idx]
		}
		s = refCommentParenRe.ReplaceAllString(s, "")
		s = refCommentQuoteRe.ReplaceAllString(s, "")
		s = mdImageRe.ReplaceAllString(s, " ")
		s = mdLinkRe.ReplaceAllString(s, "$1")
		s = mdRefDefRe.ReplaceAllString(s, "")
		s = mdRefLinkRe.ReplaceAllString(s, "$1$2")
		s = autolinkRe.ReplaceAllString(s, " ")
		s = bareURLRe.ReplaceAllString(s, " ")
		s = htmlTagRe.ReplaceAllString(s, " ")
		s = mdHeadingPrefixRe.ReplaceAllString(s, "")
		s = mdQuotePrefixRe.ReplaceAllString(s, "")
		if s == prev {
			break
		}
	}

	// Restore inline code literals as plain text (without backticks).
	for i, inner := range savedCode {
		s = strings.ReplaceAll(s, "\x00IC"+itoa(i)+"\x00", inner)
	}
	s = strings.ReplaceAll(s, "`", "")

	if singleLine {
		s = strings.ReplaceAll(s, "\n", " ")
		s = strings.TrimSpace(inlineSpaceRe.ReplaceAllString(s, " "))
		return truncateRunes(s, maxRunes)
	}

	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(inlineSpaceRe.ReplaceAllString(line, " "))
		if line != "" {
			out = append(out, line)
		}
	}
	return truncateRunes(strings.Join(out, "\n"), maxRunes)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func stripInvisibleAndControl(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes]))
}
