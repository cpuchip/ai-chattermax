package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func parseSearchTime(raw string, endOfDay bool) (*time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u, true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		u := t.UTC()
		if endOfDay {
			u = u.Add(24*time.Hour - time.Nanosecond)
		}
		return &u, true
	}
	return nil, false
}

func parseSearchOptions(r *http.Request) (store.SearchOptions, string) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	roomID := strings.TrimSpace(r.URL.Query().Get("roomId"))
	sender := strings.TrimSpace(r.URL.Query().Get("sender"))
	after, okA := parseSearchTime(r.URL.Query().Get("after"), false)
	if !okA {
		return store.SearchOptions{}, "after must be YYYY-MM-DD or RFC3339"
	}
	before, okB := parseSearchTime(r.URL.Query().Get("before"), true)
	if !okB {
		return store.SearchOptions{}, "before must be YYYY-MM-DD or RFC3339"
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 100 {
		limit = 100
	}
	return store.SearchOptions{
		Query:  q,
		RoomID: roomID,
		Sender: sender,
		After:  after,
		Before: before,
		Limit:  limit,
	}, ""
}

func (a *API) serverSearch(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	opts, errMsg := parseSearchOptions(r)
	if errMsg != "" {
		writeErr(w, http.StatusBadRequest, errMsg)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if opts.Query == "" {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []store.SearchHit{}})
		return
	}
	hits, err := a.store.SearchServerMessagesForUser(r.Context(), serverID, u.ID, opts)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "search failed")
		return
	}
	if len(hits) > 0 {
		msgs := make([]store.Message, len(hits))
		for i := range hits {
			msgs[i] = hits[i].Message
		}
		_ = a.store.MarkCallsMe(r.Context(), u.ID, msgs)
		for i := range hits {
			hits[i].Message.CallsMe = msgs[i].CallsMe
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": orEmpty(hits)})
}

// PersonaSearchHandler handles GET /api/persona/search (strict Bearer persona
// key auth), searching only rooms granted to that persona.
func (a *API) PersonaSearchHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	opts, errMsg := parseSearchOptions(r)
	if errMsg != "" {
		writeErr(w, http.StatusBadRequest, errMsg)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if opts.Query == "" {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []store.SearchHit{}})
		return
	}
	hits, err := a.store.SearchMessagesForPersona(r.Context(), p.ID, opts)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "search failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": orEmpty(hits)})
}
