package httpapi

import (
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// SetShip configures the shared ship HTML asset and live aboard-count lookup.
// Pass asset == nil to leave the ship disabled.
func (a *API) SetShip(asset *ship.Asset, aboardFn func(serverID string) int, userResolver func(*http.Request) (store.User, bool)) {
	a.shipAsset = asset
	a.shipAboardFn = aboardFn
	a.shipUserResolver = userResolver
}

// RegisterShipPublic attaches GET /api/servers/{id}/ship directly to the root
// mux so persona keys get 403 and unauthenticated strangers / non-members /
// wrong servers get 404 without probing whether a ship is configured.
func (a *API) RegisterShipPublic(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/servers/{id}/ship", a.serveShipHTML)
}

func (a *API) getServerShipConfig(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if a.shipAsset == nil || a.shipAsset.ServerID != serverID {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "aboard": 0, "hasSeat": false})
		return
	}
	aboard := 0
	if a.shipAboardFn != nil {
		aboard = a.shipAboardFn(serverID)
	}
	_, hasSeat := a.shipAsset.Seats[u.ID]
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": true,
		"aboard":  aboard,
		"hasSeat": hasSeat,
		"places":  a.shipAsset.Places,
	})
}

func (a *API) serveShipHTML(w http.ResponseWriter, r *http.Request) {
	// Agents (persona keys) are always refused with 403.
	if hasPersonaAuthHeader(r) {
		writeErr(w, http.StatusForbidden, "only people can board the ship")
		return
	}
	if a.shipAsset == nil || a.shipUserResolver == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	serverID := r.PathValue("id")
	if serverID == "" || serverID != a.shipAsset.ServerID {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := a.shipUserResolver(r)
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if _, isMember, err := a.store.ServerRole(r.Context(), serverID, u.ID); err != nil || !isMember {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", a.shipAsset.CSP)
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), display-capture=(), geolocation=()")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", a.shipAsset.ETag)

	if etagMatches(r.Header.Get("If-None-Match"), a.shipAsset.ETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(a.shipAsset.ServedHTML)
}

func hasPersonaAuthHeader(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("X-API-Key")) != "" {
		return true
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return true
	}
	return false
}

func etagMatches(inm, etag string) bool {
	if strings.TrimSpace(inm) == "" || etag == "" {
		return false
	}
	for _, part := range strings.Split(inm, ",") {
		p := strings.TrimSpace(part)
		p = strings.TrimPrefix(p, "W/")
		if p == etag || p == "*" {
			return true
		}
	}
	return false
}
