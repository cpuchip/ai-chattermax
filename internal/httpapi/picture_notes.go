package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// PictureNoteBroadcaster pushes live spot-pin notes, their paired reply messages,
// human mention notifications, and sender-only offline-agent notices.
type PictureNoteBroadcaster interface {
	BroadcastPictureNote(roomID, attachmentID string, note store.PictureNote)
	BroadcastRoomMessage(roomID string, msg store.Message, addressed []string)
	SendNotification(userID string, n store.Notification)
	IsSubscribed(channel, whoID string) bool
	SendNotice(userID, channel, code, message string, names []string)
}

// SetPictureNoteBroadcaster attaches the live gateway hub for picture note events.
func (a *API) SetPictureNoteBroadcaster(b PictureNoteBroadcaster) {
	a.pictureNoteBroadcaster = b
}

func (a *API) listRoomPictureNotes(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	attID := r.PathValue("attachmentId")
	pic, notes, err := a.store.ListPictureNotesForUser(r.Context(), u.ID, roomID, attID)
	if errors.Is(err, store.ErrPictureNoteNotFound) {
		writeErr(w, http.StatusNotFound, "picture not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load picture notes")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"picture": pic, "notes": notes})
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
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
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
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
	var note store.PictureNote
	var msg store.Message
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   "user",
		ActorID:     u.ID,
		OpKind:      "picture_note.create",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("picture_note.create", roomID, attID, in),
	}, func(txCtx context.Context) (int, []string, error) {
		n, m, err := a.store.CreatePictureNoteForUser(txCtx, u.ID, u.DisplayName, roomID, attID, in.XPct, in.YPct, in.Body)
		if err != nil {
			return 0, nil, err
		}
		note = n
		msg = m
		return http.StatusCreated, []string{n.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		if errors.Is(err, store.ErrPictureNoteInvalid) {
			writeErr(w, http.StatusBadRequest, "note needs a valid spot and text (1-1000 characters)")
			return
		}
		if errors.Is(err, store.ErrPictureNoteNotFound) {
			writeErr(w, http.StatusNotFound, "picture not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not save picture note")
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "picture not found")
			return
		}
		freshNote, freshMsg, gerr := a.store.GetPictureNoteWithMessageForUser(r.Context(), u.ID, roomID, attID, res.ResourceIDs[0])
		if errors.Is(gerr, store.ErrPictureNoteNotFound) {
			writeErr(w, http.StatusNotFound, "picture not found")
			return
		}
		if gerr != nil {
			writeErr(w, http.StatusInternalServerError, "could not load picture note")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, map[string]any{
			"note":    freshNote,
			"message": freshMsg,
		})
		return
	}
	// A person leaving a picture note counts as a person speaking in the room:
	// end any loop-breaker resting state before broadcasting, and respect
	// paused-persona STOPs just like gateway.handleMessage.
	_ = a.store.ClearRoomResting(r.Context(), roomID)

	var addressed, ambiguous []string
	var personas []store.Persona
	peopleOnly := false
	if rm, rerr := a.store.GetRoom(r.Context(), roomID); rerr == nil && rm.PeopleOnly {
		peopleOnly = true
		_ = a.store.MarkMessageAddressingSuppressed(r.Context(), msg.ID)
	}
	if !peopleOnly {
		if ps, perr := a.store.PersonasForRoom(r.Context(), roomID); perr == nil && len(ps) > 0 {
			personas = ps
			cast, _ := a.store.RoomCast(r.Context(), roomID)
			addressed, ambiguous = store.ResolvePersonaMentions(msg.Body, msg.SenderID, personas, cast)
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
			if len(addressed) > 0 {
				pausedSet := make(map[string]bool, len(personas))
				for _, p := range personas {
					if p.Paused {
						pausedSet[p.ID] = true
					}
				}
				grants, _ := a.store.EffectiveGrantsForRoom(r.Context(), roomID)
				filtered := make([]string, 0, len(addressed))
				var suppressedIDs []string
				for _, pid := range addressed {
					suppress := pausedSet[pid]
					if !suppress {
						if g, ok := grants[pid]; ok {
							if g.EffectiveRespondPolicy == "passive" || store.EffectiveWriteMode(peopleOnly, g.WriteMode) != "write" {
								suppress = true
							}
						}
					}
					if suppress {
						suppressedIDs = append(suppressedIDs, pid)
					} else {
						filtered = append(filtered, pid)
					}
				}
				if len(suppressedIDs) > 0 {
					if len(filtered) == 0 {
						_ = a.store.MarkMessageAddressingSuppressed(r.Context(), msg.ID)
					} else {
						_ = a.store.MarkMessageSuppressedPersonas(r.Context(), msg.ID, suppressedIDs)
					}
				}
				addressed = filtered
			}
		}
	}
	msg.Addressed = addressed
	for _, pid := range addressed {
		_ = a.store.RecordRoomTurnEvent(r.Context(), roomID, pid, "delivery")
	}
	if a.pictureNoteBroadcaster != nil {
		a.pictureNoteBroadcaster.BroadcastRoomMessage(roomID, msg, addressed)
		a.pictureNoteBroadcaster.BroadcastPictureNote(roomID, attID, note)

		if len(ambiguous) > 0 {
			a.pictureNoteBroadcaster.SendNotice(
				u.ID, roomID, "ambiguous_mention",
				"More than one agent in this room is named "+strings.Join(ambiguous, ", ")+" — nobody was woken; use their @slug instead.",
				ambiguous,
			)
		}
		if len(addressed) > 0 {
			var offline []string
			for _, pid := range addressed {
				if a.pictureNoteBroadcaster.IsSubscribed(roomID, pid) {
					continue
				}
				for _, p := range personas {
					if p.ID == pid && p.DisplayName != "" {
						offline = append(offline, p.DisplayName)
						break
					}
				}
			}
			if len(offline) > 0 {
				verb := "is"
				if len(offline) > 1 {
					verb = "are"
				}
				a.pictureNoteBroadcaster.SendNotice(
					u.ID, roomID, "agent_offline",
					strings.Join(offline, ", ")+" "+verb+" not connected right now — your message is saved and they will catch up on reconnect.",
					offline,
				)
			}
		}
	}
	if members, merr := a.store.MembersForRoom(r.Context(), roomID); merr == nil {
		for _, uid := range store.MentionedUserIDs(msg.Body, msg.SenderID, members) {
			if ok, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, uid); aerr != nil || !ok {
				continue
			}
			quiet, qerr := a.store.IsRoomNotifQuiet(r.Context(), uid, roomID, "mention", "human")
			if qerr != nil {
				continue
			}
			nid, createdAt, nerr := a.store.CreateNotificationWithQuiet(r.Context(), uid, "mention", msg.ID, roomID, quiet)
			if nerr != nil {
				continue
			}
			if ok, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, uid); aerr != nil || !ok {
				continue
			}
			if quiet {
				continue
			}
			snippet := truncateRunes(msg.Body, 120)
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
	pic, notes, err := a.store.ListPictureNotesForPersona(r.Context(), p.ID, roomID, attID)
	if errors.Is(err, store.ErrPictureNoteNotFound) {
		writeErr(w, http.StatusNotFound, "picture not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load picture notes")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"picture": pic, "notes": notes})
}
