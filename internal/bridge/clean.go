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
	htmlCommentRe      = regexp.MustCompile(`(?s)<!--.*?-->`)
	refCommentParenRe  = regexp.MustCompile(`\[//\]:\s*#\s*\([^)]*\)`)
	refCommentQuoteRe  = regexp.MustCompile(`\[//\]:\s*#\s*(?:"[^"]*"|'[^']*')`)
	fencedBacktickRe   = regexp.MustCompile("(?s)```.*?```")
	fencedTildeRe      = regexp.MustCompile("(?s)~~~.*?~~~")
	mdImageRe          = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLinkRe           = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdRefDefRe         = regexp.MustCompile(`(?m)^\[[^\]]+\]:\s+\S.*$`)
	mdRefLinkRe        = regexp.MustCompile(`\[([^\]]+)\]\[[^\]]*\]`)
	autolinkRe         = regexp.MustCompile(`<(?:https?|ftp)://[^>]*>`)
	bareURLRe          = regexp.MustCompile(`https?://\S+`)
	htmlTagRe          = regexp.MustCompile(`(?s)<[^>]+>`)
	inlineSpaceRe      = regexp.MustCompile(`[ \t\f\v]+`)
	mdHeadingPrefixRe  = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	mdQuotePrefixRe    = regexp.MustCompile(`(?m)^\s{0,3}>\s?`)
	mdFenceMarkerClean = strings.NewReplacer("`", "", "**", "", "__", "", "~~", "", "*", "")
)

// CleanPlainText strips comments (including unclosed HTML comments and unclosed
// fenced code blocks), code blocks, images, links in every form, HTML tags,
// markdown formatting, control chars, and invisible/bidi characters in a
// fixed-point loop, then truncates cleanly by Unicode runes.
func CleanPlainText(raw string, maxRunes int, singleLine bool) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	for pass := 0; pass < 8; pass++ {
		prev := s
		s = stripInvisibleAndControl(s)
		s = htmlCommentRe.ReplaceAllString(s, " ")
		if idx := strings.Index(s, "<!--"); idx >= 0 {
			s = s[:idx]
		}
		s = refCommentParenRe.ReplaceAllString(s, "")
		s = refCommentQuoteRe.ReplaceAllString(s, "")
		s = fencedBacktickRe.ReplaceAllString(s, " ")
		if idx := strings.Index(s, "```"); idx >= 0 {
			s = s[:idx]
		}
		s = fencedTildeRe.ReplaceAllString(s, " ")
		if idx := strings.Index(s, "~~~"); idx >= 0 {
			s = s[:idx]
		}
		s = mdImageRe.ReplaceAllString(s, " ")
		s = mdLinkRe.ReplaceAllString(s, "$1")
		s = mdRefDefRe.ReplaceAllString(s, "")
		s = mdRefLinkRe.ReplaceAllString(s, "$1")
		s = autolinkRe.ReplaceAllString(s, " ")
		s = bareURLRe.ReplaceAllString(s, " ")
		s = htmlTagRe.ReplaceAllString(s, " ")
		s = mdHeadingPrefixRe.ReplaceAllString(s, "")
		s = mdQuotePrefixRe.ReplaceAllString(s, "")
		s = mdFenceMarkerClean.Replace(s)
		if s == prev {
			break
		}
	}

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
