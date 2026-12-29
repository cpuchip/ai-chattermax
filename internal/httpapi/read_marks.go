package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func (a *API) listServerUnreads(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	rooms, err := a.store.ListRoomUnreadsForUser(r.Context(), serverID, u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load unread counts")
		return
	}
	if rooms == nil {
		rooms = []store.RoomUnread{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"rooms": rooms})
}

func (a *API) initServerReadMarks(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	var in struct {
		LegacyMarks map[string]string `json:"legacyMarks"`
	}
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, 65536))
		if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	rooms, err := a.store.InitServerReadMarks(r.Context(), serverID, u.ID, in.LegacyMarks)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not initialize read marks")
		return
	}
	if rooms == nil {
		rooms = []store.RoomUnread{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"rooms": rooms})
}

func (a *API) markRoomRead(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	var in struct {
		MessageID  string `json:"messageId"`
		MessageNum int64  `json:"messageNum"`
	}
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	mark, serverID, err := a.store.AdvanceRoomReadMark(r.Context(), u.ID, roomID, in.MessageID, in.MessageNum)
	if errors.Is(err, store.ErrRoomNotFound) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save read mark")
		return
	}
	if a.syncer != nil {
		a.syncer.SendRoomReadMark(u.ID, serverID, roomID, mark.LastReadNum, mark.LastReadID, mark.UnreadCount, mark.CountedToNum)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, mark)
}
