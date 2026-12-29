package httpapi

import (
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/giphy"
)

// allowedMutationOrigin enforces same-host Origin (or absent Origin for
// non-browser clients) when running in google auth mode.
func allowedMutationOrigin(authMode string, r *http.Request) bool {
	if authMode != "google" {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (a *API) getServerGiphy(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	cfg, err := a.store.GetServerGiphy(r.Context(), serverID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "server not found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, cfg)
}

func (a *API) updateServerGiphy(w http.ResponseWriter, r *http.Request) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return
	}
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	role, ok := a.member(w, r, serverID, u.ID)
	if !ok {
		return
	}
	if role != "owner" {
		writeErr(w, http.StatusForbidden, "only the server owner can change GIF settings")
		return
	}
	var in struct {
		APIKey *string `json:"apiKey"`
		Rating string  `json:"rating"`
	}
	if !decode(w, r, &in) {
		return
	}
	var key string
	if in.APIKey == nil {
		// Missing apiKey leaves the stored key untouched when changing rating only.
		cur, err := a.store.GetServerGiphy(r.Context(), serverID)
		if err != nil {
			writeErr(w, http.StatusNotFound, "server not found")
			return
		}
		key = cur.APIKey
	} else {
		key = strings.TrimSpace(*in.APIKey)
	}
	if len(key) > giphy.MaxAPIKeyLen || strings.ContainsFunc(key, unicode.IsSpace) || strings.ContainsFunc(key, unicode.IsControl) {
		writeErr(w, http.StatusBadRequest, "invalid GIPHY API key")
		return
	}
	cfg, err := a.store.SetServerGiphy(r.Context(), serverID, key, in.Rating)
	if err != nil {
		writeErr(w, http.StatusNotFound, "server not found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// Never echo apiKey back in the Settings PATCH response; browser search
	// reads the key from GET /api/servers/{id}/giphy per GIPHY's client-side rule.
	writeJSON(w, http.StatusOK, struct {
		Enabled bool   `json:"enabled"`
		Rating  string `json:"rating"`
	}{
		Enabled: cfg.Enabled,
		Rating:  cfg.Rating,
	})
}
