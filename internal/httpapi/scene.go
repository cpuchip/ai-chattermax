package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// SceneHub is the live presence/chair subset of gateway.Hub needed by scene routes.
type SceneHub interface {
	RoomScenePresence(ctx context.Context, roomID string) ([]gateway.ChairSeat, []gateway.ScenePerson)
	SitChair(ctx context.Context, roomID, chairName string, who gateway.Participant) ([]gateway.ChairSeat, []gateway.ScenePerson, error)
	StandChair(ctx context.Context, roomID, userID string) ([]gateway.ChairSeat, []gateway.ScenePerson, bool)
	PruneRoomChairs(ctx context.Context, roomID string, validChairs map[string]bool)
	ClearRoomChairs(ctx context.Context, roomID string)
	UnsubscribeUserChannel(userID, roomID string)
	BroadcastSceneUpdated(ctx context.Context, roomID string, hasScene bool)
	BroadcastSceneTableUpdated(ctx context.Context, roomID, tableName string)
}

// SetSceneHub attaches the live gateway hub for room scene presence and chair state.
func (a *API) SetSceneHub(h SceneHub) { a.sceneHub = h }

// RegisterSceneRoutes mounts the channel scene endpoints directly on the root mux
// so persona-key vs human-cookie auth is enforced explicitly with 401/403/404.
func (a *API) RegisterSceneRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/rooms/{id}/scene", a.getRoomScene)
	mux.HandleFunc("GET /api/rooms/{id}/scene/chair", a.getRoomSceneChair)
	mux.HandleFunc("PUT /api/rooms/{id}/scene", a.putRoomScene)
	mux.HandleFunc("DELETE /api/rooms/{id}/scene", a.deleteRoomScene)
	mux.HandleFunc("POST /api/rooms/{id}/scene/sit", a.sitRoomSceneChair)
	mux.HandleFunc("POST /api/rooms/{id}/scene/stand", a.standRoomSceneChair)
	mux.HandleFunc("GET /api/rooms/{id}/scene/tables", a.listRoomSceneTables)
	mux.HandleFunc("GET /api/rooms/{id}/scene/tables/{table}", a.getRoomSceneTable)
	mux.HandleFunc("POST /api/rooms/{id}/scene/tables/{table}/items", a.addRoomSceneTableItem)
	mux.HandleFunc("DELETE /api/rooms/{id}/scene/tables/{table}/items/{itemId}", a.removeRoomSceneTableItem)
	mux.HandleFunc("POST /api/rooms/{id}/scene/tables/{table}/notes", a.createRoomSceneStickyNote)
	mux.HandleFunc("POST /api/rooms/{id}/scene/tables/{table}/notes/{noteId}/confirm", a.confirmRoomSceneStickyNote)
	mux.HandleFunc("PATCH /api/rooms/{id}/scene/tables/{table}/notes/{noteId}", a.updateRoomSceneStickyNote)
	mux.HandleFunc("DELETE /api/rooms/{id}/scene/tables/{table}/notes/{noteId}", a.removeRoomSceneStickyNote)
}

func (a *API) resolveSceneHumanCookie(w http.ResponseWriter, r *http.Request, rejectAgentMsg string) (store.User, bool) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.User{}, false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusForbidden, rejectAgentMsg)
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
	writeErr(w, http.StatusUnauthorized, "sign in required")
	return store.User{}, false
}

func (a *API) getRoomScene(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	var (
		user    *store.User
		persona *store.Persona
	)
	if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
		user = &u
	} else if a.cardUserResolver != nil {
		if u, ok := a.cardUserResolver(r); ok && u.ID != "" {
			user = &u
		}
	}
	if user == nil {
		if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(authHdr, "Bearer ") {
			key := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
			if key != "" {
				p, ok, err := a.store.ValidatePersonaKey(r.Context(), key)
				if err != nil {
					writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
					return
				}
				if ok {
					persona = &p
				}
			}
		}
	}
	if user == nil && persona == nil {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}

	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}

	canEdit := false
	if user != nil {
		ok, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, user.ID)
		if aerr != nil {
			writeErr(w, http.StatusInternalServerError, "could not check room access")
			return
		}
		if !ok {
			if a.sceneHub != nil {
				a.sceneHub.UnsubscribeUserChannel(user.ID, roomID)
			}
			writeErr(w, http.StatusNotFound, "room not found")
			return
		}
		if role, isMember, _ := a.store.ServerRole(r.Context(), room.ServerID, user.ID); isMember && (role == "owner" || role == "admin") {
			canEdit = true
		}
	} else if persona != nil {
		ok, aerr := a.store.PersonaCanAccessRoom(r.Context(), persona.ID, roomID)
		if aerr != nil {
			writeErr(w, http.StatusInternalServerError, "could not check room access")
			return
		}
		if !ok {
			writeErr(w, http.StatusNotFound, "room not found")
			return
		}
	}

	rec, exists, err := a.store.GetRoomScene(r.Context(), roomID, canEdit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load scene")
		return
	}
	chairs := []gateway.ChairSeat{}
	here := []gateway.ScenePerson{}
	if a.sceneHub != nil {
		chairs, here = a.sceneHub.RoomScenePresence(r.Context(), roomID)
		if persona != nil {
			chairs, here = gateway.StripAwayForPersonas(chairs, here)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if !exists {
		writeJSON(w, http.StatusOK, map[string]any{
			"exists":  false,
			"canEdit": canEdit,
			"chairs":  chairs,
			"here":    here,
		})
		return
	}
	tables, _, _ := a.store.ListSceneTables(r.Context(), roomID)
	if tables == nil {
		tables = []store.SceneTableSummary{}
	}
	tableTotals, _ := a.store.SceneTableTotals(r.Context(), roomID)
	writeJSON(w, http.StatusOK, map[string]any{
		"exists":        true,
		"canEdit":       canEdit,
		"scene":         rec.Scene,
		"layerStatuses": rec.LayerStatuses,
		"tables":        tables,
		"tableTotals":   tableTotals,
		"updatedBy":     rec.UpdatedBy,
		"updatedAt":     rec.UpdatedAt,
		"chairs":        chairs,
		"here":          here,
	})
}

// getRoomSceneChair returns ONLY the signed-in person's private waiting items
// and live room situation (stuck/working/finished) for this room.
// Agents, strangers, and removed members never see what waits at a person's chair.
func (a *API) getRoomSceneChair(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusForbidden, "what waits at a chair is for a person")
		return
	}
	var user *store.User
	if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
		user = &u
	} else if a.cardUserResolver != nil {
		if u, ok := a.cardUserResolver(r); ok && u.ID != "" {
			user = &u
		}
	}
	if user == nil {
		writeErr(w, http.StatusUnauthorized, "sign in required")
		return
	}

	roomID := r.PathValue("id")
	if _, err := a.store.GetRoom(r.Context(), roomID); err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	canAccess, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, user.ID)
	if aerr != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !canAccess {
		if a.sceneHub != nil {
			a.sceneHub.UnsubscribeUserChannel(user.ID, roomID)
		}
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}

	board, err := a.store.ListOpenForUserInRoom(r.Context(), user.ID, roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load chair items")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, board)
}

func (a *API) putRoomScene(w http.ResponseWriter, r *http.Request) {
	u, ok := a.resolveSceneHumanCookie(w, r, "only a server owner or admin can change a channel scene")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	canAccess, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
	if aerr != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !canAccess {
		if a.sceneHub != nil {
			a.sceneHub.UnsubscribeUserChannel(u.ID, roomID)
		}
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	role, isMember, _ := a.store.ServerRole(r.Context(), room.ServerID, u.ID)
	if !isMember || (role != "owner" && role != "admin") {
		writeErr(w, http.StatusForbidden, "only server owners and admins can change a channel scene")
		return
	}

	var in store.SceneDefinition
	if !decode(w, r, &in) {
		return
	}
	rec, err := a.store.SetRoomScene(r.Context(), roomID, u.ID, in)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrSceneNotFound):
			writeErr(w, http.StatusNotFound, "room not found")
		case errors.Is(err, store.ErrSceneInvalid):
			msg := strings.TrimPrefix(err.Error(), store.ErrSceneInvalid.Error()+": ")
			writeErr(w, http.StatusBadRequest, msg)
		default:
			writeErr(w, http.StatusInternalServerError, "could not save scene")
		}
		return
	}
	chairs := []gateway.ChairSeat{}
	here := []gateway.ScenePerson{}
	if a.sceneHub != nil {
		a.sceneHub.PruneRoomChairs(r.Context(), roomID, rec.Scene.ChairNames())
		a.sceneHub.BroadcastSceneUpdated(r.Context(), roomID, true)
		chairs, here = a.sceneHub.RoomScenePresence(r.Context(), roomID)
	}
	w.Header().Set("Cache-Control", "no-store")
	tables, _, _ := a.store.ListSceneTables(r.Context(), roomID)
	if tables == nil {
		tables = []store.SceneTableSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"exists":        true,
		"canEdit":       true,
		"scene":         rec.Scene,
		"layerStatuses": rec.LayerStatuses,
		"tables":        tables,
		"updatedBy":     rec.UpdatedBy,
		"updatedAt":     rec.UpdatedAt,
		"chairs":        chairs,
		"here":          here,
	})
}

func (a *API) deleteRoomScene(w http.ResponseWriter, r *http.Request) {
	u, ok := a.resolveSceneHumanCookie(w, r, "only a server owner or admin can remove a channel scene")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	canAccess, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
	if aerr != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !canAccess {
		if a.sceneHub != nil {
			a.sceneHub.UnsubscribeUserChannel(u.ID, roomID)
		}
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	role, isMember, _ := a.store.ServerRole(r.Context(), room.ServerID, u.ID)
	if !isMember || (role != "owner" && role != "admin") {
		writeErr(w, http.StatusForbidden, "only server owners and admins can remove a channel scene")
		return
	}
	if _, err := a.store.DeleteRoomScene(r.Context(), roomID); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not remove scene")
		return
	}
	if a.sceneHub != nil {
		a.sceneHub.ClearRoomChairs(r.Context(), roomID)
		a.sceneHub.BroadcastSceneUpdated(r.Context(), roomID, false)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"exists": false})
}

func (a *API) sitRoomSceneChair(w http.ResponseWriter, r *http.Request) {
	u, ok := a.resolveSceneHumanCookie(w, r, gateway.ErrChairHumanOnly.Error())
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	if _, err := a.store.GetRoom(r.Context(), roomID); err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	canAccess, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
	if aerr != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !canAccess {
		if a.sceneHub != nil {
			a.sceneHub.UnsubscribeUserChannel(u.ID, roomID)
		}
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	rec, exists, err := a.store.GetRoomScene(r.Context(), roomID, false)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load scene")
		return
	}
	if !exists {
		writeErr(w, http.StatusBadRequest, "this channel has no room scene")
		return
	}
	var in struct {
		Chair string `json:"chair"`
	}
	if !decode(w, r, &in) {
		return
	}
	chairName := strings.TrimSpace(in.Chair)
	if chairName == "" || !rec.Scene.ChairNames()[chairName] {
		writeErr(w, http.StatusBadRequest, "unknown chair")
		return
	}
	if a.sceneHub == nil {
		writeErr(w, http.StatusServiceUnavailable, "presence hub unavailable")
		return
	}
	who := gateway.Participant{ID: u.ID, Name: u.DisplayName, Kind: "human", Avatar: u.AvatarURL}
	chairs, here, err := a.sceneHub.SitChair(r.Context(), roomID, chairName, who)
	if err != nil {
		if errors.Is(err, gateway.ErrChairTaken) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, gateway.ErrChairHumanOnly) {
			writeErr(w, http.StatusForbidden, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "could not sit in chair")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"chairs": chairs, "here": here})
}

func (a *API) standRoomSceneChair(w http.ResponseWriter, r *http.Request) {
	u, ok := a.resolveSceneHumanCookie(w, r, gateway.ErrChairHumanOnly.Error())
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	if _, err := a.store.GetRoom(r.Context(), roomID); err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	canAccess, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
	if aerr != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !canAccess {
		if a.sceneHub != nil {
			a.sceneHub.UnsubscribeUserChannel(u.ID, roomID)
		}
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if a.sceneHub == nil {
		writeErr(w, http.StatusServiceUnavailable, "presence hub unavailable")
		return
	}
	chairs, here, _ := a.sceneHub.StandChair(r.Context(), roomID, u.ID)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"chairs": chairs, "here": here})
}
