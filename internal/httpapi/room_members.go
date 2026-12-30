package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func (a *API) writeRoomMemberErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrRoomNotFound):
		writeErr(w, http.StatusNotFound, "room not found")
	case errors.Is(err, store.ErrRoomNotPrivate):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrRoomForbidden):
		writeErr(w, http.StatusForbidden, "only server owners and admins can manage room members")
	case errors.Is(err, store.ErrNotServerMember):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrPersonaNotInServer):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrPersonaOwnerNotInRoom):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrMemberNotFound):
		writeErr(w, http.StatusNotFound, "member not in this room")
	case errors.Is(err, store.ErrLastRoomManager):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrCannotRemoveOwner):
		writeErr(w, http.StatusForbidden, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "could not update room membership")
	}
}

func (a *API) listRoomMembers(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, http.StatusUnauthorized, "sign in required")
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
	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	role, _, _ := a.store.ServerRole(r.Context(), room.ServerID, u.ID)
	members, err := a.store.MembersForRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load room members")
		return
	}
	personas, err := a.store.PersonasForRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load room agents")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"roomId":     room.ID,
		"visibility": room.Visibility,
		"canManage":  room.Visibility == "private" && (role == "owner" || role == "admin"),
		"members":    orEmpty(members),
		"personas":   orEmpty(personas),
	})
}

func (a *API) addRoomMember(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "add people to a locked room")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	var in struct {
		UserID string `json:"userId"`
	}
	if !decode(w, r, &in) {
		return
	}
	targetID := strings.TrimSpace(in.UserID)
	if !store.IsValidUUID(targetID) {
		writeErr(w, http.StatusBadRequest, "userId is required")
		return
	}
	room, err := a.store.AddPrivateRoomMember(r.Context(), roomID, u.ID, targetID)
	if err != nil {
		a.writeRoomMemberErr(w, err)
		return
	}
	if a.syncer != nil {
		a.syncer.SendRoomAdded(targetID, room)
		a.syncer.BroadcastRoomMembersChanged(roomID)
	}
	members, err := a.store.MembersForRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load room members")
		return
	}
	personas, err := a.store.PersonasForRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load room agents")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"roomId":     room.ID,
		"visibility": room.Visibility,
		"canManage":  true,
		"members":    orEmpty(members),
		"personas":   orEmpty(personas),
	})
}

func (a *API) removeRoomMember(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "remove people from a locked room")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	targetID := strings.TrimSpace(r.PathValue("userId"))
	if !store.IsValidUUID(targetID) {
		writeErr(w, http.StatusNotFound, "member not in this room")
		return
	}
	res, err := a.store.RemovePrivateRoomMember(r.Context(), roomID, u.ID, targetID)
	if err != nil {
		a.writeRoomMemberErr(w, err)
		return
	}
	if a.callMgr != nil {
		a.callMgr.KickUserFromRoom(r.Context(), targetID, roomID, "access_revoked", "You were removed from this channel.")
	}
	if a.syncer != nil {
		a.syncer.UnsubscribeUserChannel(targetID, roomID)
		for _, pid := range res.RemovedPersonaIDs {
			a.syncer.UnsubscribePersonaChannel(pid, roomID)
		}
		if res.DepartedStop != nil {
			a.syncer.BroadcastRoomUpdated(res.DepartedStop.Room)
			who := strings.TrimSpace(res.DepartedStop.Name)
			if who == "" {
				who = "Someone"
			}
			body := who + " is no longer in this room. Their stop is lifted."
			if ownerID, oerr := a.store.RoomOwnerUserID(r.Context(), roomID); oerr == nil && ownerID != "" {
				if sysMsg, serr := a.store.InsertRoomSystemNotice(r.Context(), roomID, ownerID, body); serr == nil {
					a.syncer.BroadcastSystemMessage(roomID, sysMsg)
				}
			}
		}
		a.syncer.BroadcastRoomMembersChanged(roomID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) addRoomPersona(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "add agents to a locked room")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	var in struct {
		PersonaID string `json:"personaId"`
	}
	if !decode(w, r, &in) {
		return
	}
	personaID := strings.TrimSpace(in.PersonaID)
	if !store.IsValidUUID(personaID) {
		writeErr(w, http.StatusBadRequest, "personaId is required")
		return
	}
	if err := a.store.AddPrivateRoomPersona(r.Context(), roomID, u.ID, personaID); err != nil {
		a.writeRoomMemberErr(w, err)
		return
	}
	if a.syncer != nil {
		a.syncer.BroadcastRoomMembersChanged(roomID)
	}
	members, err := a.store.MembersForRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load room members")
		return
	}
	personas, err := a.store.PersonasForRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load room agents")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"roomId":     roomID,
		"visibility": "private",
		"canManage":  true,
		"members":    orEmpty(members),
		"personas":   orEmpty(personas),
	})
}

func (a *API) removeRoomPersona(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "remove agents from a locked room")
	if !ok {
		return
	}
	roomID := r.PathValue("id")
	personaID := strings.TrimSpace(r.PathValue("personaId"))
	if !store.IsValidUUID(personaID) {
		writeErr(w, http.StatusNotFound, "agent not in this room")
		return
	}
	if err := a.store.RemovePrivateRoomPersona(r.Context(), roomID, u.ID, personaID); err != nil {
		a.writeRoomMemberErr(w, err)
		return
	}
	if a.syncer != nil {
		a.syncer.UnsubscribePersonaChannel(personaID, roomID)
		a.syncer.BroadcastRoomMembersChanged(roomID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) updateServerMemberRole(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "change server roles")
	if !ok {
		return
	}
	serverID := r.PathValue("id")
	targetID := strings.TrimSpace(r.PathValue("userId"))
	var in struct {
		Role string `json:"role"`
	}
	if !decode(w, r, &in) {
		return
	}
	role := strings.TrimSpace(strings.ToLower(in.Role))
	updated, err := a.store.UpdateServerMemberRole(r.Context(), serverID, u.ID, targetID, role)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInvalidRole):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, store.ErrCannotChangeOwnRole), errors.Is(err, store.ErrCannotTouchOwner):
			writeErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, store.ErrRoomForbidden):
			writeErr(w, http.StatusForbidden, "only the server owner can change roles")
		case errors.Is(err, store.ErrLastRoomManager):
			writeErr(w, http.StatusConflict, "cannot demote the last owner or admin of a locked room")
		case errors.Is(err, store.ErrMemberNotFound):
			writeErr(w, http.StatusNotFound, "member not found")
		default:
			writeErr(w, http.StatusInternalServerError, "could not update role")
		}
		return
	}
	if a.syncer != nil {
		if members, merr := a.store.ListServerMembers(r.Context(), serverID); merr == nil {
			uids := make([]string, 0, len(members))
			for _, m := range members {
				uids = append(uids, m.UserID)
			}
			a.syncer.BroadcastServerRolesChanged(serverID, uids)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, updated)
}
