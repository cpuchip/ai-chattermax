package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// PictureNoteBroadcaster pushes live spot-pin notes, their paired reply messages,
// and human mention notifications.
type PictureNoteBroadcaster interface {
	BroadcastPictureNote(roomID, attachmentID string, note store.PictureNote)
	BroadcastRoomMessage(roomID string, msg store.Message, addressed []string)
	SendNotification(userID string, n store.Notification)
}

// SetPictureNoteBroadcaster attaches the live gateway hub for picture note events.
func (a *API) SetPictureNoteBroadcaster(b PictureNoteBroadcaster) {
	a.pictureNoteBroadcaster = b
}

func (a *API) listRoomPictureNotes(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	attID := r.PathValue("attachmentId")
	notes, err := a.store.ListPictureNotesForUser(r.Context(), u.ID, roomID, attID)
	if errors.Is(err, store.ErrPictureNoteNotFound) {
		writeErr(w, http.StatusNotFound, "picture not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load picture notes")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
}

func (a *API) createRoomPictureNote(w http.ResponseWriter, r *http.Request) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusForbidden, "only a signed-in person can leave a picture note")
		return
	}
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	attID := r.PathValue("attachmentId")

	var in struct {
		XPct float64 `json:"xPct"`
		YPct float64 `json:"yPct"`
		Body string  `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	note, msg, err := a.store.CreatePictureNoteForUser(r.Context(), u.ID, u.DisplayName, roomID, attID, in.XPct, in.YPct, in.Body)
	if errors.Is(err, store.ErrPictureNoteInvalid) {
		writeErr(w, http.StatusBadRequest, "note needs a valid spot and text (1-1000 characters)")
		return
	}
	if errors.Is(err, store.ErrPictureNoteNotFound) {
		writeErr(w, http.StatusNotFound, "picture not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save picture note")
		return
	}
	if a.pictureNoteBroadcaster != nil {
		var addressed []string
		if personas, perr := a.store.PersonasForRoom(r.Context(), roomID); perr == nil && len(personas) > 0 {
			cast, _ := a.store.RoomCast(r.Context(), roomID)
			addressed, _ = store.ResolvePersonaMentions(msg.Body, msg.SenderID, personas, cast)
			if msg.ReplyTo != nil && msg.ReplyTo.SenderKind == "persona" && msg.ReplyTo.SenderID != "" {
				found := false
				for _, id := range addressed {
					if id == msg.ReplyTo.SenderID {
						found = true
						break
					}
				}
				if !found {
					for _, p := range personas {
						if p.ID == msg.ReplyTo.SenderID {
							addressed = append(addressed, p.ID)
							break
						}
					}
				}
			}
		}
		msg.Addressed = addressed
		a.pictureNoteBroadcaster.BroadcastRoomMessage(roomID, msg, addressed)
		a.pictureNoteBroadcaster.BroadcastPictureNote(roomID, attID, note)
	}
	if members, merr := a.store.MembersForRoom(r.Context(), roomID); merr == nil {
		for _, uid := range store.MentionedUserIDs(msg.Body, msg.SenderID, members) {
			nid, createdAt, nerr := a.store.CreateMentionNotification(r.Context(), uid, msg.ID, roomID)
			if nerr != nil {
				continue
			}
			snippet := msg.Body
			if len(snippet) > 120 {
				snippet = snippet[:120]
			}
			if a.pictureNoteBroadcaster != nil {
				a.pictureNoteBroadcaster.SendNotification(uid, store.Notification{
					ID: nid, Kind: "mention", RoomID: roomID, MessageID: msg.ID,
					From: msg.SenderName, Snippet: snippet, CreatedAt: createdAt,
				})
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"note":    note,
		"message": msg,
	})
}

// PersonaListPictureNotesHandler handles GET /api/persona/rooms/{id}/attachments/{attachmentId}/notes.
func (a *API) PersonaListPictureNotesHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	attID := r.PathValue("attachmentId")
	notes, err := a.store.ListPictureNotesForPersona(r.Context(), p.ID, roomID, attID)
	if errors.Is(err, store.ErrPictureNoteNotFound) {
		writeErr(w, http.StatusNotFound, "picture not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load picture notes")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
}
