package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func parseThreadLimit(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return 100
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 100
	}
	if n > 200 {
		return 200
	}
	return n
}

func (a *API) roomThread(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	msgRef := r.PathValue("messageId")
	if ok, _ := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID); !ok {
		writeErr(w, http.StatusForbidden, "no access to this room")
		return
	}
	root, replies, total, err := a.store.ListThreadMessages(r.Context(), roomID, msgRef, parseThreadLimit(r))
	if errors.Is(err, store.ErrThreadNotFound) {
		writeErr(w, http.StatusNotFound, "thread not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load thread")
		return
	}
	combined := make([]store.Message, 0, 1+len(replies))
	combined = append(combined, root)
	combined = append(combined, replies...)
	_ = a.store.MarkCallsMe(r.Context(), u.ID, combined)
	root = combined[0]
	replies = combined[1:]
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"root":     root,
		"messages": orEmptyMsgs(replies),
		"total":    total,
	})
}

// PersonaRoomThreadHandler returns a thread (root + last N live replies) for a
// persona authenticated strictly via Authorization: Bearer <key> and granted to the room.
func (a *API) PersonaRoomThreadHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	msgRef := r.PathValue("messageId")
	if allowed, _ := a.store.PersonaCanAccessRoom(r.Context(), p.ID, roomID); !allowed {
		writeErr(w, http.StatusNotFound, "thread not found")
		return
	}
	root, replies, total, err := a.store.ListThreadMessages(r.Context(), roomID, msgRef, parseThreadLimit(r))
	if errors.Is(err, store.ErrThreadNotFound) {
		writeErr(w, http.StatusNotFound, "thread not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load thread")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"root":     root,
		"messages": orEmptyMsgs(replies),
		"total":    total,
	})
}
