// Package httpapi is the REST surface over the platform store. Every handler
// runs behind the auth middleware (the user is in the request context).
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/bridge"
	"github.com/cpuchip/ai-chattermax/internal/call"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/filestore"
	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/jackc/pgx/v5"
)

// AccessSyncer propagates persona access, locked-room membership, server roles,
// and room working-state changes to live gateway connections.
type AccessSyncer interface {
	DisconnectPersonaKey(personaID, keyID string)
	DisconnectPersona(personaID string)
	UnsubscribePersonaChannel(personaID, channel string)
	UnsubscribeUserChannel(userID, channel string)
	SendRoomAdded(userID string, room store.Room)
	SendDMAdded(userID string, dm store.DMSummary, hasUnread bool)
	SendDMDeleted(userID, dmID string)
	SendRoomReadMark(userID, serverID, roomID string, lastReadNum int64, lastReadID string, unreadCount int, countedToNum int64)
	BroadcastRoomMembersChanged(roomID string)
	BroadcastServerRolesChanged(serverID string, userIDs []string)
	BroadcastSharedLinesChanged(serverID string, userIDs []string)
	UpdatePersonaPolicy(personaID, policy string)
	UpdatePersonaPaused(persona store.Persona)
	UpdatePersonaRoomGrant(personaID, roomID string, grant store.PersonaRoomGrant)
	RefreshPersonaPassiveRooms(personaID string, passive map[string]bool)
	BroadcastRoomUpdated(room store.Room)
	BroadcastSystemMessage(roomID string, msg store.Message)
	BroadcastUserAvatar(userID, avatarURL string, peerIDs []string)
}

// API holds the dependencies for the REST handlers.
type API struct {
	store            *store.Store
	authMode         string
	dnd              *dnd.Client
	syncer           AccessSyncer
	filesEnabled     bool
	voiceEnabled     bool
	voiceHash        string
	voiceDownloadMB  int
	bridge           *bridge.Service
	cardBroadcaster        CardBroadcaster
	taskBroadcaster        TaskBroadcaster
	cardUserResolver       func(*http.Request) (store.User, bool)
	pictureNoteBroadcaster PictureNoteBroadcaster
	msgBroadcaster         MessageActionBroadcaster
	sceneHub               SceneHub
	fileStore              filestore.Store
	trustedProxies         []netip.Prefix
	attachPresence         AttachPresence
	attachLimOnce          sync.Once
	attachLim              *attachLimiterState
	sharedClock            func() time.Time
	shipAsset              *ship.Asset
	shipAboardFn           func(serverID string) int
	shipUserResolver       func(*http.Request) (store.User, bool)
	callMgr                *call.Manager
	callQuiet              *call.QuietCoordinator
	callProxy              *call.Proxy
}

// SetFilesEnabled records whether channel file attachments are active so
// GET /api/config can tell browsers and agent clients.
func (a *API) SetFilesEnabled(on bool) { a.filesEnabled = on }

// SetVoiceConfig records whether self-hosted browser speech-to-text assets are
// available on this server along with their checksum token and transfer size.
func (a *API) SetVoiceConfig(enabled bool, hash string, downloadMB int) {
	a.voiceEnabled = enabled
	a.voiceHash = hash
	a.voiceDownloadMB = downloadMB
}

// SetBridgeService attaches the in-memory Bridge projection service.
func (a *API) SetBridgeService(b *bridge.Service) { a.bridge = b }

// New builds the API. dndClient may be disabled (no URL) — the /api/dnd/*
// routes then answer 501.
func New(st *store.Store, authMode string, dndClient *dnd.Client) *API {
	return &API{store: st, authMode: authMode, dnd: dndClient}
}

// SetAccessSyncer attaches the live gateway hub so persona updates apply to
// open connections immediately.
func (a *API) SetAccessSyncer(s AccessSyncer) {
	a.syncer = s
}

// Register attaches the (authenticated) REST routes to a mux. The caller wraps
// these with the auth.Required middleware; /api/config is registered separately
// (public) by main.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/servers", a.listServers)
	mux.HandleFunc("POST /api/servers", a.createServer)
	mux.HandleFunc("POST /api/servers/join", a.joinServer)
	mux.HandleFunc("GET /api/servers/{id}", a.getServer)
	mux.HandleFunc("GET /api/servers/{id}/bridge", a.getServerBridge)
	mux.HandleFunc("GET /api/servers/{id}/ship/config", a.getServerShipConfig)
	mux.HandleFunc("GET /api/servers/{id}/giphy", a.getServerGiphy)
	mux.HandleFunc("PATCH /api/servers/{id}/giphy", a.updateServerGiphy)
	mux.HandleFunc("POST /api/servers/{id}/invites", a.createInvite)
	mux.HandleFunc("GET /api/servers/{id}/invites", a.listInvites)
	mux.HandleFunc("DELETE /api/servers/{id}/invites/{inviteId}", a.revokeInvite)
	mux.HandleFunc("GET /api/servers/{id}/rooms", a.listRooms)
	mux.HandleFunc("GET /api/servers/{id}/calls", a.listServerCalls)
	mux.HandleFunc("GET /api/servers/{id}/unread", a.listServerUnreads)
	mux.HandleFunc("POST /api/servers/{id}/read-marks/init", a.initServerReadMarks)
	mux.HandleFunc("PUT /api/rooms/{id}/read", a.markRoomRead)
	mux.HandleFunc("POST /api/servers/{id}/rooms", a.createRoom)
	mux.HandleFunc("GET /api/servers/{id}/search", a.serverSearch)
	mux.HandleFunc("POST /api/me/avatar", a.uploadMyAvatar)
	mux.HandleFunc("DELETE /api/me/avatar", a.deleteMyAvatar)
	mux.HandleFunc("GET /api/avatars/{key}", a.serveAvatar)
	mux.HandleFunc("PATCH /api/servers/{id}/members/{userId}/role", a.updateServerMemberRole)
	mux.HandleFunc("GET /api/rooms/{id}/members", a.listRoomMembers)
	mux.HandleFunc("POST /api/rooms/{id}/members", a.addRoomMember)
	mux.HandleFunc("DELETE /api/rooms/{id}/members/{userId}", a.removeRoomMember)
	mux.HandleFunc("GET /api/rooms/{id}/call", a.getRoomCall)
	mux.HandleFunc("POST /api/rooms/{id}/call/join", a.joinRoomCall)
	mux.HandleFunc("POST /api/rooms/{id}/call/leave", a.leaveRoomCall)
	mux.HandleFunc("POST /api/rooms/{id}/call/share/start", a.startRoomCallShare)
	mux.HandleFunc("POST /api/rooms/{id}/call/share/stop", a.stopRoomCallShare)
	mux.HandleFunc("POST /api/rooms/{id}/call/extend", a.extendRoomCall)
	mux.HandleFunc("POST /api/rooms/{id}/personas", a.addRoomPersona)
	mux.HandleFunc("DELETE /api/rooms/{id}/personas/{personaId}", a.removeRoomPersona)
	mux.HandleFunc("GET /api/servers/{id}/registry", a.registry)
	mux.HandleFunc("GET /api/servers/{id}/personas", a.listPersonas)
	mux.HandleFunc("POST /api/servers/{id}/personas", a.createPersona)
	mux.HandleFunc("PATCH /api/personas/{id}", a.updatePersona)
	mux.HandleFunc("PATCH /api/personas/{id}/pause", a.pausePersona)
	mux.HandleFunc("DELETE /api/personas/{id}", a.deletePersona)
	mux.HandleFunc("GET /api/personas/{id}/keys", a.listPersonaKeys)
	mux.HandleFunc("POST /api/personas/{id}/keys", a.mintKey)
	mux.HandleFunc("DELETE /api/personas/{id}/keys/{keyId}", a.revokePersonaKey)
	mux.HandleFunc("GET /api/personas/{id}/grants", a.listPersonaGrants)
	mux.HandleFunc("POST /api/personas/{id}/grants", a.grantPersona)
	mux.HandleFunc("PATCH /api/personas/{id}/grants/{roomId}", a.updatePersonaGrant)
	mux.HandleFunc("DELETE /api/personas/{id}/grants/{roomId}", a.revokePersonaGrant)
	mux.HandleFunc("PATCH /api/rooms/{id}/work", a.updateRoomWork)
	mux.HandleFunc("GET /api/rooms/{id}/usage", a.roomUsage)
	mux.HandleFunc("GET /api/rooms/{id}/notifications", a.getRoomNotificationPref)
	mux.HandleFunc("PUT /api/rooms/{id}/notifications", a.setRoomNotificationPref)
	mux.HandleFunc("GET /api/rooms/{id}/messages", a.roomMessages)
	mux.HandleFunc("GET /api/rooms/{id}/threads/{messageId}", a.roomThread)
	mux.HandleFunc("GET /api/rooms/{id}/messages/around/{messageId}", a.roomMessagesAround)
	mux.HandleFunc("PATCH /api/rooms/{id}/messages/{messageId}", a.editRoomMessage)
	mux.HandleFunc("DELETE /api/rooms/{id}/messages/{messageId}", a.deleteRoomMessage)
	mux.HandleFunc("GET /api/rooms/{id}/pins", a.listRoomPins)
	mux.HandleFunc("POST /api/rooms/{id}/pins", a.pinRoomMessage)
	mux.HandleFunc("DELETE /api/rooms/{id}/pins/{messageId}", a.unpinRoomMessage)
	mux.HandleFunc("GET /api/rooms/{id}/search", a.roomSearch)
	mux.HandleFunc("GET /api/rooms/{id}/cards", a.listRoomCards)
	mux.HandleFunc("GET /api/me/open", a.getMeOpen)
	mux.HandleFunc("GET /api/rooms/{id}/tasks", a.listRoomTasks)
	mux.HandleFunc("POST /api/rooms/{id}/tasks", a.createRoomTask)
	mux.HandleFunc("GET /api/tasks/{id}", a.getTask)
	mux.HandleFunc("DELETE /api/tasks/{id}", a.deleteTask)
	mux.HandleFunc("PATCH /api/tasks/{id}/face", a.updateTaskFace)
	mux.HandleFunc("PUT /api/tasks/{id}/goal", a.setTaskGoal)
	mux.HandleFunc("POST /api/tasks/{id}/goal/redact", a.redactTaskGoal)
	mux.HandleFunc("POST /api/tasks/{id}/promise", a.promiseTask)
	mux.HandleFunc("DELETE /api/tasks/{id}/promise", a.releaseTaskPromise)
	mux.HandleFunc("POST /api/tasks/{id}/stuck", a.setTaskStuck)
	mux.HandleFunc("POST /api/tasks/{id}/handin", a.submitTaskHandin)
	mux.HandleFunc("POST /api/tasks/{id}/links", a.addTaskLink)
	mux.HandleFunc("DELETE /api/tasks/{id}/links/{linkId}", a.removeTaskLink)
	mux.HandleFunc("GET /api/rooms/{id}/attachments/{attachmentId}/notes", a.listRoomPictureNotes)
	mux.HandleFunc("POST /api/rooms/{id}/attachments/{attachmentId}/notes", a.createRoomPictureNote)
	mux.HandleFunc("GET /api/cards/{id}", a.getCard)
	mux.HandleFunc("GET /api/messages/by-num/{num}", a.messageByNum)
	mux.HandleFunc("GET /api/commands", a.listCommands)
	a.registerDND(mux)
	mux.HandleFunc("GET /api/notifications", a.listNotifications)
	mux.HandleFunc("POST /api/notifications/read", a.readNotifications)
	mux.HandleFunc("GET /api/dms", a.listMyDMs)
	mux.HandleFunc("POST /api/dms", a.openDM)
	mux.HandleFunc("POST /api/attach/lookup", a.attachLookup)
	mux.HandleFunc("POST /api/attach/approve", a.attachApprove)
	mux.HandleFunc("GET /api/attach/status/{id}", a.attachStatus)
	mux.HandleFunc("GET /api/dms/{id}/messages", a.dmMessages)
	mux.HandleFunc("GET /api/dms/{id}/messages/around/{messageId}", a.dmMessagesAround)
	mux.HandleFunc("PATCH /api/dms/{id}/messages/{messageId}", a.editDMMessage)
	mux.HandleFunc("DELETE /api/dms/{id}/messages/{messageId}", a.deleteDMMessage)
	mux.HandleFunc("DELETE /api/dms/{id}", a.deleteDM)
}

// PersonaMessageByNumHandler returns a single message by its monotonic #num,
// authed by persona key and gated on room/DM access.
func (a *API) PersonaMessageByNumHandler(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	p, ok, err := a.store.ValidatePersonaKey(r.Context(), strings.TrimSpace(key))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, 401, "invalid persona key")
		return
	}
	num, err := strconv.ParseInt(strings.TrimPrefix(r.PathValue("num"), "#"), 10, 64)
	if err != nil || num <= 0 {
		writeErr(w, 400, "invalid message number")
		return
	}
	m, err := a.store.GetMessageByNum(r.Context(), num)
	if err != nil {
		writeErr(w, 404, "message not found")
		return
	}
	allowed := false
	if m.RoomID != "" {
		allowed, _ = a.store.PersonaCanAccessRoom(r.Context(), p.ID, m.RoomID)
	} else if m.DMID != "" {
		allowed, _ = a.store.PersonaCanAccessDM(r.Context(), m.DMID, p.ID)
	}
	if !allowed {
		writeErr(w, 404, "message not found")
		return
	}
	writeJSON(w, 200, m)
}

func (a *API) messageByNum(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	num, err := strconv.ParseInt(strings.TrimPrefix(r.PathValue("num"), "#"), 10, 64)
	if err != nil || num <= 0 {
		writeErr(w, 400, "invalid message number")
		return
	}
	m, err := a.store.GetMessageByNum(r.Context(), num)
	if err != nil {
		writeErr(w, 404, "message not found")
		return
	}
	allowed := false
	if m.RoomID != "" {
		allowed, _ = a.store.UserCanAccessRoom(r.Context(), m.RoomID, u.ID)
	} else if m.DMID != "" {
		allowed, _ = a.store.UserCanAccessDM(r.Context(), m.DMID, u.ID)
	}
	if !allowed {
		writeErr(w, 404, "message not found")
		return
	}
	writeJSON(w, 200, m)
}

// PersonaRoomsHandler is authed by a PERSONA KEY (not the user cookie): a host
// presents its key and gets the persona's granted rooms, so it can subscribe to
// all of them and a model can see its own access. Registered as a public route
// (it does its own auth). Key via ?key= or "Authorization: Bearer <key>".
func (a *API) PersonaRoomsHandler(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	p, ok, err := a.store.ValidatePersonaKey(r.Context(), strings.TrimSpace(key))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, 401, "invalid persona key")
		return
	}
	rooms, err := a.store.PersonaRooms(r.Context(), p.ID)
	if err != nil {
		writeErr(w, 500, "could not load rooms")
		return
	}
	alreadyConnected := false
	if a.attachPresence != nil {
		alreadyConnected, _, _ = a.attachPresence.PersonaLiveStatus(p.ID)
	}
	writeJSON(w, 200, map[string]any{
		"persona": map[string]any{
			"id":                     p.ID,
			"slug":                   p.Slug,
			"displayName":            p.DisplayName,
			"respondPolicy":          store.WireRespondPolicy(p.RespondPolicy),
			"effectiveRespondPolicy": p.RespondPolicy,
			"paused":                 p.Paused,
		},
		"rooms":            orEmpty(rooms),
		"alreadyConnected": alreadyConnected,
	})
}

// listCommands returns the slash-command registry — the composer autocomplete
// is data-driven from this, so new commands (e.g. dnd-tools' /char) appear
// without frontend changes.
func (a *API) listCommands(w http.ResponseWriter, r *http.Request) {
	cmds := []map[string]string{
		{"name": "roll", "args": "2d6+3 [comment] | d20 adv|dis", "help": "Roll dice — the server rolls, in the open"},
		{"name": "initiative", "args": "start [comment]", "help": "Call for initiative — opens the turn-order panel"},
		{"name": "init", "args": "(bare = your sheet's DEX) | +3 | add <name> +2 | next | remove <name> | end — all take [comment]", "help": "Join / run the turn order — bare /init pulls DEX from your character sheet"},
		{"name": "me", "args": "does something", "help": "Emote as yourself, in italics"},
		{"name": "mood", "args": "😎 (empty clears)", "help": "Set your roster mood"},
	}
	showDND := false
	if a.dnd.Enabled() {
		if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
			if member, err := a.store.UserIsMemberOfAnyServer(r.Context(), u.ID, a.dnd.AllowedServerIDs()); err == nil && member {
				showDND = true
			}
		}
	}
	if showDND {
		// The dnd: group is shown by the composer only in rooms with a bound
		// campaign; /dnd + /campaign (the switch itself) show everywhere.
		cmds = append(cmds,
			map[string]string{"name": "dnd", "args": "enable [campaign] | disable", "help": "Turn this room into a D&D table (binds a campaign — room admins)"},
			map[string]string{"name": "campaign", "args": "| bind <name> | unbind", "help": "Show or change the room's campaign"},
			map[string]string{"name": "attack", "args": "the goblin with longsword", "help": "Attack from your sheet — rolls to hit; damage follows the DM's call", "group": "dnd"},
			map[string]string{"name": "check", "args": "stealth | perception | str", "help": "Roll a skill or ability check from your sheet", "group": "dnd"},
			map[string]string{"name": "save", "args": "dex | wis", "help": "Roll a saving throw from your sheet", "group": "dnd"},
			map[string]string{"name": "cast", "args": "fireball [@5]", "help": "Cast a known spell — spends the slot", "group": "dnd"},
			map[string]string{"name": "hp", "args": "-5 | +3 [character]", "help": "Apply damage or healing to a sheet", "group": "dnd"},
			map[string]string{"name": "char", "args": "[character]", "help": "Open the character sheet panel", "group": "dnd"},
			map[string]string{"name": "archive", "args": "", "help": "Archive the session — personas log and rotate (room admins)", "group": "dnd"},
			map[string]string{"name": "resume", "args": "", "help": "Resume the program from the campaign log (room admins)", "group": "dnd"},
		)
	}
	writeJSON(w, 200, cmds)
}

// listNotifications returns the caller's latest mention alerts.
func (a *API) listNotifications(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	ns, err := a.store.ListNotifications(r.Context(), u.ID, 50)
	if err != nil {
		writeErr(w, 500, "could not load notifications")
		return
	}
	if unread, uerr := a.store.CountUnreadNotifications(r.Context(), u.ID); uerr == nil {
		w.Header().Set("X-Unread-Count", strconv.Itoa(unread))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, orEmpty(ns))
}

// readNotifications marks the given ids read; with an empty body or no ids it
// marks everything read.
func (a *API) readNotifications(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	var in struct {
		IDs []string `json:"ids"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in) // empty body = mark all
	if err := a.store.MarkNotificationsRead(r.Context(), u.ID, in.IDs); err != nil {
		writeErr(w, 500, "could not mark notifications read")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) getRoomNotificationPref(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	pref, err := a.store.GetRoomNotificationPref(r.Context(), u.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrRoomNotifNotFound) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load notification setting")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, pref)
}

func (a *API) setRoomNotificationPref(w http.ResponseWriter, r *http.Request) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return
	}
	u, _ := auth.UserFrom(r.Context())
	var in struct {
		Mode string `json:"mode"`
	}
	if !decode(w, r, &in) {
		return
	}
	pref, err := a.store.SetRoomNotificationPref(r.Context(), u.ID, r.PathValue("id"), in.Mode)
	if errors.Is(err, store.ErrRoomNotifNotFound) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if errors.Is(err, store.ErrRoomNotifBadMode) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save notification setting")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, pref)
}

// PersonaDMsHandler is authed by a PERSONA KEY: a host gets the persona's DM
// threads so it can subscribe to them. Public route (does its own key auth).
func (a *API) PersonaDMsHandler(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	p, ok, err := a.store.ValidatePersonaKey(r.Context(), strings.TrimSpace(key))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, 401, "invalid persona key")
		return
	}
	dms, err := a.store.PersonaDMs(r.Context(), p.ID)
	if err != nil {
		writeErr(w, 500, "could not load dms")
		return
	}
	writeJSON(w, 200, map[string]any{"dms": orEmpty(dms)})
}

// PersonaProfileHandler is authed by a PERSONA KEY: the host that runs a
// persona pushes identity changes here so the platform's name for the persona
// never drifts from the host registry's (drift = the persona stops recognizing
// its own name in addressing). Display name only — slug and grants stay
// admin-owned. Public route (does its own key auth).
func (a *API) PersonaProfileHandler(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	p, ok, err := a.store.ValidatePersonaKey(r.Context(), strings.TrimSpace(key))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	if !ok {
		writeErr(w, 401, "invalid persona key")
		return
	}
	if p.Paused {
		writeErr(w, http.StatusForbidden, "this agent is paused")
		return
	}
	var in struct {
		DisplayName string `json:"displayName"`
	}
	if !decode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.DisplayName)
	if name == "" || len([]rune(name)) > 64 {
		writeErr(w, 400, "displayName must be 1-64 characters")
		return
	}
	if name != p.DisplayName {
		if err := a.store.SetPersonaDisplayName(r.Context(), p.ID, name); err != nil {
			writeErr(w, 500, "could not update persona")
			return
		}
	}
	writeJSON(w, 200, map[string]string{"slug": p.Slug, "displayName": name})
}

// ConfigHandler is public — tells the client which auth mode is in effect.
func (a *API) ConfigHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"authMode":        a.authMode,
		"filesEnabled":    a.filesEnabled,
		"voiceEnabled":    a.voiceEnabled,
		"voiceHash":       a.voiceHash,
		"voiceDownloadMB": a.voiceDownloadMB,
		"callsEnabled":    a.callMgr != nil,
	})
}

// --- servers ----------------------------------------------------------------

func (a *API) listServers(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	servers, err := a.store.ListServersForUser(r.Context(), u.ID)
	if err != nil {
		writeErr(w, 500, "could not list servers")
		return
	}
	writeJSON(w, 200, orEmpty(servers))
}

func (a *API) createServer(w http.ResponseWriter, r *http.Request) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	u, _ := auth.UserFrom(r.Context())
	var in struct{ Name, Slug string }
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeErr(w, 400, "name is required")
		return
	}
	slug := slugify(firstNonEmpty(in.Slug, in.Name))
	var created store.Server
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   "user",
		ActorID:     u.ID,
		OpKind:      "server.create",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("server.create", slug, in.Name),
	}, func(txCtx context.Context) (int, []string, error) {
		sv, err := a.store.CreateServer(txCtx, slug, in.Name, u.ID)
		if err != nil {
			return 0, nil, err
		}
		created = sv
		return 201, []string{sv.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeErr(w, 400, "could not create server (slug may be taken)")
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, 404, "server not found")
			return
		}
		_, member, merr := a.store.ServerRoleForUser(r.Context(), res.ResourceIDs[0], u.ID)
		if merr != nil || !member {
			writeErr(w, 404, "server not found")
			return
		}
		fresh, gerr := a.store.GetServer(r.Context(), res.ResourceIDs[0])
		if gerr != nil {
			writeErr(w, 404, "server not found")
			return
		}
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	writeJSON(w, res.StatusCode, created)
}

func (a *API) joinServer(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	var in struct{ Token string }
	if !decode(w, r, &in) {
		return
	}
	sv, err := a.store.ServerByJoinToken(r.Context(), strings.TrimSpace(in.Token))
	if err != nil {
		writeErr(w, 404, "invalid join link")
		return
	}
	if err := a.store.AddServerMember(r.Context(), sv.ID, u.ID, "member"); err != nil {
		writeErr(w, 500, "could not join")
		return
	}
	sv.JoinToken = "" // don't leak the token to a plain member
	writeJSON(w, 200, sv)
}

func (a *API) getServer(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	id := r.PathValue("id")
	role, ok := a.member(w, r, id, u.ID)
	if !ok {
		return
	}
	sv, err := a.store.GetServer(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "server not found")
		return
	}
	// Only owners/admins see the invite token.
	if role != "owner" && role != "admin" {
		sv.JoinToken = ""
	}
	writeJSON(w, 200, sv)
}

// BridgeIngestHandler receives signed whole-list issue snapshots from the
// external sender. It sets a 10-second read deadline, verifies the Ed25519
// signature over the short headers BEFORE reading a single byte of the body,
// then reads at most 8 MiB and verifies the SHA-256 digest.
func (a *API) BridgeIngestHandler(w http.ResponseWriter, r *http.Request) {
	if a.bridge == nil || !a.bridge.Enabled() {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bridge.IngestReadTimeout))
	asOf, sumHex, code, verr := a.bridge.VerifyHeaders(
		r.Header.Get(bridge.AsOfHeader),
		r.Header.Get(bridge.BodySHA256Header),
		r.Header.Get(bridge.SignatureHeader),
	)
	if verr != nil {
		writeErr(w, code, verr.Error())
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, bridge.MaxIngestBytes+1))
	if err != nil {
		writeErr(w, http.StatusRequestTimeout, "could not read body in time")
		return
	}
	code, ierr := a.bridge.IngestVerified(asOf, sumHex, raw)
	if ierr != nil {
		writeErr(w, code, ierr.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) getServerBridge(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if a.bridge == nil || !a.bridge.EnabledFor(serverID) {
		writeJSON(w, http.StatusOK, map[string]bool{"enabled": false})
		return
	}
	snap := a.bridge.Snapshot(u.ID)
	if len(snap.Items) > 0 && a.store != nil {
		snap.Items = a.enrichBridgeItems(r.Context(), serverID, u.ID, snap.Items)
	}
	writeJSON(w, http.StatusOK, snap)
}

func (a *API) enrichBridgeItems(ctx context.Context, serverID, userID string, items []bridge.Item) []bridge.Item {
	rooms, err := a.store.ListRoomsForUser(ctx, serverID, userID)
	if err != nil || len(rooms) == 0 {
		return items
	}
	// Prefer #general first, then the remaining visible rooms in order.
	ordered := make([]store.Room, 0, len(rooms))
	for _, rm := range rooms {
		if strings.EqualFold(rm.Slug, "general") || strings.EqualFold(rm.Name, "general") {
			ordered = append(ordered, rm)
		}
	}
	for _, rm := range rooms {
		if !strings.EqualFold(rm.Slug, "general") && !strings.EqualFold(rm.Name, "general") {
			ordered = append(ordered, rm)
		}
	}

	type roomPersonas struct {
		roomID   string
		personas []store.Persona
	}
	rplist := make([]roomPersonas, 0, len(ordered))
	knownNames := map[string]bool{}
	userMap := a.bridge.UserMapCopy()
	lookupFailed := false
	for _, rm := range ordered {
		ps, perr := a.store.PersonasForRoom(ctx, rm.ID)
		if perr != nil {
			lookupFailed = true
		} else {
			rplist = append(rplist, roomPersonas{roomID: rm.ID, personas: ps})
			for _, p := range ps {
				if s := strings.ToLower(strings.TrimSpace(p.Slug)); s != "" {
					knownNames[s] = true
				}
				if d := strings.ToLower(strings.TrimSpace(p.DisplayName)); d != "" {
					knownNames[d] = true
				}
			}
		}
		if members, merr := a.store.MembersForRoom(ctx, rm.ID); merr != nil {
			lookupFailed = true
		} else {
			for _, m := range members {
				if d := strings.ToLower(strings.TrimSpace(m.DisplayName)); d != "" {
					knownNames[d] = true
				}
				if mapped, ok := userMap[m.UserID]; ok {
					if mn := strings.ToLower(strings.TrimSpace(mapped)); mn != "" {
						knownNames[mn] = true
					}
				}
			}
		}
	}

	resolveOwner := func(ownerRaw string) (string, string, bool) {
		target := strings.ToLower(strings.TrimSpace(ownerRaw))
		if target == "" {
			return "", "", false
		}
		// Pass 1: exact slug match across ALL visible rooms (prefers #general).
		for _, rp := range rplist {
			for _, p := range rp.personas {
				if strings.ToLower(strings.TrimSpace(p.Slug)) == target {
					return p.Slug, rp.roomID, true
				}
			}
		}
		// Pass 2: exact display name (with or without spaces) unique in a room across ALL rooms.
		targetNoSpace := strings.ReplaceAll(target, " ", "")
		for _, rp := range rplist {
			var hits []string
			for _, p := range rp.personas {
				dn := strings.ToLower(strings.TrimSpace(p.DisplayName))
				if dn != "" && (dn == target || strings.ReplaceAll(dn, " ", "") == targetNoSpace) {
					hits = append(hits, p.Slug)
				}
			}
			if len(hits) == 1 {
				return hits[0], rp.roomID, true
			}
			if len(hits) > 1 {
				return "", "", false
			}
		}
		return "", "", false
	}

	out := make([]bridge.Item, len(items))
	copy(out, items)
	for i := range out {
		if out[i].Owner != nil {
			if slug, roomID, ok := resolveOwner(*out[i].Owner); ok {
				out[i].OwnerSlug = slug
				out[i].OwnerRoomID = roomID
			}
		}
		if !lookupFailed && out[i].WaitingOn != nil && strings.TrimSpace(*out[i].WaitingOn) != "" {
			allKnown := true
			for _, part := range strings.Split(*out[i].WaitingOn, ",") {
				w := strings.ToLower(strings.TrimSpace(part))
				if w != "" && !knownNames[w] {
					allKnown = false
					break
				}
			}
			out[i].WaitingKnown = &allKnown
		}
	}
	return out
}

func (a *API) createInvite(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	role, ok := a.member(w, r, serverID, u.ID)
	if !ok {
		return
	}
	if role != "owner" {
		writeErr(w, http.StatusForbidden, "only the server owner can create invites")
		return
	}
	inv, rawToken, err := a.store.CreateInvite(r.Context(), serverID, u.ID, store.DefaultInviteTTL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not create invite")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":        inv.ID,
		"serverId":  inv.ServerID,
		"url":       "/invite/" + rawToken,
		"token":     rawToken,
		"expiresAt": inv.ExpiresAt,
		"createdAt": inv.CreatedAt,
	})
}

func (a *API) listInvites(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	role, ok := a.member(w, r, serverID, u.ID)
	if !ok {
		return
	}
	if role != "owner" {
		writeErr(w, http.StatusForbidden, "only the server owner can view invites")
		return
	}
	list, err := a.store.ListOpenInvites(r.Context(), serverID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not list invites")
		return
	}
	writeJSON(w, http.StatusOK, orEmpty(list))
}

func (a *API) revokeInvite(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	inviteID := r.PathValue("inviteId")
	role, ok := a.member(w, r, serverID, u.ID)
	if !ok {
		return
	}
	if role != "owner" {
		writeErr(w, http.StatusForbidden, "only the server owner can cancel invites")
		return
	}
	revoked, err := a.store.RevokeInvite(r.Context(), serverID, inviteID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not cancel invite")
		return
	}
	if !revoked {
		writeErr(w, http.StatusNotFound, "open invite not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- rooms ------------------------------------------------------------------

func (a *API) listRooms(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	rooms, err := a.store.ListRoomsForUser(r.Context(), serverID, u.ID)
	if err != nil {
		writeErr(w, 500, "could not list rooms")
		return
	}
	if err := a.store.AttachRoomUnreadsForUser(r.Context(), serverID, u.ID, rooms); err != nil {
		writeErr(w, 500, "could not load room unread counts")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, orEmpty(rooms))
}

func (a *API) createRoom(w http.ResponseWriter, r *http.Request) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	role, ok := a.member(w, r, serverID, u.ID)
	if !ok {
		return
	}
	if role != "owner" && role != "admin" {
		writeErr(w, 403, "only owners/admins create rooms")
		return
	}
	var in struct{ Name, Slug, Visibility, Topic string }
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeErr(w, 400, "name is required")
		return
	}
	vis := in.Visibility
	if vis != "private" {
		vis = "public"
	}
	slug := slugify(firstNonEmpty(in.Slug, in.Name))
	var created store.Room
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   "user",
		ActorID:     u.ID,
		OpKind:      "room.create",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("room.create", serverID, slug, in.Name, vis, in.Topic),
	}, func(txCtx context.Context) (int, []string, error) {
		room, err := a.store.CreateRoom(txCtx, serverID, slug, in.Name, vis, in.Topic, u.ID)
		if err != nil {
			return 0, nil, err
		}
		if vis == "private" {
			if err := a.store.AddRoomMember(txCtx, room.ID, u.ID, "moderator"); err != nil {
				return 0, nil, err
			}
		}
		created = room
		return 201, []string{room.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeErr(w, 400, "could not create room (slug may be taken)")
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, 404, "room not found")
			return
		}
		allowed, aerr := a.store.UserCanAccessRoom(r.Context(), res.ResourceIDs[0], u.ID)
		if aerr != nil || !allowed {
			writeErr(w, 404, "room not found")
			return
		}
		fresh, gerr := a.store.GetRoom(r.Context(), res.ResourceIDs[0])
		if gerr != nil || fresh.ServerID != serverID {
			writeErr(w, 404, "room not found")
			return
		}
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	writeJSON(w, res.StatusCode, created)
}

func (a *API) roomMessages(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	if ok, _ := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID); !ok {
		writeErr(w, 403, "no access to this room")
		return
	}
	var (
		msgs []store.Message
		err  error
	)
	if r.URL.Query().Get("threaded") == "1" {
		msgs, err = a.store.ListRoomMessagesTopLevel(r.Context(), roomID, 100)
	} else {
		msgs, err = a.store.ListRoomMessages(r.Context(), roomID, 100)
	}
	if err != nil {
		writeErr(w, 500, "could not load messages")
		return
	}
	_ = a.store.MarkCallsMe(r.Context(), u.ID, msgs)
	writeJSON(w, 200, orEmptyMsgs(msgs))
}

func (a *API) roomSearch(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	if ok, _ := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID); !ok {
		writeErr(w, 403, "no access to this room")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, 200, []store.Message{})
		return
	}
	msgs, err := a.store.SearchRoomMessages(r.Context(), roomID, q, 50)
	if err != nil {
		writeErr(w, 500, "search failed")
		return
	}
	_ = a.store.MarkCallsMe(r.Context(), u.ID, msgs)
	writeJSON(w, 200, orEmptyMsgs(msgs))
}

// updateRoomWork switches a room between 'people' and 'working', sets/extends
// its expiry, or toggles the caller's own server-enforced STOP.
// Any signed-in person who can see the room may set or lift their own stop;
// never an agent. Room mode and timer fields stay restricted to owners/admins.
func (a *API) updateRoomWork(w http.ResponseWriter, r *http.Request) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, 403, "origin not allowed")
		return
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, 403, "only a signed-in person can stop or resume agents")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, 401, "sign in required")
		return
	}
	roomID := r.PathValue("id")
	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil {
		writeErr(w, 404, "room not found")
		return
	}
	if ok, _ := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID); !ok {
		writeErr(w, 404, "room not found")
		return
	}
	role, ok := a.member(w, r, room.ServerID, u.ID)
	if !ok {
		return
	}
	isAdmin := role == "owner" || role == "admin"

	var in struct {
		RoomKind      *string `json:"roomKind"`
		DurationHours *int    `json:"durationHours"`
		ExtendHours   *int    `json:"extendHours"`
		WorkingUntil  *string `json:"workingUntil"`
		WorkingPaused *bool   `json:"workingPaused"`
		PeopleOnly    *bool   `json:"peopleOnly"`
	}
	if !decode(w, r, &in) {
		return
	}

	stopOnly := in.RoomKind == nil && in.DurationHours == nil && in.ExtendHours == nil && in.WorkingUntil == nil && in.PeopleOnly == nil && in.WorkingPaused != nil
	if !stopOnly && !isAdmin {
		writeErr(w, 403, "only owners/admins can change working-room settings")
		return
	}

	var (
		prev    store.Room
		updated store.Room
		changed bool
	)
	if stopOnly {
		prev, updated, changed, err = a.store.SetRoomStopByUser(r.Context(), roomID, u.ID, *in.WorkingPaused, isAdmin)
		if errors.Is(err, store.ErrStopNotOwner) {
			msg := strings.TrimPrefix(err.Error(), store.ErrStopNotOwner.Error()+": ")
			writeErr(w, 403, msg)
			return
		}
		if err != nil {
			writeErr(w, 500, "could not update room")
			return
		}
	} else {
		now := time.Now().UTC()
		prev, updated, err = a.store.UpdateRoomWork(r.Context(), roomID, store.RoomWorkPatch{
			ActorUserID:   u.ID,
			RoomKind:      in.RoomKind,
			DurationHours: in.DurationHours,
			ExtendHours:   in.ExtendHours,
			WorkingUntil:  in.WorkingUntil,
			WorkingPaused: in.WorkingPaused,
			PeopleOnly:    in.PeopleOnly,
		}, now)
		if errors.Is(err, store.ErrStopNotOwner) {
			msg := strings.TrimPrefix(err.Error(), store.ErrStopNotOwner.Error()+": ")
			writeErr(w, 403, msg)
			return
		}
		if errors.Is(err, store.ErrRoomWorkInvalid) {
			msg := strings.TrimPrefix(err.Error(), store.ErrRoomWorkInvalid.Error()+": ")
			writeErr(w, 400, msg)
			return
		}
		if err != nil {
			writeErr(w, 500, "could not update room")
			return
		}
		changed = true
	}
	if hasScene, herr := a.store.RoomHasScene(r.Context(), roomID); herr == nil {
		updated.HasScene = hasScene
	}

	var notice string
	if stopOnly {
		if changed {
			notice = formatRoomStopNotice(u.DisplayName, *in.WorkingPaused, prev, updated)
		}
	} else {
		notice = formatRoomWorkNotice(u.DisplayName, prev, updated, in.ExtendHours)
	}
	if notice != "" {
		if sysMsg, serr := a.store.InsertRoomSystemNotice(r.Context(), roomID, u.ID, notice); serr == nil && a.syncer != nil {
			a.syncer.BroadcastSystemMessage(roomID, sysMsg)
		}
	}
	if changed && a.syncer != nil {
		fresh := updated
		if rfresh, ferr := a.store.GetRoom(r.Context(), roomID); ferr == nil {
			fresh = rfresh
		}
		a.syncer.BroadcastRoomUpdated(fresh)
	}
	writeJSON(w, 200, updated)
}

func formatRoomStopNotice(actor string, stopped bool, prev, next store.Room) string {
	who := strings.TrimSpace(actor)
	if who == "" {
		who = "Someone"
	}
	if stopped {
		if prev.WorkingPaused {
			return fmt.Sprintf("%s also stopped agents in this room.", who)
		}
		return fmt.Sprintf("Agents stopped in this room by %s.", who)
	}
	if next.WorkingPaused && len(next.Stops) > 0 {
		return fmt.Sprintf("%s lifted their stop (still stopped by %s).", who, store.StopHolderNames(next.Stops))
	}
	if next.WorkingPaused && next.WorkingPausedOrphan {
		return fmt.Sprintf("%s lifted their stop (still stopped until an owner or admin resumes).", who)
	}
	return fmt.Sprintf("Agents resumed in this room by %s.", who)
}

func formatRoomWorkNotice(actor string, prev, next store.Room, extendHours *int) string {
	who := strings.TrimSpace(actor)
	if who == "" {
		who = "an admin"
	}
	prevKind := prev.RoomKind
	if prevKind == "" {
		prevKind = "people"
	}
	if prev.PeopleOnly != next.PeopleOnly {
		if next.PeopleOnly {
			if prevKind == "working" {
				return fmt.Sprintf("Only people write here (switched Working room off) by %s.", who)
			}
			return fmt.Sprintf("Only people write here. Agents can still read along (turned on by %s).", who)
		}
		if prevKind != next.RoomKind && next.RoomKind == "working" {
			until := ""
			if next.WorkingUntil != nil {
				until = " until " + next.WorkingUntil.UTC().Format("15:04 UTC")
			}
			return fmt.Sprintf("Working room enabled%s (switched Only people write here off) by %s.", until, who)
		}
		return fmt.Sprintf("Agents can write here again (turned off by %s).", who)
	}
	if prevKind != next.RoomKind {
		if next.RoomKind == "working" {
			until := ""
			if next.WorkingUntil != nil {
				until = " until " + next.WorkingUntil.UTC().Format("15:04 UTC")
			}
			return fmt.Sprintf("Working room enabled%s by %s.", until, who)
		}
		return fmt.Sprintf("Switched back to a people room by %s.", who)
	}
	if prev.WorkingPaused != next.WorkingPaused {
		if next.WorkingPaused {
			return fmt.Sprintf("Agents stopped in this room by %s.", who)
		}
		return fmt.Sprintf("Agents resumed in this room by %s.", who)
	}
	if extendHours != nil && next.WorkingUntil != nil {
		return fmt.Sprintf("Working room extended by %dh until %s by %s.", *extendHours, next.WorkingUntil.UTC().Format("15:04 UTC"), who)
	}
	if next.RoomKind == "working" && next.WorkingUntil != nil {
		return fmt.Sprintf("Working room timer updated to %s by %s.", next.WorkingUntil.UTC().Format("15:04 UTC"), who)
	}
	return ""
}

// roomUsage returns hourly and rolling-24h turn counts per agent and room.
// Enforces room membership strictly: returns 404 for non-members (identical to
// nonexistent rooms) and 401 when signed out (via auth.Required).
func (a *API) roomUsage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	ok, err := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
	if err != nil || !ok {
		writeErr(w, 404, "room not found")
		return
	}
	usage, err := a.store.GetRoomUsage(r.Context(), roomID, time.Now().UTC())
	if err != nil {
		writeErr(w, 404, "room not found")
		return
	}
	writeJSON(w, 200, usage)
}

// --- direct messages --------------------------------------------------------

func (a *API) listMyDMs(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	dms, err := a.store.ListDMsForUser(r.Context(), u.ID)
	if err != nil {
		writeErr(w, 500, "could not list dms")
		return
	}
	writeJSON(w, 200, orEmpty(dms))
}

// openDM finds-or-creates a 1:1 DM with a persona (must be dm-enabled, same
// server) or another user (both members of the given server).
func (a *API) openDM(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	var in struct {
		Kind      string `json:"kind"`
		PersonaID string `json:"personaId"`
		UserID    string `json:"userId"`
		ServerID  string `json:"serverId"`
	}
	if !decode(w, r, &in) {
		return
	}
	switch in.Kind {
	case "user_persona":
		p, err := a.store.GetPersona(r.Context(), in.PersonaID)
		if err != nil || p.Status != "active" {
			writeErr(w, 404, "persona not found")
			return
		}
		if _, ok := a.member(w, r, p.ServerID, u.ID); !ok {
			return
		}
		dm, err := a.store.OpenDMWithPersona(r.Context(), u.ID, in.PersonaID)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if a.syncer != nil {
			if summaries, serr := a.store.DMHumanSummaries(r.Context(), dm.ID); serr == nil {
				for _, item := range summaries {
					a.syncer.SendDMAdded(item.UserID, item.Summary, false)
				}
			}
		}
		writeJSON(w, 200, dm)
	case "user_user":
		if _, ok := a.member(w, r, in.ServerID, u.ID); !ok {
			return
		}
		if _, ok, _ := a.store.ServerRole(r.Context(), in.ServerID, in.UserID); !ok {
			writeErr(w, 400, "that user is not in this server")
			return
		}
		dm, err := a.store.OpenDMWithUser(r.Context(), in.ServerID, u.ID, in.UserID)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if a.syncer != nil {
			if summaries, serr := a.store.DMHumanSummaries(r.Context(), dm.ID); serr == nil {
				for _, item := range summaries {
					a.syncer.SendDMAdded(item.UserID, item.Summary, false)
				}
			}
		}
		writeJSON(w, 200, dm)
	default:
		writeErr(w, 400, "kind must be user_persona or user_user")
	}
}

func (a *API) dmMessages(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	dmID := r.PathValue("id")
	if ok, _ := a.store.UserCanAccessDM(r.Context(), dmID, u.ID); !ok {
		writeErr(w, 403, "no access to this conversation")
		return
	}
	msgs, err := a.store.ListDMMessages(r.Context(), dmID, 100)
	if err != nil {
		writeErr(w, 500, "could not load messages")
		return
	}
	writeJSON(w, 200, orEmptyMsgs(msgs))
}

// deleteDM removes a DM thread (and its messages) — a participant may close it.
func (a *API) deleteDM(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	dmID := r.PathValue("id")
	if ok, _ := a.store.UserCanAccessDM(r.Context(), dmID, u.ID); !ok {
		writeErr(w, 403, "no access to this conversation")
		return
	}
	var participants []string
	if a.syncer != nil {
		participants, _ = a.store.DMHumanUserIDs(r.Context(), dmID)
	}
	if err := a.store.DeleteDM(r.Context(), dmID); err != nil {
		writeErr(w, 500, "could not delete conversation")
		return
	}
	if a.syncer != nil {
		for _, uid := range participants {
			a.syncer.SendDMDeleted(uid, dmID)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- personas ---------------------------------------------------------------

func (a *API) listPersonas(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	personas, err := a.store.ListPersonasForServer(r.Context(), serverID, u.ID)
	if err != nil {
		writeErr(w, 500, "could not list personas")
		return
	}
	writeJSON(w, 200, orEmpty(personas))
}

func (a *API) createPersona(w http.ResponseWriter, r *http.Request) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	var in struct{ Slug, DisplayName, HostRef, AvatarURL string }
	if !decode(w, r, &in) {
		return
	}
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if in.DisplayName == "" {
		writeErr(w, 400, "displayName is required")
		return
	}
	slug := slugify(firstNonEmpty(in.Slug, in.DisplayName))
	avatarURL := store.SanitizeAvatarURL(in.AvatarURL)
	var created store.Persona
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   "user",
		ActorID:     u.ID,
		OpKind:      "persona.create",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("persona.create", serverID, slug, in.DisplayName, avatarURL, in.HostRef),
	}, func(txCtx context.Context) (int, []string, error) {
		p, err := a.store.CreatePersona(txCtx, serverID, u.ID, slug, in.DisplayName, avatarURL, in.HostRef)
		if err != nil {
			return 0, nil, err
		}
		created = p
		return 201, []string{p.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeErr(w, 400, "could not create persona (slug may be taken)")
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, 404, "persona not found")
			return
		}
		fresh, gerr := a.store.GetPersona(r.Context(), res.ResourceIDs[0])
		if gerr != nil || fresh.ServerID != serverID || fresh.Status != "active" {
			writeErr(w, 404, "persona not found")
			return
		}
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	writeJSON(w, res.StatusCode, created)
}

func (a *API) mintKey(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	personaID := r.PathValue("id")
	p, err := a.store.GetPersona(r.Context(), personaID)
	if err != nil {
		writeErr(w, 404, "persona not found")
		return
	}
	if _, ok, err := a.store.ServerRole(r.Context(), p.ServerID, u.ID); err != nil {
		writeErr(w, 500, "could not verify server membership")
		return
	} else if !ok {
		writeErr(w, 404, "persona not found")
		return
	}
	if p.OwnerUserID != u.ID {
		writeErr(w, 403, "only the persona's owner can mint a key")
		return
	}
	var in struct{ Label string }
	_ = decodeOptional(r, &in)
	raw, err := a.store.MintPersonaKey(r.Context(), personaID, in.Label)
	if err != nil {
		writeErr(w, 500, "could not mint key")
		return
	}
	// Shown ONCE — the raw key is never retrievable again.
	writeJSON(w, 201, map[string]string{"key": raw, "personaId": personaID})
}

func (a *API) grantPersona(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "grant a persona into a room")
	if !ok {
		return
	}
	personaID := r.PathValue("id")
	p, err := a.store.GetPersona(r.Context(), personaID)
	if err != nil {
		writeErr(w, 404, "persona not found")
		return
	}
	role, ok := a.member(w, r, p.ServerID, u.ID)
	if !ok {
		return
	}
	if p.OwnerUserID != u.ID && role != "owner" && role != "admin" {
		writeErr(w, 403, "not allowed to grant this persona")
		return
	}
	var in struct {
		RoomID        string          `json:"roomId"`
		WriteMode     *string         `json:"writeMode"`
		RespondPolicy json.RawMessage `json:"respondPolicy"`
	}
	if !decode(w, r, &in) {
		return
	}
	room, err := a.store.GetRoom(r.Context(), in.RoomID)
	if err != nil || room.ServerID != p.ServerID {
		writeErr(w, 400, "room not in this server")
		return
	}
	canAccess, err := a.store.UserCanAccessRoom(r.Context(), in.RoomID, u.ID)
	if err != nil || !canAccess {
		writeErr(w, 403, "no access to this room")
		return
	}
	if in.WriteMode != nil && !store.IsValidWriteMode(*in.WriteMode) {
		writeErr(w, 400, "writeMode must be write, react, or read")
		return
	}
	var rpSet bool
	var rpPtr *string
	if len(in.RespondPolicy) > 0 {
		rpSet = true
		raw := strings.TrimSpace(string(in.RespondPolicy))
		if raw != "null" && raw != `""` {
			var rp string
			if json.Unmarshal(in.RespondPolicy, &rp) != nil || !store.IsValidRespondPolicy(rp) {
				writeErr(w, 400, "respondPolicy must be all, mentioned, judgment, passive, or null")
				return
			}
			rpPtr = &rp
		}
	}
	patch := store.RoomGrantPatch{
		PersonaID:        personaID,
		RoomID:           in.RoomID,
		ActorUserID:      u.ID,
		ActorName:        u.DisplayName,
		ActorIsAdmin:     role == "owner" || role == "admin",
		WriteMode:        in.WriteMode,
		RespondPolicySet: rpSet,
		RespondPolicy:    rpPtr,
	}
	if room.Visibility == "private" {
		if role != "owner" && role != "admin" {
			writeErr(w, 403, "only server owners and admins can add agents to a locked room")
			return
		}
		grant, err := a.store.AddPrivateRoomPersonaWithGrant(r.Context(), in.RoomID, u.ID, personaID, patch)
		if errors.Is(err, store.ErrGrantAdminLocked) {
			writeErr(w, 403, strings.TrimPrefix(err.Error(), store.ErrGrantAdminLocked.Error()+": "))
			return
		}
		if errors.Is(err, store.ErrRoomWorkInvalid) {
			writeErr(w, 400, strings.TrimPrefix(err.Error(), store.ErrRoomWorkInvalid.Error()+": "))
			return
		}
		if err != nil {
			a.writeRoomMemberErr(w, err)
			return
		}
		if a.syncer != nil {
			a.syncer.UpdatePersonaRoomGrant(personaID, in.RoomID, grant)
			a.syncer.BroadcastRoomMembersChanged(in.RoomID)
		}
		writeJSON(w, 200, map[string]any{
			"personaId":              personaID,
			"roomId":                 in.RoomID,
			"writeMode":              grant.WriteMode,
			"writeModeByAdmin":       grant.WriteModeByAdmin,
			"writeModeByName":        grant.WriteModeByName,
			"respondPolicy":          grant.RespondPolicy,
			"respondPolicyByAdmin":   grant.RespondPolicyByAdmin,
			"respondPolicyByName":    grant.RespondPolicyByName,
			"effectiveRespondPolicy": grant.EffectiveRespondPolicy,
		})
		return
	}
	grant, err := a.store.GrantPersonaRoomWithOptions(r.Context(), patch)
	if errors.Is(err, store.ErrGrantAdminLocked) {
		writeErr(w, 403, strings.TrimPrefix(err.Error(), store.ErrGrantAdminLocked.Error()+": "))
		return
	}
	if errors.Is(err, store.ErrRoomWorkInvalid) {
		writeErr(w, 400, strings.TrimPrefix(err.Error(), store.ErrRoomWorkInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeErr(w, 500, "could not grant")
		return
	}
	if a.syncer != nil && (in.WriteMode != nil || rpSet || grant.WriteModeByAdmin || grant.RespondPolicyByAdmin) {
		a.syncer.UpdatePersonaRoomGrant(personaID, in.RoomID, grant)
	}
	writeJSON(w, 200, map[string]any{
		"personaId":              personaID,
		"roomId":                 in.RoomID,
		"writeMode":              grant.WriteMode,
		"writeModeByAdmin":       grant.WriteModeByAdmin,
		"writeModeByName":        grant.WriteModeByName,
		"respondPolicy":          grant.RespondPolicy,
		"respondPolicyByAdmin":   grant.RespondPolicyByAdmin,
		"respondPolicyByName":    grant.RespondPolicyByName,
		"effectiveRespondPolicy": grant.EffectiveRespondPolicy,
	})
}

func (a *API) updatePersonaGrant(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	personaID := r.PathValue("id")
	roomID := r.PathValue("roomId")
	p, err := a.store.GetPersona(r.Context(), personaID)
	if err != nil {
		writeErr(w, 404, "persona not found")
		return
	}
	role, ok := a.member(w, r, p.ServerID, u.ID)
	if !ok {
		return
	}
	isAdmin := role == "owner" || role == "admin"
	if p.OwnerUserID != u.ID && !isAdmin {
		writeErr(w, 403, "not allowed to manage this persona")
		return
	}
	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil || room.ServerID != p.ServerID {
		writeErr(w, 404, "grant not found")
		return
	}
	// Locked rooms beat server admin rank: an admin who is not in the locked
	// room and does not own the agent gets 404 and does not learn it exists.
	if room.Visibility == "private" && p.OwnerUserID != u.ID {
		canAccess, aerr := a.store.UserCanAccessRoom(r.Context(), roomID, u.ID)
		if aerr != nil || !canAccess {
			writeErr(w, 404, "grant not found")
			return
		}
	}
	var in struct {
		WriteMode     *string         `json:"writeMode"`
		RespondPolicy json.RawMessage `json:"respondPolicy"`
	}
	if !decode(w, r, &in) {
		return
	}
	patch := store.RoomGrantPatch{
		PersonaID:    personaID,
		RoomID:       roomID,
		ActorUserID:  u.ID,
		ActorName:    u.DisplayName,
		ActorIsAdmin: isAdmin,
		WriteMode:    in.WriteMode,
	}
	if len(in.RespondPolicy) > 0 {
		patch.RespondPolicySet = true
		raw := strings.TrimSpace(string(in.RespondPolicy))
		if raw != "null" && raw != `""` {
			var rp string
			if json.Unmarshal(in.RespondPolicy, &rp) != nil || !store.IsValidRespondPolicy(rp) {
				writeErr(w, 400, "respondPolicy must be all, mentioned, judgment, passive, or null")
				return
			}
			patch.RespondPolicy = &rp
		}
	}
	grant, err := a.store.UpdatePersonaRoomGrant(r.Context(), patch)
	if errors.Is(err, store.ErrGrantAdminLocked) {
		writeErr(w, 403, strings.TrimPrefix(err.Error(), store.ErrGrantAdminLocked.Error()+": "))
		return
	}
	if errors.Is(err, store.ErrRoomWorkInvalid) {
		writeErr(w, 400, strings.TrimPrefix(err.Error(), store.ErrRoomWorkInvalid.Error()+": "))
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, 404, "grant not found")
		return
	}
	if err != nil {
		writeErr(w, 500, "could not update grant")
		return
	}
	if a.syncer != nil {
		a.syncer.UpdatePersonaRoomGrant(personaID, roomID, grant)
	}
	writeJSON(w, 200, grant)
}

// canManagePersonaRole loads a persona, confirms the user may manage it (its
// owner, or a server owner/admin), and returns the caller's server role.
func (a *API) canManagePersonaRole(w http.ResponseWriter, r *http.Request, personaID string) (store.Persona, string, bool) {
	u, _ := auth.UserFrom(r.Context())
	p, err := a.store.GetPersona(r.Context(), personaID)
	if err != nil {
		writeErr(w, 404, "persona not found")
		return store.Persona{}, "", false
	}
	role, ok := a.member(w, r, p.ServerID, u.ID)
	if !ok {
		return store.Persona{}, "", false
	}
	if p.OwnerUserID != u.ID && role != "owner" && role != "admin" {
		writeErr(w, 403, "not allowed to manage this persona")
		return store.Persona{}, "", false
	}
	return p, role, true
}

// canManagePersona loads a persona and confirms the user may manage it (its
// owner, or a server owner/admin). Writes the error + returns ok=false otherwise.
func (a *API) canManagePersona(w http.ResponseWriter, r *http.Request, personaID string) (store.Persona, bool) {
	p, _, ok := a.canManagePersonaRole(w, r, personaID)
	return p, ok
}

// updatePersona patches mutable persona fields (dmEnabled, respondPolicy, paused).
func (a *API) updatePersona(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	p, role, ok := a.canManagePersonaRole(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	var in struct {
		DMEnabled     *bool   `json:"dmEnabled"`
		RespondPolicy *string `json:"respondPolicy"`
		Paused        *bool   `json:"paused"`
	}
	if !decode(w, r, &in) {
		return
	}
	isServerAdmin := role == "owner" || role == "admin"
	if in.RespondPolicy != nil {
		if !store.IsValidRespondPolicy(*in.RespondPolicy) {
			writeErr(w, 400, "respondPolicy must be all, mentioned, judgment, or passive")
			return
		}
	}
	if in.Paused != nil && !*in.Paused && p.Paused && p.PausedByAdmin && !isServerAdmin {
		writeErr(w, 403, store.ErrPersonaPauseAdminOnly.Error())
		return
	}
	if in.Paused != nil {
		updated, err := a.store.SetPersonaPausedByUser(r.Context(), p.ID, u.ID, u.DisplayName, isServerAdmin, *in.Paused)
		if errors.Is(err, store.ErrPersonaPauseAdminOnly) {
			writeErr(w, 403, store.ErrPersonaPauseAdminOnly.Error())
			return
		}
		if err != nil {
			writeErr(w, 500, "could not update persona")
			return
		}
		a.syncPersonaPaused(r.Context(), updated)
	}
	if in.DMEnabled != nil {
		if err := a.store.SetPersonaDMEnabled(r.Context(), p.ID, *in.DMEnabled); err != nil {
			writeErr(w, 500, "could not update persona")
			return
		}
	}
	if in.RespondPolicy != nil {
		if err := a.store.SetPersonaRespondPolicy(r.Context(), p.ID, *in.RespondPolicy); err != nil {
			writeErr(w, 500, "could not update persona")
			return
		}
		if a.syncer != nil {
			a.syncer.UpdatePersonaPolicy(p.ID, store.WireRespondPolicy(*in.RespondPolicy))
			if passive, perr := a.store.PassiveRoomsForPersona(r.Context(), p.ID); perr == nil {
				a.syncer.RefreshPersonaPassiveRooms(p.ID, passive)
			}
		}
	}
	np, err := a.store.GetPersona(r.Context(), p.ID)
	if err != nil {
		writeErr(w, 500, "could not reload persona")
		return
	}
	writeJSON(w, 200, np)
}

// pausePersona toggles a persona's server-enforced STOP flag (owner or server admin).
func (a *API) pausePersona(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	p, role, ok := a.canManagePersonaRole(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	var in struct {
		Paused bool `json:"paused"`
	}
	if !decode(w, r, &in) {
		return
	}
	isServerAdmin := role == "owner" || role == "admin"
	np, err := a.store.SetPersonaPausedByUser(r.Context(), p.ID, u.ID, u.DisplayName, isServerAdmin, in.Paused)
	if errors.Is(err, store.ErrPersonaPauseAdminOnly) {
		writeErr(w, 403, store.ErrPersonaPauseAdminOnly.Error())
		return
	}
	if err != nil {
		writeErr(w, 500, "could not update persona")
		return
	}
	a.syncPersonaPaused(r.Context(), np)
	writeJSON(w, 200, np)
}

func (a *API) syncPersonaPaused(ctx context.Context, p store.Persona) {
	if a.syncer == nil {
		return
	}
	if rooms, err := a.store.PersonaGrantedRooms(ctx, p.ID); err == nil {
		p.RoomIDs = rooms
	}
	a.syncer.UpdatePersonaPaused(p)
}

// deletePersona soft-deletes a persona (status=disabled): it disappears from
// listings, its keys stop working, and its history is preserved. Owner/admin only.
func (a *API) deletePersona(w http.ResponseWriter, r *http.Request) {
	p, ok := a.canManagePersona(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if err := a.store.DisablePersona(r.Context(), p.ID); err != nil {
		writeErr(w, 500, "could not delete persona")
		return
	}
	if a.syncer != nil {
		a.syncer.DisconnectPersona(p.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// listPersonaKeys returns a persona's keys (metadata only — never the raw key).
func (a *API) listPersonaKeys(w http.ResponseWriter, r *http.Request) {
	p, ok := a.canManagePersona(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	keys, err := a.store.ListPersonaKeys(r.Context(), p.ID)
	if err != nil {
		writeErr(w, 500, "could not list keys")
		return
	}
	writeJSON(w, 200, orEmpty(keys))
}

// revokePersonaKey soft-revokes a key so it stops validating.
func (a *API) revokePersonaKey(w http.ResponseWriter, r *http.Request) {
	p, ok := a.canManagePersona(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	keyID := r.PathValue("keyId")
	if err := a.store.RevokePersonaKey(r.Context(), p.ID, keyID); err != nil {
		writeErr(w, 500, "could not revoke key")
		return
	}
	if a.syncer != nil {
		a.syncer.DisconnectPersonaKey(p.ID, keyID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// listPersonaGrants returns the rooms a persona is granted into, masking details
// for private rooms the caller does not belong to so an agent's owner can still
// see and revoke their own agent's grant without learning the hidden room name.
func (a *API) listPersonaGrants(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	p, ok := a.canManagePersona(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	rooms, err := a.store.PersonaRoomsForUser(r.Context(), p.ID, u.ID)
	if err != nil {
		writeErr(w, 500, "could not list grants")
		return
	}
	writeJSON(w, 200, orEmpty(rooms))
}

// revokePersonaGrant removes a persona's grant to a room. In a locked room,
// the persona's own owner may always withdraw their own agent (even if they
// are outside the room); anybody else must be a server owner or admin inside
// that locked room.
func (a *API) revokePersonaGrant(w http.ResponseWriter, r *http.Request) {
	u, ok := a.requireHumanMutation(w, r, "remove a persona from a room")
	if !ok {
		return
	}
	p, ok := a.canManagePersona(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	roomID := r.PathValue("roomId")
	room, err := a.store.GetRoom(r.Context(), roomID)
	if err != nil || room.ServerID != p.ServerID {
		writeErr(w, 404, "room not found")
		return
	}
	if room.Visibility == "private" {
		if p.OwnerUserID == u.ID {
			if err := a.store.RevokePersonaRoom(r.Context(), p.ID, roomID); err != nil {
				writeErr(w, 500, "could not revoke grant")
				return
			}
		} else {
			if err := a.store.RemovePrivateRoomPersona(r.Context(), roomID, u.ID, p.ID); err != nil {
				a.writeRoomMemberErr(w, err)
				return
			}
		}
		if a.syncer != nil {
			a.syncer.UnsubscribePersonaChannel(p.ID, roomID)
			a.syncer.BroadcastRoomMembersChanged(roomID)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.store.RevokePersonaRoom(r.Context(), p.ID, roomID); err != nil {
		writeErr(w, 500, "could not revoke grant")
		return
	}
	if a.syncer != nil {
		a.syncer.UnsubscribePersonaChannel(p.ID, roomID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- registry ---------------------------------------------------------------

type registryMember struct {
	store.Member
	Personas []store.Persona `json:"personas"`
}

func (a *API) registry(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	serverID := r.PathValue("id")
	if _, ok := a.member(w, r, serverID, u.ID); !ok {
		return
	}
	members, err := a.store.ListServerMembers(r.Context(), serverID)
	if err != nil {
		writeErr(w, 500, "could not load registry")
		return
	}
	personas, err := a.store.ListPersonasForServer(r.Context(), serverID, u.ID)
	if err != nil {
		writeErr(w, 500, "could not load registry")
		return
	}
	byOwner := map[string][]store.Persona{}
	for _, p := range personas {
		byOwner[p.OwnerUserID] = append(byOwner[p.OwnerUserID], p)
	}
	out := make([]registryMember, 0, len(members))
	for _, m := range members {
		out = append(out, registryMember{Member: m, Personas: orEmpty(byOwner[m.UserID])})
	}
	writeJSON(w, 200, out)
}

// --- helpers ----------------------------------------------------------------

// member returns the user's role in a server, writing 403 + false if not a member.
func (a *API) member(w http.ResponseWriter, r *http.Request, serverID, userID string) (string, bool) {
	role, ok, err := a.store.ServerRole(r.Context(), serverID, userID)
	if err != nil || !ok {
		writeErr(w, 403, "not a member of this server")
		return "", false
	}
	return role, true
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = slugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "untitled"
	}
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		writeErr(w, 400, "invalid request body")
		return false
	}
	return true
}

func decodeOptional(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// orEmpty returns a non-nil slice so JSON encodes [] rather than null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func orEmptyMsgs(s []store.Message) []store.Message { return orEmpty(s) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
