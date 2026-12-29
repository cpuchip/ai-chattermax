package store

import (
	"regexp"
	"strings"
)

// ManagedAvatarPrefix is the only path prefix allowed for profile picture URLs.
const ManagedAvatarPrefix = "/api/avatars/"

var managedAvatarURLRe = regexp.MustCompile(`^/api/avatars/av_[0-9a-f]{32}\.(?:jpg|png)$`)

// SanitizeAvatarURL returns raw unchanged only when it matches this server's
// own managed avatar path (/api/avatars/av_<32hex>.(jpg|png)). Any external
// URL (including Google profile photos or agent-supplied third-party links)
// returns "" so browsers never make requests to outside hosts.
func SanitizeAvatarURL(raw string) string {
	s := strings.TrimSpace(raw)
	if !managedAvatarURLRe.MatchString(s) {
		return ""
	}
	return s
}
