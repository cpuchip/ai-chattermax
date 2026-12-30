package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// MessageActionBroadcaster pushes live message edits, deletes, pin updates,
// and paired picture-note updates/deletes to gateway subscribers.
type MessageActionBroadcaster interface {
	BroadcastMessageEdited(channel, kind string, msg store.Message, candidateWorkingPersonaIDs []string)
	BroadcastMessageDeleted(channel, kind string, msg store.Message, removedAttIDs, removedNoteIDs, candidateWorkingPersonaIDs []string)
	BroadcastPinsChanged(roomID string, pins []store.RoomPin)
	BroadcastPictureNoteUpdated(roomID, attachmentID string, note store.PictureNote)
	BroadcastPictureNoteDeleted(roomID, attachmentID, noteID string)
}

// SetMessageActionBroadcaster attaches the live gateway hub for message action events.
func (a *API) SetMessageActionBroadcaster(b MessageActionBroadcaster) {
	a.msgBroadcaster = b
}

// SetFileStore attaches the backing file store so deleting a message with
// attachments removes its backing files right after commit.
func (a *API) SetFileStore(fs filestore.Store) {
	a.fileStore = fs
}

func (a *API) requireHumanMutation(w http.ResponseWriter, r *http.Request, what string) (store.User, bool) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.User{}, false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusForbidden, "only a signed-in person can "+what)
		return store.User{}, false
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return store.User{}, false
	}
	return u, true
}

func (a *API) priorAddressedForMessage(ctx context.Context, channel, kind, prevBody string, msg store.Message, actorPersonaID string) []string {
	// Only human-authored edits/deletes of non-suppressed messages may produce
	// a workingUpdate. Agent- or system-authored changes never wake another agent.
	if msg.SenderKind != "human" || msg.SystemNotice || msg.SuppressedAddressing {
		return nil
	}
	var ids []string
	if kind == "dm" {
		pid, err := a.store.DMOtherPersonaID(ctx, channel, msg.SenderID)
		if err != nil || pid == "" {
			return nil
		}
		p, err := a.store.GetPersona(ctx, pid)
		if err != nil || p.Paused {
			return nil
		}
		ids = []string{pid}
	} else {
		rm, err := a.store.GetRoom(ctx, channel)
		if err != nil || rm.PeopleOnly {
			return nil
		}
		personas, err := a.store.PersonasForRoom(ctx, channel)
		if err != nil || len(personas) == 0 {
			return nil
		}
		grants, gerr := a.store.EffectiveGrantsForRoom(ctx, channel)
		if gerr != nil {
			return nil
		}
		pausedSet := make(map[string]bool, len(personas))
		for _, p := range personas {
			if p.Paused {
				pausedSet[p.ID] = true
			}
		}
		supSet := make(map[string]bool, len(msg.SuppressedPersonaIDs))
		for _, sid := range msg.SuppressedPersonaIDs {
			supSet[sid] = true
		}
		cast, _ := a.store.RoomCast(ctx, channel)
		rawIDs := store.MentionedPersonaIDs(prevBody, msg.SenderID, personas, cast)
		if msg.ReplyTo != nil && msg.ReplyTo.SenderKind == "persona" && msg.ReplyTo.SenderID != "" && msg.ReplyTo.SenderID != msg.SenderID {
			granted := false
			for _, p := range personas {
				if p.ID == msg.ReplyTo.SenderID {
					granted = true
					break
				}
			}
			if granted {
				found := false
				for _, id := range rawIDs {
					if id == msg.ReplyTo.SenderID {
						found = true
						break
					}
				}
				if !found {
					rawIDs = append(rawIDs, msg.ReplyTo.SenderID)
				}
			}
		}
		for _, id := range rawIDs {
			if pausedSet[id] || supSet[id] {
				continue
			}
			if g, ok := grants[id]; ok {
				if g.EffectiveRespondPolicy == "passive" || store.EffectiveWriteMode(rm.PeopleOnly, g.WriteMode) != "write" {
					continue
				}
			}
			ids = append(ids, id)
		}
	}
	if actorPersonaID == "" || len(ids) == 0 {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != actorPersonaID {
			out = append(out, id)
		}
	}
	return out
}

// suppressEditedInMentions records any persona @mentioned in msg.Body that was
// not already allowed before the edit so reconnect catch-up never wakes it.
func (a *API) suppressEditedInMentions(ctx context.Context, roomID, prevBody string, msg store.Message) {
	if msg.SystemNotice || msg.SuppressedAddressing {
		return
	}
	personas, err := a.store.PersonasForRoom(ctx, roomID)
	if err != nil || len(personas) == 0 {
		return
	}
	cast, _ := a.store.RoomCast(ctx, roomID)
	prevIDs := store.MentionedPersonaIDs(prevBody, msg.SenderID, personas, cast)
	if msg.ReplyTo != nil && msg.ReplyTo.SenderKind == "persona" && msg.ReplyTo.SenderID != "" && msg.ReplyTo.SenderID != msg.SenderID {
		for _, p := range personas {
			if p.ID == msg.ReplyTo.SenderID {
				prevIDs = append(prevIDs, p.ID)
				break
			}
		}
	}
	supSet := make(map[string]bool, len(msg.SuppressedPersonaIDs))
	for _, sid := range msg.SuppressedPersonaIDs {
		supSet[sid] = true
	}
	allowedBefore := make(map[string]bool, len(prevIDs))
	for _, id := range prevIDs {
		if !supSet[id] {
			allowedBefore[id] = true
		}
	}
	newIDs := store.MentionedPersonaIDs(msg.Body, msg.SenderID, personas, cast)
	var added []string
	for _, id := range newIDs {
		if !allowedBefore[id] && !supSet[id] {
			added = append(added, id)
			supSet[id] = true
		}
	}
	if len(added) > 0 {
		_ = a.store.AddMessageSuppressedPersonas(ctx, msg.ID, added)
	}
}

func (a *API) deleteBackingAttachments(ctx context.Context, atts []store.StoredAttachment) []string {
	if len(atts) == 0 {
		return nil
	}
	attIDs := make([]string, 0, len(atts))
	for _, att := range atts {
		attIDs = append(attIDs, att.ID)
		if a.fileStore == nil {
			continue
		}
		ok := true
		if att.StorageKey != "" {
			if err := a.fileStore.Delete(ctx, att.StorageKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("delete message attachment %s: %v", att.StorageKey, err)
				ok = false
			}
		}
		if att.ThumbKey != "" {
			if err := a.fileStore.Delete(ctx, att.ThumbKey); err != nil && !errors.Is(err, filestore.ErrNotFound) {
				log.Printf("delete message thumb %s: %v", att.ThumbKey, err)
				ok = false
			}
		}
		if ok {
			if err := a.store.ClearAttachmentStorageKeys(ctx, att.ID); err != nil {
				log.Printf("clear deleted attachment keys %s: %v", att.ID, err)
			}
		}
	}
	return attIDs
}

func (a *API) writeMessageActionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrMessageInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrMessageNotFound):
		writeErr(w, http.StatusNotFound, "message not found")
	case errors.Is(err, store.ErrSystemMessageLocked):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrMessageForbidden):
		writeErr(w, http.StatusForbidden, err.Error())
	case store.IsAgentWriteRefusal(err):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrMessageEditConflict):
		var ce *store.MessageEditConflictError
		if errors.As(err, &ce) {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":   "This message was edited on another device.",
				"code":    "edit_conflict",
				"message": ce.Latest,
			})
			return
		}
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrMessageDeleted):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrPinLimitReached):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "could not update message")
	}
}

func (a *API) editRoomMessage(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "edit a message")
	if !ok {
		return
	}
	var in struct {
		Body             string  `json:"body"`
		ExpectedEditedAt *string `json:"expectedEditedAt"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32768)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	roomID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	res, err := a.store.EditRoomMessageByUserChecked(r.Context(), roomID, msgID, u.ID, in.Body, in.ExpectedEditedAt)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	a.suppressEditedInMentions(r.Context(), roomID, res.PrevBody, res.Message)
	if a.msgBroadcaster != nil {
		candidates := a.priorAddressedForMessage(r.Context(), roomID, "room", res.PrevBody, res.Message, "")
		a.msgBroadcaster.BroadcastMessageEdited(roomID, "room", res.Message, candidates)
		if res.UpdatedPictureNote != nil {
			a.msgBroadcaster.BroadcastPictureNoteUpdated(roomID, res.UpdatedPictureNote.AttachmentID, *res.UpdatedPictureNote)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res.Message)
}

func (a *API) deleteRoomMessage(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "delete a message")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	res, err := a.store.DeleteRoomMessageByUser(r.Context(), roomID, msgID, u.ID)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	removedAttIDs := a.deleteBackingAttachments(r.Context(), res.RemovedAttachments)
	removedNoteIDs := make([]string, 0, len(res.RemovedPictureNotes))
	for _, n := range res.RemovedPictureNotes {
		removedNoteIDs = append(removedNoteIDs, n.NoteID)
	}
	if a.msgBroadcaster != nil {
		if res.Message.ThreadRootID != "" {
			if summary, serr := a.store.ThreadSummaryForRoot(r.Context(), res.Message.ThreadRootID); serr == nil {
				res.Message.Thread = summary
			}
		}
		candidates := a.priorAddressedForMessage(r.Context(), roomID, "room", res.PrevBody, res.Message, "")
		a.msgBroadcaster.BroadcastMessageDeleted(roomID, "room", res.Message, removedAttIDs, removedNoteIDs, candidates)
		for _, dm := range res.DeletedNoteMessages {
			a.msgBroadcaster.BroadcastMessageDeleted(roomID, "room", dm, nil, nil, nil)
		}
		for _, n := range res.RemovedPictureNotes {
			a.msgBroadcaster.BroadcastPictureNoteDeleted(roomID, n.AttachmentID, n.NoteID)
		}
		if res.Unpinned {
			if pins, perr := a.store.ListRoomPins(r.Context(), roomID); perr == nil {
				a.msgBroadcaster.BroadcastPinsChanged(roomID, pins)
			}
		}
	}
	for _, ut := range res.UpdatedTasks {
		a.broadcastTask(r.Context(), ut)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res.Message)
}

func (a *API) editDMMessage(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "edit a message")
	if !ok {
		return
	}
	var in struct {
		Body             string  `json:"body"`
		ExpectedEditedAt *string `json:"expectedEditedAt"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32768)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	dmID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	res, err := a.store.EditDMMessageByUserChecked(r.Context(), dmID, msgID, u.ID, in.Body, in.ExpectedEditedAt)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	if a.msgBroadcaster != nil {
		candidates := a.priorAddressedForMessage(r.Context(), dmID, "dm", res.PrevBody, res.Message, "")
		a.msgBroadcaster.BroadcastMessageEdited(dmID, "dm", res.Message, candidates)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res.Message)
}

func (a *API) deleteDMMessage(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "delete a message")
	if !ok {
		return
	}
	dmID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	res, err := a.store.DeleteDMMessageByUser(r.Context(), dmID, msgID, u.ID)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	if a.msgBroadcaster != nil {
		candidates := a.priorAddressedForMessage(r.Context(), dmID, "dm", res.PrevBody, res.Message, "")
		a.msgBroadcaster.BroadcastMessageDeleted(dmID, "dm", res.Message, nil, nil, candidates)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res.Message)
}

// --- Channel Pins (max 25, people and owner only) ---------------------------

func (a *API) listRoomPins(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	if !store.IsValidUUID(roomID) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if ok, _ := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID); !ok {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	pins, err := a.store.ListRoomPins(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load pins")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"pins": orEmpty(pins), "limit": store.MaxPinsPerRoom})
}

func (a *API) pinRoomMessage(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "pin a message")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	var in struct {
		MessageID string `json:"messageId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	pin, err := a.store.PinMessage(r.Context(), roomID, strings.TrimSpace(in.MessageID), u.ID)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	if a.msgBroadcaster != nil {
		if pins, perr := a.store.ListRoomPins(r.Context(), roomID); perr == nil {
			a.msgBroadcaster.BroadcastPinsChanged(roomID, pins)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, pin)
}

func (a *API) unpinRoomMessage(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "unpin a message")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	if err := a.store.UnpinMessage(r.Context(), roomID, msgID, u.ID); err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	if a.msgBroadcaster != nil {
		if pins, perr := a.store.ListRoomPins(r.Context(), roomID); perr == nil {
			a.msgBroadcaster.BroadcastPinsChanged(roomID, pins)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Permalink Window Around a Message --------------------------------------

func (a *API) roomMessagesAround(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	half := 25
	if raw := r.URL.Query().Get("window"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			half = n
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	res, err := a.store.ListRoomMessagesAround(r.Context(), u.ID, roomID, msgID, half)
	if errors.Is(err, store.ErrMessageNotFound) {
		writeErr(w, http.StatusNotFound, "message not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load messages")
		return
	}
	res.Messages = orEmptyMsgs(res.Messages)
	_ = a.store.MarkCallsMe(r.Context(), u.ID, res.Messages)
	writeJSON(w, http.StatusOK, res)
}

func (a *API) dmMessagesAround(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	dmID := r.PathValue("id")
	msgID := r.PathValue("messageId")
	half := 25
	if raw := r.URL.Query().Get("window"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			half = n
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	res, err := a.store.ListDMMessagesAround(r.Context(), u.ID, dmID, msgID, half)
	if errors.Is(err, store.ErrMessageNotFound) {
		writeErr(w, http.StatusNotFound, "message not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load messages")
		return
	}
	res.Messages = orEmptyMsgs(res.Messages)
	writeJSON(w, http.StatusOK, res)
}

// --- Persona Routes (strict Bearer header auth) -----------------------------

func (a *API) resolvePersonaMessageRef(ctx context.Context, personaID, rawRef string) (string, error) {
	ref := strings.TrimSpace(rawRef)
	if store.IsValidUUID(ref) {
		return ref, nil
	}
	numStr := strings.TrimPrefix(ref, "#")
	if n, err := strconv.ParseInt(numStr, 10, 64); err == nil && n > 0 {
		m, err := a.store.GetMessageByNum(ctx, n)
		if err != nil {
			return "", store.ErrMessageNotFound
		}
		allowed := false
		if m.RoomID != "" {
			allowed, _ = a.store.PersonaCanAccessRoom(ctx, personaID, m.RoomID)
		} else if m.DMID != "" {
			allowed, _ = a.store.PersonaCanAccessDM(ctx, m.DMID, personaID)
		}
		if !allowed {
			return "", store.ErrMessageNotFound
		}
		return m.ID, nil
	}
	return "", store.ErrMessageNotFound
}

// PersonaEditMessageHandler handles PATCH /api/persona/messages/{messageId}.
func (a *API) PersonaEditMessageHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32768)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	msgID, err := a.resolvePersonaMessageRef(r.Context(), p.ID, r.PathValue("messageId"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "message not found")
		return
	}
	res, err := a.store.EditMessageByPersona(r.Context(), msgID, p.ID, in.Body)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	ch := res.Message.RoomID
	kind := "room"
	if ch == "" {
		ch = res.Message.DMID
		kind = "dm"
	} else {
		a.suppressEditedInMentions(r.Context(), ch, res.PrevBody, res.Message)
	}
	if a.msgBroadcaster != nil {
		a.msgBroadcaster.BroadcastMessageEdited(ch, kind, res.Message, nil)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res.Message)
}

// PersonaDeleteMessageHandler handles DELETE /api/persona/messages/{messageId}.
func (a *API) PersonaDeleteMessageHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	msgID, err := a.resolvePersonaMessageRef(r.Context(), p.ID, r.PathValue("messageId"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "message not found")
		return
	}
	res, err := a.store.DeleteMessageByPersona(r.Context(), msgID, p.ID)
	if err != nil {
		a.writeMessageActionError(w, err)
		return
	}
	removedAttIDs := a.deleteBackingAttachments(r.Context(), res.RemovedAttachments)
	removedNoteIDs := make([]string, 0, len(res.RemovedPictureNotes))
	for _, n := range res.RemovedPictureNotes {
		removedNoteIDs = append(removedNoteIDs, n.NoteID)
	}
	if a.msgBroadcaster != nil {
		ch := res.Message.RoomID
		kind := "room"
		if ch == "" {
			ch = res.Message.DMID
			kind = "dm"
		} else if res.Message.ThreadRootID != "" {
			if summary, serr := a.store.ThreadSummaryForRoot(r.Context(), res.Message.ThreadRootID); serr == nil {
				res.Message.Thread = summary
			}
		}
		a.msgBroadcaster.BroadcastMessageDeleted(ch, kind, res.Message, removedAttIDs, removedNoteIDs, nil)
		if kind == "room" {
			for _, dm := range res.DeletedNoteMessages {
				a.msgBroadcaster.BroadcastMessageDeleted(ch, "room", dm, nil, nil, nil)
			}
			for _, n := range res.RemovedPictureNotes {
				a.msgBroadcaster.BroadcastPictureNoteDeleted(ch, n.AttachmentID, n.NoteID)
			}
			if res.Unpinned {
				if pins, perr := a.store.ListRoomPins(r.Context(), ch); perr == nil {
					a.msgBroadcaster.BroadcastPinsChanged(ch, pins)
				}
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res.Message)
}

// PersonaListRoomPinsHandler handles GET /api/persona/rooms/{id}/pins (read-only).
func (a *API) PersonaListRoomPinsHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	if !store.IsValidUUID(roomID) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if allowed, _ := a.store.PersonaCanAccessRoom(r.Context(), p.ID, roomID); !allowed {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	pins, err := a.store.ListRoomPins(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load pins")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"pins": orEmpty(pins), "limit": store.MaxPinsPerRoom})
}
