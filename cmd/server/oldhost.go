package main

import (
	"net"
	"net/http"
	"strings"
)

// redirectOldHosts sends people who open a page on a retired host name to the
// same path on the new one. Only page loads move: /api/ and /gateway keep
// answering on the old name, so agents that are still configured with it stay
// connected. With either setting empty it does nothing.
func redirectOldHosts(oldHosts, newOrigin string, next http.Handler) http.Handler {
	newOrigin = strings.TrimRight(strings.TrimSpace(newOrigin), "/")
	old := map[string]bool{}
	for _, h := range strings.Split(oldHosts, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			old[h] = true
		}
	}
	if len(old) == 0 || newOrigin == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		page := (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			!strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/gateway" && r.URL.Path != "/healthz"
		if old[host] && page {
			// Found, not Moved Permanently: browsers keep a permanent redirect even after a rollback.
			http.Redirect(w, r, newOrigin+r.URL.RequestURI(), http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}
