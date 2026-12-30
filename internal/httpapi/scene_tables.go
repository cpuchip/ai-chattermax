package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func (a *API) resolveSceneTableActor(w http.ResponseWriter, r *http.Request, isMutation bool) (store.SceneTableActor, bool) {
	// Reject ?key= everywhere on scene table routes (Authorization header only).
	if strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusUnauthorized, "use Authorization header for agent keys")
		return store.SceneTableActor{}, false
	}
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHdr != "" {
		if !strings.HasPrefix(authHdr, "Bearer ") {
			writeErr(w, http.StatusUnauthorized, "invalid authorization header")
			return store.SceneTableActor{}, false
		}
		key := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
		if key == "" {
			writeErr(w, http.StatusUnauthorized, "missing persona key")
			return store.SceneTableActor{}, false
		}
		p, ok, err := a.store.ValidatePersonaKey(r.Context(), key)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
			return store.SceneTableActor{}, false
		}
		if !ok {
			writeErr(w, http.StatusUnauthorized, "invalid persona key")
			return store.SceneTableActor{}, false
		}
		return store.SceneTableActor{Kind: "persona", ID: p.ID, Name: p.DisplayName}, true
	}

	if isMutation && !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.SceneTableActor{}, false
	}
	if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
		return store.SceneTableActor{Kind: "human", ID: u.ID, Name: u.DisplayName}, true
	}
	if a.cardUserResolver != nil {
		if u, ok := a.cardUserResolver(r); ok && u.ID != "" {
			return store.SceneTableActor{Kind: "human", ID: u.ID, Name: u.DisplayName}, true
		}
	}
	writeErr(w, http.StatusUnauthorized, "sign in required")
	return store.SceneTableActor{}, false
}

func (a *API) checkSceneTableRoomAccess(w http.ResponseWriter, r *http.Request, roomID string, actor store.SceneTableActor) bool {
	if _, err := a.store.GetRoom(r.Context(), roomID); err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return false
	}
	if actor.Kind == "human" {
		ok, err := a.store.UserCanAccessRoom(r.Context(), roomID, actor.ID)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
			return false
		}
		if !ok {
			if a.sceneHub != nil {
				a.sceneHub.UnsubscribeUserChannel(actor.ID, roomID)
			}
			writeErr(w, http.StatusNotFound, "room not found")
			return false
		}
		return true
	}
	ok, err := a.store.PersonaCanAccessRoom(r.Context(), actor.ID, roomID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return false
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "room not found")
		return false
	}
	return true
}

func writeSceneTableErr(w http.ResponseWriter, err error, conflictNote *store.SceneStickyNote) {
	switch {
	case errors.Is(err, store.ErrSceneTableNotFound):
		writeErr(w, http.StatusNotFound, "table or entry not found")
	case errors.Is(err, store.ErrSceneTableClosed):
		writeErr(w, http.StatusBadRequest, store.ErrSceneTableClosed.Error())
	case errors.Is(err, store.ErrSceneTableInvalid):
		msg := strings.TrimPrefix(err.Error(), store.ErrSceneTableInvalid.Error()+": ")
		writeErr(w, http.StatusBadRequest, msg)
	case errors.Is(err, store.ErrSceneTableDuplicate):
		writeErr(w, http.StatusConflict, store.ErrSceneTableDuplicate.Error())
	case errors.Is(err, store.ErrSceneTableConflict):
		w.Header().Set("Cache-Control", "no-store")
		body := map[string]any{"error": "note changed since you saw it"}
		if conflictNote != nil && conflictNote.ID != "" {
			body["note"] = conflictNote
		}
		writeJSON(w, http.StatusConflict, body)
	case errors.Is(err, store.ErrSceneTableForbidden):
		msg := strings.TrimPrefix(err.Error(), store.ErrSceneTableForbidden.Error()+": ")
		writeErr(w, http.StatusForbidden, msg)
	case errors.Is(err, store.ErrSceneTableAgentPaused):
		writeErr(w, http.StatusForbidden, store.ErrSceneTableAgentPaused.Error())
	case errors.Is(err, store.ErrSceneTableRoomStopped):
		writeErr(w, http.StatusForbidden, store.ErrSceneTableRoomStopped.Error())
	case errors.Is(err, store.ErrSceneTableRoomResting):
		writeErr(w, http.StatusForbidden, store.ErrSceneTableRoomResting.Error())
	case store.IsAgentWriteRefusal(err):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrSceneTableRateLimited):
		msg := strings.TrimPrefix(err.Error(), store.ErrSceneTableRateLimited.Error()+": ")
		writeErr(w, http.StatusTooManyRequests, msg)
	default:
		writeErr(w, http.StatusInternalServerError, "could not update table")
	}
}

func (a *API) listRoomSceneTables(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, false)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	tables, exists, err := a.store.ListSceneTables(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load tables")
		return
	}
	if !exists {
		writeErr(w, http.StatusNotFound, "room has no scene")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"tables": tables})
}

func (a *API) getRoomSceneTable(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, false)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	detail, err := a.store.GetSceneTable(r.Context(), roomID, tableName, actor.Kind == "persona")
	if err != nil {
		writeSceneTableErr(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, detail)
}

func (a *API) addRoomSceneTableItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, true)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	var in struct {
		RefKind string `json:"refKind"`
		RefID   string `json:"refId"`
	}
	if !decode(w, r, &in) {
		return
	}
	item, err := a.store.AddSceneTableItem(r.Context(), roomID, tableName, actor, in.RefKind, in.RefID)
	if err != nil {
		writeSceneTableErr(w, err, nil)
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.BroadcastSceneTableUpdated(r.Context(), roomID, tableName)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"item": item})
}

func (a *API) removeRoomSceneTableItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, true)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	itemID := r.PathValue("itemId")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	item, err := a.store.RemoveSceneTableItem(r.Context(), roomID, tableName, itemID, actor)
	if err != nil {
		writeSceneTableErr(w, err, nil)
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.BroadcastSceneTableUpdated(r.Context(), roomID, tableName)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"item": item})
}

func (a *API) createRoomSceneStickyNote(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, true)
	if !ok {
		return
	}
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	var in struct {
		Text            string `json:"text"`
		SaidByKind      string `json:"saidByKind"`
		SaidByID        string `json:"saidById"`
		SourceMessageID string `json:"sourceMessage"`
	}
	if !decode(w, r, &in) {
		return
	}
	input := store.CreateSceneStickyInput{
		Text:            in.Text,
		SaidByKind:      in.SaidByKind,
		SaidByID:        in.SaidByID,
		SourceMessageID: in.SourceMessageID,
	}
	idemActorKind := "user"
	if actor.Kind == "persona" {
		idemActorKind = "persona"
	}
	var created store.SceneStickyNote
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind: idemActorKind,
		ActorID:   actor.ID,
		OpKind:    "scene.table.note.create",
		Key:       idemKey,
		RequestHash: store.CanonicalRequestHash(
			"scene.table.note.create",
			roomID,
			strings.TrimSpace(tableName),
			strings.TrimSpace(in.Text),
			strings.TrimSpace(strings.ToLower(in.SaidByKind)),
			strings.TrimSpace(in.SaidByID),
			strings.TrimSpace(in.SourceMessageID),
		),
	}, func(txCtx context.Context) (int, []string, error) {
		note, cerr := a.store.CreateSceneStickyNote(txCtx, roomID, tableName, actor, input)
		if cerr != nil {
			return 0, nil, cerr
		}
		created = note
		return http.StatusCreated, []string{note.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeSceneTableErr(w, err, nil)
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "table or entry not found")
			return
		}
		fresh, gerr := a.store.GetSceneStickyNote(r.Context(), roomID, tableName, res.ResourceIDs[0])
		if gerr != nil {
			writeSceneTableErr(w, gerr, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, map[string]any{"note": fresh})
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.BroadcastSceneTableUpdated(r.Context(), roomID, tableName)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.StatusCode, map[string]any{"note": created})
}

func (a *API) confirmRoomSceneStickyNote(w http.ResponseWriter, r *http.Request) {
	// Strictly human cookie only: agents can never confirm a note, no detour.
	u, ok := a.resolveSceneHumanCookie(w, r, "only a person can confirm a sticky note")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	noteID := r.PathValue("noteId")
	actor := store.SceneTableActor{Kind: "human", ID: u.ID, Name: u.DisplayName}
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	var in struct {
		Version int `json:"version"`
	}
	if !decode(w, r, &in) {
		return
	}
	note, err := a.store.ConfirmSceneStickyNote(r.Context(), roomID, tableName, noteID, actor, in.Version)
	if err != nil {
		writeSceneTableErr(w, err, &note)
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.BroadcastSceneTableUpdated(r.Context(), roomID, tableName)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"note": note})
}

func (a *API) updateRoomSceneStickyNote(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, true)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	noteID := r.PathValue("noteId")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	var in struct {
		Text    string `json:"text"`
		Version int    `json:"version"`
	}
	if !decode(w, r, &in) {
		return
	}
	note, err := a.store.UpdateSceneStickyNote(r.Context(), roomID, tableName, noteID, actor, in.Text, in.Version)
	if err != nil {
		writeSceneTableErr(w, err, &note)
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.BroadcastSceneTableUpdated(r.Context(), roomID, tableName)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"note": note})
}

func (a *API) removeRoomSceneStickyNote(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.resolveSceneTableActor(w, r, true)
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	tableName := r.PathValue("table")
	noteID := r.PathValue("noteId")
	if !a.checkSceneTableRoomAccess(w, r, roomID, actor) {
		return
	}
	note, err := a.store.RemoveSceneStickyNote(r.Context(), roomID, tableName, noteID, actor)
	if err != nil {
		writeSceneTableErr(w, err, nil)
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.BroadcastSceneTableUpdated(r.Context(), roomID, tableName)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"note": note})
}
