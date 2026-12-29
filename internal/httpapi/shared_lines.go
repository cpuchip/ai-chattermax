package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

const maxSharedLinesBodyBytes = 256 * 1024 // 256 KiB hard cap for up to 40 lines

func (a *API) sharedNow() time.Time {
	if a.sharedClock != nil {
		return a.sharedClock()
	}
	return time.Now()
}

// SetSharedClock overrides the clock used by shared-lines handlers (for tests).
func (a *API) SetSharedClock(fn func() time.Time) {
	a.sharedClock = fn
}

func (a *API) broadcastSharedLinesChanged(ctx context.Context, serverID string) {
	if a.syncer == nil || serverID == "" {
		return
	}
	members, err := a.store.ListServerMembers(ctx, serverID)
	if err != nil || len(members) == 0 {
		return
	}
	uids := make([]string, 0, len(members))
	for _, m := range members {
		uids = append(uids, m.UserID)
	}
	a.syncer.BroadcastSharedLinesChanged(serverID, uids)
}

// isSharedLinesPutPath reports whether r is a PUT to /api/servers/{id}/shared-lines.
func isSharedLinesPutPath(r *http.Request) bool {
	if r.Method != http.MethodPut {
		return false
	}
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/servers/") || !strings.HasSuffix(p, "/shared-lines") {
		return false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(p, "/api/servers/"), "/shared-lines")
	return mid != "" && !strings.Contains(mid, "/")
}

func extractBearerOrQueryToken(r *http.Request) (bearer string, query string) {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(hdr) >= 7 && strings.EqualFold(hdr[:7], "bearer ") {
		bearer = strings.TrimSpace(hdr[7:])
	}
	query = strings.TrimSpace(r.URL.Query().Get("key"))
	return bearer, query
}

// SharedLineKeyGuard wraps the root HTTP mux so that any request presenting a
// shared-lines key (cmsl_...) anywhere other than PUT /api/servers/{id}/shared-lines
// (with an Authorization: Bearer cmsl_... header, never raw Authorization or ?key=)
// is immediately refused with 403.
func (a *API) SharedLineKeyGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawAuth := strings.TrimSpace(r.Header.Get("Authorization"))
		bearer, qkey := extractBearerOrQueryToken(r)
		if strings.Contains(qkey, store.SharedLineKeyPrefix) {
			writeErr(w, http.StatusForbidden, "shared-lines key must be sent in Authorization header on its own route")
			return
		}
		if strings.Contains(rawAuth, store.SharedLineKeyPrefix) {
			if !isSharedLinesPutPath(r) || !strings.HasPrefix(bearer, store.SharedLineKeyPrefix) {
				writeErr(w, http.StatusForbidden, "shared-lines key is only allowed as Bearer on PUT /api/servers/{id}/shared-lines")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// rejectPersonaOnSharedPage returns true (and writes 403) if the request
// carries any Authorization header or ?key= query param, ensuring agents never
// read or touch the shared page in step 1 (returning 403 rather than 401).
func (a *API) rejectPersonaOnSharedPage(w http.ResponseWriter, r *http.Request) bool {
	rawAuth := strings.TrimSpace(r.Header.Get("Authorization"))
	qkey := strings.TrimSpace(r.URL.Query().Get("key"))
	if rawAuth != "" || qkey != "" {
		writeErr(w, http.StatusForbidden, "agents cannot access the shared page")
		return true
	}
	return false
}

// PutSharedLinesHandler handles PUT /api/servers/{id}/shared-lines.
// Accepts ONLY a valid shared-lines key (Authorization: Bearer cmsl_...) scoped
// to {id}. Persona keys and human cookies get 403; wrong server gets 404.
func (a *API) PutSharedLinesHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawAuth := strings.TrimSpace(r.Header.Get("Authorization"))
	bearer, qkey := extractBearerOrQueryToken(r)
	if qkey != "" {
		writeErr(w, http.StatusForbidden, "shared-lines key must be sent in Authorization header")
		return
	}
	if rawAuth != "" && bearer == "" {
		writeErr(w, http.StatusForbidden, "only a Bearer shared-lines key can update shared lines")
		return
	}
	if bearer == "" {
		// Distinguish cookie-authed humans (403) from completely unauthenticated calls (401).
		if a.cardUserResolver != nil {
			if _, ok := a.cardUserResolver(r); ok {
				writeErr(w, http.StatusForbidden, "use a shared-lines key to update shared lines")
				return
			}
		}
		writeErr(w, http.StatusUnauthorized, "shared-lines key required")
		return
	}
	if !strings.HasPrefix(bearer, store.SharedLineKeyPrefix) {
		// Persona keys (cmk_...) or any other bearer token get 403 here.
		writeErr(w, http.StatusForbidden, "only a shared-lines key can update shared lines")
		return
	}

	key, ok, err := a.store.ValidateSharedLineKey(r.Context(), bearer)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "invalid or revoked shared-lines key")
		return
	}

	serverID := strings.TrimSpace(r.PathValue("id"))
	if !store.IsValidUUID(serverID) || key.ServerID != serverID {
		writeErr(w, http.StatusForbidden, "shared-lines key is not valid for this server")
		return
	}

	limited := io.LimitReader(r.Body, maxSharedLinesBodyBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "could not read request body")
		return
	}
	if len(raw) > maxSharedLinesBodyBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "shared lines payload too large")
		return
	}

	payload, err := store.ValidateSharedLinesPayload(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	count, err := a.store.ReplaceSharedLines(r.Context(), key, payload, a.sharedNow())
	if errors.Is(err, store.ErrSharedTrialEnded) {
		a.broadcastSharedLinesChanged(r.Context(), serverID)
		writeErr(w, http.StatusConflict, store.ErrSharedTrialEnded.Error())
		return
	}
	if errors.Is(err, store.ErrSharedKeyNotFound) {
		writeErr(w, http.StatusUnauthorized, "invalid or revoked shared-lines key")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not store shared lines")
		return
	}
	a.broadcastSharedLinesChanged(r.Context(), serverID)
	writeJSON(w, http.StatusOK, map[string]any{"stored": count})
}

func (a *API) resolveHumanForSharedPage(w http.ResponseWriter, r *http.Request, mutate bool) (store.User, bool) {
	if a.rejectPersonaOnSharedPage(w, r) {
		return store.User{}, false
	}
	if mutate && !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.User{}, false
	}
	if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
		return u, true
	}
	if a.cardUserResolver != nil {
		if u, ok := a.cardUserResolver(r); ok && u.ID != "" {
			return u, true
		}
	}
	writeErr(w, http.StatusUnauthorized, "sign in first")
	return store.User{}, false
}

// GetSharedLinesHandler handles GET /api/servers/{id}/shared-lines (signed-in
// server members only; persona keys get 403; non-members get 404).
func (a *API) GetSharedLinesHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.resolveHumanForSharedPage(w, r, false)
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.PathValue("id"))
	view, err := a.store.GetSharedPage(r.Context(), serverID, u.ID, a.sharedNow())
	if errors.Is(err, store.ErrRoomNotFound) {
		writeErr(w, http.StatusNotFound, "server not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load shared page")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// VoteSharedTrialHandler handles POST /api/servers/{id}/shared-lines/trial.
func (a *API) VoteSharedTrialHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.resolveHumanForSharedPage(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Choice string `json:"choice"`
	}
	if !decode(w, r, &in) {
		return
	}
	serverID := strings.TrimSpace(r.PathValue("id"))
	view, err := a.store.VoteSharedLineTrial(r.Context(), serverID, u.ID, strings.TrimSpace(in.Choice), a.sharedNow())
	switch {
	case errors.Is(err, store.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "server not found")
	case errors.Is(err, store.ErrRoomForbidden):
		writeErr(w, http.StatusForbidden, "only the server owner or an admin can decide the trial")
	case errors.Is(err, store.ErrSharedLineBadInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrSharedTrialNotReview), errors.Is(err, store.ErrSharedTrialEnded), errors.Is(err, store.ErrSharedTrialAlreadyKept):
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save trial choice")
	default:
		a.broadcastSharedLinesChanged(r.Context(), serverID)
		writeJSON(w, http.StatusOK, view)
	}
}

// StopSharedPageHandler handles POST /api/servers/{id}/shared-lines/stop (owner or admin only).
func (a *API) StopSharedPageHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.resolveHumanForSharedPage(w, r, true)
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.PathValue("id"))
	view, err := a.store.StopSharedPage(r.Context(), serverID, u.ID, a.sharedNow())
	switch {
	case errors.Is(err, store.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "server not found")
	case errors.Is(err, store.ErrRoomForbidden):
		writeErr(w, http.StatusForbidden, "only the server owner or an admin can stop sharing")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not stop sharing")
	default:
		a.broadcastSharedLinesChanged(r.Context(), serverID)
		writeJSON(w, http.StatusOK, view)
	}
}

// ListSharedLineKeysHandler handles GET /api/servers/{id}/shared-lines/keys (server owner only).
func (a *API) ListSharedLineKeysHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.resolveHumanForSharedPage(w, r, false)
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.PathValue("id"))
	keys, err := a.store.ListSharedLineKeys(r.Context(), serverID, u.ID, a.sharedNow())
	switch {
	case errors.Is(err, store.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "server not found")
	case errors.Is(err, store.ErrRoomForbidden):
		writeErr(w, http.StatusForbidden, "only the server owner can manage shared-lines keys")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not load shared-lines keys")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
	}
}

// CreateSharedLineKeyHandler handles POST /api/servers/{id}/shared-lines/keys (server owner only).
func (a *API) CreateSharedLineKeyHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.resolveHumanForSharedPage(w, r, true)
	if !ok {
		return
	}
	var in struct {
		TeamName string `json:"teamName"`
	}
	if !decode(w, r, &in) {
		return
	}
	serverID := strings.TrimSpace(r.PathValue("id"))
	k, rawSecret, err := a.store.CreateSharedLineKey(r.Context(), serverID, u.ID, in.TeamName)
	switch {
	case errors.Is(err, store.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "server not found")
	case errors.Is(err, store.ErrRoomForbidden):
		writeErr(w, http.StatusForbidden, "only the server owner can create shared-lines keys")
	case errors.Is(err, store.ErrSharedLineBadInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not create shared-lines key")
	default:
		a.broadcastSharedLinesChanged(r.Context(), serverID)
		writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": rawSecret})
	}
}

// RevokeSharedLineKeyHandler handles DELETE /api/servers/{id}/shared-lines/keys/{keyId} (server owner only).
func (a *API) RevokeSharedLineKeyHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.resolveHumanForSharedPage(w, r, true)
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.PathValue("id"))
	keyID := strings.TrimSpace(r.PathValue("keyId"))
	err := a.store.RevokeSharedLineKey(r.Context(), serverID, u.ID, keyID)
	switch {
	case errors.Is(err, store.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "server not found")
	case errors.Is(err, store.ErrRoomForbidden):
		writeErr(w, http.StatusForbidden, "only the server owner can revoke shared-lines keys")
	case errors.Is(err, store.ErrSharedKeyNotFound):
		writeErr(w, http.StatusNotFound, "key not found")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not revoke shared-lines key")
	default:
		a.broadcastSharedLinesChanged(r.Context(), serverID)
		w.WriteHeader(http.StatusNoContent)
	}
}

// RegisterSharedLines registers all shared-lines routes on the root mux so
// persona keys receive 403 (not 401) and PUT uses its own key kind.
func (a *API) RegisterSharedLines(mux *http.ServeMux) {
	mux.HandleFunc("PUT /api/servers/{id}/shared-lines", a.PutSharedLinesHandler)
	mux.HandleFunc("GET /api/servers/{id}/shared-lines", a.GetSharedLinesHandler)
	mux.HandleFunc("POST /api/servers/{id}/shared-lines/trial", a.VoteSharedTrialHandler)
	mux.HandleFunc("POST /api/servers/{id}/shared-lines/stop", a.StopSharedPageHandler)
	mux.HandleFunc("GET /api/servers/{id}/shared-lines/keys", a.ListSharedLineKeysHandler)
	mux.HandleFunc("POST /api/servers/{id}/shared-lines/keys", a.CreateSharedLineKeyHandler)
	mux.HandleFunc("DELETE /api/servers/{id}/shared-lines/keys/{keyId}", a.RevokeSharedLineKeyHandler)
}
