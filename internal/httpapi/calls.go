package httpapi

import (
	"errors"
	"net/http"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/call"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// SetCallService attaches the optional channel call manager, quiet-device
// coordinator, and /call/rtc* proxy door. Any nil component disables that surface.
func (a *API) SetCallService(mgr *call.Manager, quiet *call.QuietCoordinator, proxy *call.Proxy) {
	a.callMgr = mgr
	a.callQuiet = quiet
	a.callProxy = proxy
}

// RegisterCallPublic mounts the unauthenticated/self-authenticated /call/*
// routes directly on the root mux:
//   - POST /call/quiet (Ed25519 signed; 404 when CALL_QUIET_KEYS is empty)
//   - /call/* -> authenticated /call/rtc* proxy door (404 for every other path or when calls disabled)
func (a *API) RegisterCallPublic(mux *http.ServeMux) {
	mux.HandleFunc("POST /call/quiet", func(w http.ResponseWriter, r *http.Request) {
		if a.callMgr == nil || a.callQuiet == nil {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		a.callQuiet.ServeHTTP(w, r)
	})
	mux.HandleFunc("/call/", func(w http.ResponseWriter, r *http.Request) {
		if a.callProxy == nil {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		a.callProxy.ServeHTTP(w, r)
	})
}

func (a *API) listServerCalls(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	rooms, err := a.store.ListRoomsForUser(r.Context(), serverID, u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load rooms")
		return
	}
	ids := make([]string, 0, len(rooms))
	for _, rm := range rooms {
		ids = append(ids, rm.ID)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"calls": a.callMgr.ActiveStates(ids),
	})
}

func (a *API) getRoomCall(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	roomID := r.PathValue("id")
	if !store.IsValidUUID(roomID) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	canAccess, err := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
	if err != nil || !canAccess {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, a.callMgr.State(roomID))
}

func (a *API) joinRoomCall(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if hasPersonaAuthHeader(r) {
		writeErr(w, http.StatusForbidden, "only people can join calls")
		return
	}
	u, ok := a.requireHumanMutation(w, r, "join a call")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	var in struct {
		ClientID   string `json:"clientId"`
		JoinAnyway bool   `json:"joinAnyway"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &in) {
			return
		}
	}
	res, err := a.callMgr.Join(r.Context(), u, roomID, in.ClientID, in.JoinAnyway)
	if err != nil {
		a.writeCallErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

func (a *API) leaveRoomCall(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := a.requireHumanMutation(w, r, "leave a call")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	var in struct {
		TicketID string `json:"ticketId"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &in) {
			return
		}
	}
	st, err := a.callMgr.Leave(r.Context(), u.ID, roomID, in.TicketID)
	if err != nil {
		a.writeCallErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, st)
}

func (a *API) startRoomCallShare(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := a.requireHumanMutation(w, r, "share in a call")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	st, err := a.callMgr.StartShare(r.Context(), u.ID, roomID)
	if err != nil {
		a.writeCallErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, st)
}

func (a *API) stopRoomCallShare(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := a.requireHumanMutation(w, r, "stop sharing in a call")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	st, err := a.callMgr.StopShare(r.Context(), u.ID, roomID)
	if err != nil {
		a.writeCallErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, st)
}

func (a *API) extendRoomCall(w http.ResponseWriter, r *http.Request) {
	if a.callMgr == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u, ok := a.requireHumanMutation(w, r, "keep a call going")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	st, err := a.callMgr.Extend(r.Context(), u.ID, roomID)
	if err != nil {
		a.writeCallErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, st)
}

func (a *API) writeCallErr(w http.ResponseWriter, err error) {
	var busy *call.ShareBusyError
	switch {
	case errors.Is(err, call.ErrDisabled), errors.Is(err, call.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, call.ErrCallFull):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":  "call_full",
			"error": call.ErrCallFull.Error(),
		})
	case errors.Is(err, call.ErrQuietUnconfirmed):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":  "quiet_unconfirmed",
			"error": call.ErrQuietUnconfirmed.Error(),
		})
	case errors.As(err, &busy):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":  "share_busy",
			"error": busy.Error(),
		})
	case errors.Is(err, call.ErrNotInCall):
		writeErr(w, http.StatusConflict, "not in this call")
	default:
		writeErr(w, http.StatusBadGateway, "call service unavailable")
	}
}
