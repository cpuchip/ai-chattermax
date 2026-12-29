package httpapi

import (
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
)

// getMeOpen handles GET /api/me/open?server=... (cookie-authed human viewer).
func (a *API) getMeOpen(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, http.StatusUnauthorized, "sign in first")
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	board, err := a.store.ListOpenForUser(r.Context(), u.ID, serverID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load open items")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, board)
}

// PersonaOpenHandler handles GET /api/persona/open?server=... (read-only persona key auth).
func (a *API) PersonaOpenHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	board, err := a.store.ListOpenForPersona(r.Context(), p.ID, serverID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load open items")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, board)
}
