package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/call"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

// Client is one live gateway connection.
type Client struct {
	hub    *Hub
	conn   *websocket.Conn
	send   chan []byte
	who          Participant
	keyID        string // persona_keys.id for persona connections; empty for humans
	sessionToken string // session cookie token for human connections; empty for personas
	mu           sync.Mutex
	closed       bool
	shipLatest   []byte        // latest-only coalesced ship.state payload (never queued)
	shipNotify   chan struct{} // buffered(1) wakeup for writePump; nil in bare unit-test clients
	subs         map[string]bool      // channels this client is subscribed to
	passiveRooms map[string]bool      // rooms where this persona is passive (server drops pushes)
	away         map[string]bool      // channels where this tab is currently hidden/away (legacy scene.away)
	hasFocus     bool                 // true once client has reported a focused room via scene.focus
	focusRoom    string               // single room currently viewed by this connection ("" = none)
	subscribedAt time.Time            // when this client first subscribed to a channel
	lastTyping   map[string]time.Time // channel -> last typing frame timestamp
	lastStatus   time.Time            // last non-clear persona status frame timestamp
}

// Hub fans messages out to the clients subscribed to each channel.
type Hub struct {
	mu             sync.RWMutex
	clients        map[*Client]bool
	subs           map[string]map[*Client]bool        // channel -> subscribers
	statuses       map[string]personaStatusRec        // personaID -> explicit status
	chairs         map[string]map[string]*chairRecord // roomID -> chairName -> seat
	peopleOnly     map[string]bool                    // roomID -> true while room is people-only
	dmChans        map[string]bool                    // channel IDs known to be DMs (never room scenes)
	seatGrace      time.Duration
	roomAccess       func(ctx context.Context, roomID string, who Participant) (bool, error)
	roomAccessFilter func(ctx context.Context, roomID string, userIDs []string) (string, []string, error)
	roomPeopleOnly   func(ctx context.Context, roomID string) (bool, error)
	sessionActive    func(ctx context.Context, token string) bool
	shipMgr          *ShipManager
	nowFn            func() time.Time
	bootID           string
}

func newBootID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b[:])
}

// NewHub builds an empty hub.
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[*Client]bool),
		subs:       make(map[string]map[*Client]bool),
		statuses:   make(map[string]personaStatusRec),
		chairs:     make(map[string]map[string]*chairRecord),
		peopleOnly: make(map[string]bool),
		dmChans:    make(map[string]bool),
		bootID:     newBootID(),
	}
}

// BootID returns the unique identifier for this Hub instance so clients can
// tell a server restart apart from a transient client-side line break.
func (h *Hub) BootID() string {
	if h == nil {
		return ""
	}
	return h.bootID
}

func (h *Hub) markChannelDM(channel string) {
	if channel == "" {
		return
	}
	h.mu.Lock()
	if h.dmChans == nil {
		h.dmChans = make(map[string]bool)
	}
	h.dmChans[channel] = true
	h.mu.Unlock()
}

func (h *Hub) register(c *Client) {
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
}

// unregister removes a client from the hub and every channel. It returns:
// - leftChans: channels where this participant has no remaining live sockets (presence leaves)
// - sceneChans: channels whose participant/chair scene state changed
// - awayOnlyChans: channels where only a human's away state changed (human-only broadcast)
func (h *Hub) unregister(c *Client) (leftChans []string, sceneChans []string, awayOnlyChans []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	for ch := range c.subs {
		wasAway := false
		if c.who.Kind == "human" {
			wasAway = h.isUserAwayLocked(ch, c.who.ID)
		}
		if set := h.subs[ch]; set != nil {
			delete(set, c)
			if len(set) == 0 {
				delete(h.subs, ch)
			}
		}
		stillHere := false
		for other := range h.subs[ch] {
			if other.who.ID == c.who.ID {
				stillHere = true
				break
			}
		}
		if !stillHere {
			leftChans = append(leftChans, ch)
			if !h.dmChans[ch] {
				if c.who.Kind == "human" {
					h.startChairGraceLocked(ch, c.who.ID)
				}
				sceneChans = append(sceneChans, ch)
			}
		} else if !h.dmChans[ch] && c.who.Kind == "human" && h.isUserAwayLocked(ch, c.who.ID) != wasAway {
			awayOnlyChans = append(awayOnlyChans, ch)
		}
	}
	clear(c.subs)
	if c.away != nil {
		clear(c.away)
	}
	c.hasFocus = false
	c.focusRoom = ""
	if c.who.Kind == "persona" && !h.hasPersonaConnectionLocked(c.who.ID) {
		delete(h.statuses, c.who.ID)
	}
	return leftChans, sceneChans, awayOnlyChans
}

type disconnectedClient struct {
	client *Client
	who    Participant
	chans  []string
}

func (h *Hub) snapshotWho(c *Client) Participant {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return c.who
}

func (h *Hub) disconnectMatching(match func(*Client) bool) {
	h.mu.Lock()
	var dropped []disconnectedClient
	for c := range h.clients {
		if !match(c) {
			continue
		}
		delete(h.clients, c)
		var chans []string
		for ch := range c.subs {
			if set := h.subs[ch]; set != nil {
				delete(set, c)
				if len(set) == 0 {
					delete(h.subs, ch)
				}
			}
			// Only announce presence leave if no other live socket of the same
			// participant remains subscribed to this channel.
			stillHere := false
			for other := range h.subs[ch] {
				if other.who.ID == c.who.ID {
					stillHere = true
					break
				}
			}
			if !stillHere {
				chans = append(chans, ch)
			}
		}
		clear(c.subs)
		if c.who.Kind == "persona" && !h.hasPersonaConnectionLocked(c.who.ID) {
			delete(h.statuses, c.who.ID)
		}
		dropped = append(dropped, disconnectedClient{client: c, who: c.who, chans: chans})
	}
	h.mu.Unlock()

	for _, d := range dropped {
		who := d.who
		for _, ch := range d.chans {
			h.broadcast(ch, marshal(presenceFrame{Type: "presence", Channel: ch, State: "leave", Who: &who}), d.client)
			h.mu.Lock()
			chairs, here := h.snapshotScenePresenceLocked(ch)
			h.mu.Unlock()
			h.broadcastSceneFrame(ch, chairs, here, d.client)
		}
		d.client.closeSend()
		if d.client.conn != nil {
			_ = d.client.conn.Close()
		}
	}
}

// DisconnectPersonaKey closes every live connection authenticated with the given
// persona key, leaving other keys and participants untouched.
func (h *Hub) DisconnectPersonaKey(personaID, keyID string) {
	if personaID == "" || keyID == "" {
		return
	}
	h.disconnectMatching(func(c *Client) bool {
		return c.who.Kind == "persona" && c.who.ID == personaID && c.keyID == keyID
	})
}

// BroadcastRestarting tells every connected human and persona client that the
// server is about to restart cleanly, so pages show "back in a minute" instead
// of an error and clients reconnect without starting a turn.
func (h *Hub) BroadcastRestarting(message string, retryMs int) {
	if message == "" {
		message = "Back in a minute"
	}
	if retryMs <= 0 {
		retryMs = 1500
	}
	payload := marshal(noticeFrame{
		Type:    "notice",
		Code:    "restarting",
		Message: message,
		RetryMs: retryMs,
	})
	h.mu.RLock()
	targets := make([]*Client, 0, len(h.clients))
	for c := range h.clients {
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// UpdatePersonaPolicy updates the in-memory respondPolicy on every live
// connection for personaID and pushes a wire-safe "policy" frame so agent
// clients switch immediately without reconnecting.
func (h *Hub) UpdatePersonaPolicy(personaID, policy string) {
	if personaID == "" || policy == "" {
		return
	}
	wire := store.WireRespondPolicy(policy)
	h.mu.Lock()
	var targets []*Client
	for c := range h.clients {
		if c.who.Kind == "persona" && c.who.ID == personaID {
			c.who.RespondPolicy = wire
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	payload := marshal(policyFrame{Type: "policy", RespondPolicy: wire})
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// UpdatePersonaRoomGrant updates the live passiveRooms flag for personaID in
// roomID and notifies human UIs watching that room so roster/settings update live.
func (h *Hub) UpdatePersonaRoomGrant(personaID, roomID string, grant store.PersonaRoomGrant) {
	if personaID == "" || roomID == "" {
		return
	}
	isPassive := grant.EffectiveRespondPolicy == "passive"
	h.mu.Lock()
	for c := range h.clients {
		if c.who.Kind == "persona" && c.who.ID == personaID {
			if c.passiveRooms == nil {
				c.passiveRooms = map[string]bool{}
			}
			if isPassive {
				c.passiveRooms[roomID] = true
			} else {
				delete(c.passiveRooms, roomID)
			}
		}
	}
	subs := h.subs[roomID]
	observers := make([]*Client, 0, len(subs))
	for c := range subs {
		if c.who.Kind != "persona" {
			observers = append(observers, c)
		}
	}
	h.mu.Unlock()
	payload := marshal(personaGrantFrame{
		Type:      "persona.grant",
		PersonaID: personaID,
		RoomID:    roomID,
		Grant:     grant,
	})
	for _, c := range observers {
		c.enqueue(payload)
	}
}

// RefreshPersonaPassiveRooms replaces the live passiveRooms set on every open
// socket for personaID (used when the agent's default respondPolicy changes).
func (h *Hub) RefreshPersonaPassiveRooms(personaID string, passive map[string]bool) {
	if personaID == "" {
		return
	}
	h.mu.Lock()
	for c := range h.clients {
		if c.who.Kind == "persona" && c.who.ID == personaID {
			next := make(map[string]bool, len(passive))
			for rid, v := range passive {
				if v {
					next[rid] = true
				}
			}
			c.passiveRooms = next
		}
	}
	h.mu.Unlock()
}

func (h *Hub) setClientPassiveRoom(c *Client, channel string, passive bool) {
	h.mu.Lock()
	if c.passiveRooms == nil {
		c.passiveRooms = map[string]bool{}
	}
	if passive {
		c.passiveRooms[channel] = true
	} else {
		delete(c.passiveRooms, channel)
	}
	h.mu.Unlock()
}

func (c *Client) isPassiveLocked(channel string) bool {
	return c.who.Kind == "persona" && c.passiveRooms != nil && c.passiveRooms[channel]
}

// UpdatePersonaPaused updates the in-memory paused flag on every live
// connection for p.ID, pushes a "persona.paused" frame directly to the
// persona's connections, and broadcasts it to every channel the persona is
// subscribed or granted to so open UIs reflect the pause state immediately.
func (h *Hub) UpdatePersonaPaused(p store.Persona) {
	if p.ID == "" {
		return
	}
	h.mu.Lock()
	var targets []*Client
	chans := make(map[string]bool, len(p.RoomIDs))
	for _, rid := range p.RoomIDs {
		chans[rid] = true
	}
	if p.Paused {
		delete(h.statuses, p.ID)
	}
	for c := range h.clients {
		if c.who.Kind == "persona" && c.who.ID == p.ID {
			c.who.Paused = p.Paused
			targets = append(targets, c)
			for ch := range c.subs {
				chans[ch] = true
			}
		}
	}
	// Collect non-persona subscribers in those channels so we don't double-send to targets.
	targetSet := make(map[*Client]bool, len(targets))
	for _, c := range targets {
		targetSet[c] = true
	}
	var observers []*Client
	seenObs := make(map[*Client]bool)
	clearByChan := make(map[string][]*Client)
	for ch := range chans {
		for c := range h.subs[ch] {
			if !targetSet[c] && !seenObs[c] {
				seenObs[c] = true
				observers = append(observers, c)
			}
			if p.Paused && !targetSet[c] {
				clearByChan[ch] = append(clearByChan[ch], c)
			}
		}
	}
	h.mu.Unlock()
	payload := marshal(personaPausedFrame{
		Type:           "persona.paused",
		PersonaID:      p.ID,
		Paused:         p.Paused,
		PausedByUserID: p.PausedByUserID,
		PausedByName:   p.PausedByName,
		PausedByAdmin:  p.PausedByAdmin,
	})
	for _, c := range targets {
		c.enqueue(payload)
	}
	for _, c := range observers {
		c.enqueue(payload)
	}
	if p.Paused {
		for ch, list := range clearByChan {
			stClear := marshal(statusFrame{Type: "status", Channel: ch, WhoID: p.ID, State: ""})
			tyStop := marshal(typingFrame{Type: "typing", Channel: ch, Who: p.DisplayName, WhoID: p.ID, WhoKind: "persona", Stop: true})
			for _, c := range list {
				c.enqueue(stClear)
				c.enqueue(tyStop)
			}
		}
	}
	for ch := range chans {
		h.BroadcastRoomSceneState(context.Background(), ch)
	}
}

// BroadcastRoomUpdated announces a room's updated working-room state to every
// client subscribed to that room.
func (h *Hub) BroadcastRoomUpdated(room store.Room) {
	h.setRoomPeopleOnly(room.ID, room.PeopleOnly)
	h.EvictUnauthorizedInRoom(context.Background(), room.ID)
	kind := room.RoomKind
	if kind == "" {
		kind = "people"
	}
	until := ""
	if room.WorkingUntil != nil {
		until = room.WorkingUntil.UTC().Format(time.RFC3339)
	}
	stops := room.Stops
	if stops == nil {
		stops = []store.RoomStop{}
	}
	h.broadcast(room.ID, marshal(roomUpdatedFrame{
		Type:                "room.updated",
		Channel:             room.ID,
		RoomKind:            kind,
		WorkingUntil:        until,
		WorkingPaused:       room.WorkingPaused,
		WorkingPausedOrphan: room.WorkingPausedOrphan,
		PeopleOnly:          room.PeopleOnly,
		WorkRev:             room.WorkRev,
		Stops:               stops,
	}), nil)
	h.BroadcastRoomSceneState(context.Background(), room.ID)
}

// BroadcastSystemMessage pushes a server-authored room state line to every
// subscriber in roomID with no addressed personas.
func (h *Hub) BroadcastSystemMessage(roomID string, msg store.Message) {
	msg.Addressed = nil
	h.broadcast(roomID, marshal(messageFrame{
		Type:        "message",
		Channel:     roomID,
		ChannelKind: "room",
		Message:     msg,
	}), nil)
}

// DisconnectPersona closes every live connection belonging to the given persona.
func (h *Hub) DisconnectPersona(personaID string) {
	if personaID == "" {
		return
	}
	h.disconnectMatching(func(c *Client) bool {
		return c.who.Kind == "persona" && c.who.ID == personaID
	})
}

// UnsubscribeUserChannel removes a human user's live connections from one
// channel while keeping their sockets and other subscriptions open, empties any
// scene chair they held with zero grace, sends an "unsubscribed" frame
// immediately, and broadcasts presence leave + updated scene state.
func (h *Hub) UnsubscribeUserChannel(userID, channel string) {
	if userID == "" || channel == "" {
		return
	}
	h.mu.Lock()
	var leftWho *Participant
	var targets []*Client
	if set := h.subs[channel]; set != nil {
		for c := range set {
			if c.who.Kind == "human" && c.who.ID == userID {
				delete(set, c)
				delete(c.subs, channel)
				if c.away != nil {
					delete(c.away, channel)
				}
				targets = append(targets, c)
				if leftWho == nil {
					w := c.who
					leftWho = &w
				}
			}
		}
		if len(set) == 0 {
			delete(h.subs, channel)
		}
	}
	chairCleared := false
	if roomChairs := h.chairs[channel]; roomChairs != nil {
		for cname, rec := range roomChairs {
			if rec.userID == userID {
				h.clearGraceTimerLocked(rec)
				delete(roomChairs, cname)
				chairCleared = true
			}
		}
		if len(roomChairs) == 0 {
			delete(h.chairs, channel)
		}
	}
	// Also notify any open socket of userID even if not currently subscribed to
	// channel, so their sidebar drops the locked room immediately.
	targetSet := make(map[*Client]bool, len(targets))
	for _, c := range targets {
		targetSet[c] = true
	}
	for c := range h.clients {
		if c.who.Kind == "human" && c.who.ID == userID && !targetSet[c] {
			targets = append(targets, c)
		}
	}
	var chairs []ChairSeat
	var here []ScenePerson
	if leftWho != nil || chairCleared {
		chairs, here = h.snapshotScenePresenceLocked(channel)
	}
	h.mu.Unlock()

	if len(targets) > 0 {
		payload := marshal(unsubscribedFrame{Type: "unsubscribed", Channel: channel})
		for _, c := range targets {
			c.enqueue(payload)
		}
	}
	if leftWho != nil {
		h.broadcast(channel, marshal(presenceFrame{Type: "presence", Channel: channel, State: "leave", Who: leftWho}), nil)
	}
	if leftWho != nil || chairCleared {
		h.broadcastSceneFrame(channel, chairs, here, nil)
	}
}

// SendRoomAdded notifies a human user's open connections that they were added
// to a locked room so it appears in their sidebar immediately.
func (h *Hub) SendRoomAdded(userID string, room store.Room) {
	if userID == "" || room.ID == "" {
		return
	}
	h.sendToUser(userID, marshal(roomAddedFrame{Type: "room.added", Room: room}))
}

// SendDMAdded notifies a human user's open connections about a DM thread
// (newly opened or incoming DM message) so it appears in their sidebar live
// without a browser reload. Strictly human connections for userID only.
func (h *Hub) SendDMAdded(userID string, dm store.DMSummary, hasUnread bool) {
	if userID == "" || dm.ID == "" {
		return
	}
	payload := marshal(dmAddedFrame{Type: "dm.added", DM: dm, HasUnread: hasUnread})
	h.mu.RLock()
	targets := make([]*Client, 0, 2)
	for c := range h.clients {
		if c.who.Kind == "human" && c.who.ID == userID {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// SetSessionValidator wires a live session check for human gateway sockets so
// signed-out sessions do not receive sensitive live events like dm.deleted.
func (h *Hub) SetSessionValidator(fn func(ctx context.Context, token string) bool) {
	h.mu.Lock()
	h.sessionActive = fn
	h.mu.Unlock()
}

// SendDMDeleted notifies a human user's open connections that a DM thread was
// deleted so it leaves their sidebar live without a reload. Strictly active
// human sessions for userID only (never personas, never signed-out sessions).
func (h *Hub) SendDMDeleted(userID, dmID string) {
	if userID == "" || dmID == "" {
		return
	}
	payload := marshal(dmDeletedFrame{Type: "dm.deleted", DMID: dmID})
	h.mu.RLock()
	validator := h.sessionActive
	targets := make([]*Client, 0, 2)
	for c := range h.clients {
		if c.who.Kind == "human" && c.who.ID == userID {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		if validator != nil && c.sessionToken != "" {
			vctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			ok := validator(vctx, c.sessionToken)
			cancel()
			if !ok {
				if c.conn != nil {
					_ = c.conn.Close()
				}
				continue
			}
		}
		c.enqueue(payload)
	}
}

// SetRoomAccessFilter wires the per-room human-access filter used for
// room-level live unread frames (identical access predicate to UserCanAccessRoom).
func (h *Hub) SetRoomAccessFilter(fn func(ctx context.Context, roomID string, userIDs []string) (string, []string, error)) {
	h.mu.Lock()
	h.roomAccessFilter = fn
	h.mu.Unlock()
}

// SendRoomReadMark pushes a person's updated read watermark ONLY to that
// person's own open human connections (never other users, never personas).
func (h *Hub) SendRoomReadMark(userID, serverID, roomID string, lastReadNum int64, lastReadID string, unreadCount int, countedToNum int64) {
	if userID == "" || roomID == "" {
		return
	}
	payload := marshal(roomReadFrame{
		Type:         "room.read",
		ServerID:     serverID,
		Channel:      roomID,
		LastReadNum:  lastReadNum,
		LastReadID:   lastReadID,
		UnreadCount:  unreadCount,
		CountedToNum: countedToNum,
	})
	h.mu.RLock()
	targets := make([]*Client, 0, 2)
	for c := range h.clients {
		if c.who.Kind == "human" && c.who.ID == userID {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// BroadcastRoomUnread notifies connected human users who currently satisfy
// UserCanAccessRoom for roomID (excluding excludeUserID, never personas) that
// a countable top-level message was added or removed. Fails closed on error.
func (h *Hub) BroadcastRoomUnread(ctx context.Context, roomID, excludeUserID string, messageNum int64, op string) {
	if roomID == "" || messageNum <= 0 || (op != "add" && op != "remove") {
		return
	}
	h.mu.RLock()
	filter := h.roomAccessFilter
	seen := make(map[string]struct{})
	candidates := make([]string, 0, len(h.clients))
	for c := range h.clients {
		if c.who.Kind != "human" || c.who.ID == "" || c.who.ID == excludeUserID {
			continue
		}
		if _, ok := seen[c.who.ID]; ok {
			continue
		}
		seen[c.who.ID] = struct{}{}
		candidates = append(candidates, c.who.ID)
	}
	h.mu.RUnlock()
	if filter == nil || len(candidates) == 0 {
		return
	}
	serverID, allowed, err := filter(ctx, roomID, candidates)
	if err != nil || len(allowed) == 0 {
		return
	}
	want := make(map[string]struct{}, len(allowed))
	for _, uid := range allowed {
		want[uid] = struct{}{}
	}
	payload := marshal(roomUnreadFrame{
		Type:       "room.unread",
		ServerID:   serverID,
		Channel:    roomID,
		Op:         op,
		MessageNum: messageNum,
	})
	h.mu.RLock()
	targets := make([]*Client, 0, len(allowed))
	for c := range h.clients {
		if c.who.Kind != "human" {
			continue
		}
		if _, ok := want[c.who.ID]; ok {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// BroadcastRoomMembersChanged notifies subscribers of roomID that its member or
// persona list changed so open panels refresh live.
func (h *Hub) BroadcastRoomMembersChanged(roomID string) {
	if roomID == "" {
		return
	}
	h.broadcast(roomID, marshal(roomMembersChangedFrame{Type: "room.members", Channel: roomID}), nil)
}

// BroadcastServerRolesChanged notifies connected members of serverID that a
// member's server role changed so open pages refresh roles immediately.
func (h *Hub) BroadcastServerRolesChanged(serverID string, userIDs []string) {
	if serverID == "" || len(userIDs) == 0 {
		return
	}
	payload := marshal(serverRolesChangedFrame{Type: "server.roles", ServerID: serverID})
	for _, uid := range userIDs {
		h.sendToUser(uid, payload)
	}
}

// BroadcastSharedLinesChanged notifies connected human members of serverID that
// the shared page changed (stopped, voted, or updated) so other open tabs
// refresh immediately without reloading. Never sent to personas.
func (h *Hub) BroadcastSharedLinesChanged(serverID string, userIDs []string) {
	if serverID == "" || len(userIDs) == 0 {
		return
	}
	payload := marshal(sharedLinesChangedFrame{Type: "shared.lines", ServerID: serverID})
	want := make(map[string]struct{}, len(userIDs))
	for _, uid := range userIDs {
		want[uid] = struct{}{}
	}
	h.mu.RLock()
	targets := make([]*Client, 0, len(userIDs))
	for c := range h.clients {
		if c.who.Kind != "human" {
			continue
		}
		if _, ok := want[c.who.ID]; ok {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// UnsubscribePersonaChannel removes a persona's live connections from one channel
// while keeping their sockets and other channel subscriptions open, and sends an
// "unsubscribed" frame so the client drops local subscription state immediately.
func (h *Hub) UnsubscribePersonaChannel(personaID, channel string) {
	if personaID == "" || channel == "" {
		return
	}
	h.mu.Lock()
	var leftWho *Participant
	var targets []*Client
	if set := h.subs[channel]; set != nil {
		for c := range set {
			if c.who.Kind == "persona" && c.who.ID == personaID {
				delete(set, c)
				delete(c.subs, channel)
				targets = append(targets, c)
				if leftWho == nil {
					w := c.who
					leftWho = &w
				}
			}
		}
		if len(set) == 0 {
			delete(h.subs, channel)
		}
	}
	h.mu.Unlock()

	if len(targets) > 0 {
		payload := marshal(unsubscribedFrame{Type: "unsubscribed", Channel: channel})
		for _, c := range targets {
			c.enqueue(payload)
		}
	}
	if leftWho != nil {
		h.broadcast(channel, marshal(presenceFrame{Type: "presence", Channel: channel, State: "leave", Who: leftWho}), nil)
		h.mu.Lock()
		chairs, here := h.snapshotScenePresenceLocked(channel)
		h.mu.Unlock()
		h.broadcastSceneFrame(channel, chairs, here, nil)
	}
}

// BroadcastAttachmentRemoved notifies every client in roomID that an attachment
// was removed so live views replace it with "File removed".
func (h *Hub) BroadcastAttachmentRemoved(roomID, messageID, attachmentID string, removedAt time.Time) {
	h.EvictUnauthorizedInRoom(context.Background(), roomID)
	h.broadcast(roomID, marshal(attachmentRemovedFrame{
		Type:         "attachment.removed",
		Channel:      roomID,
		MessageID:    messageID,
		AttachmentID: attachmentID,
		RemovedAt:    removedAt.UTC().Format(time.RFC3339),
	}), nil)
}

// BroadcastUserAvatar notifies connected peers that userID changed or cleared
// their profile picture, and updates in-memory Client.who.Avatar on live sockets.
func (h *Hub) BroadcastUserAvatar(userID, avatarURL string, peerIDs []string) {
	if userID == "" {
		return
	}
	avatarURL = store.SanitizeAvatarURL(avatarURL)
	h.mu.Lock()
	for c := range h.clients {
		if c.who.Kind == "human" && c.who.ID == userID {
			c.who.Avatar = avatarURL
		}
	}
	h.mu.Unlock()
	if len(peerIDs) == 0 {
		return
	}
	payload := marshal(userAvatarFrame{
		Type:      "user.avatar",
		UserID:    userID,
		AvatarURL: avatarURL,
	})
	for _, uid := range peerIDs {
		h.sendToUser(uid, payload)
	}
}

// BroadcastCustomEmojiChanged notifies every connected client belonging to a
// member of serverID so open pages refresh the custom emoji list immediately.
func (h *Hub) BroadcastCustomEmojiChanged(serverID string, userIDs []string) {
	if len(userIDs) == 0 {
		return
	}
	payload := marshal(customEmojiChangedFrame{
		Type:     "emoji.changed",
		ServerID: serverID,
	})
	for _, uid := range userIDs {
		h.sendToUser(uid, payload)
	}
}

// BroadcastRoomMessage fans a committed server-authored room message (such as
// a card wake notice or a picture spot-pin note) out to subscribers of roomID
// with explicit addressed IDs. Countable non-system top-level messages (e.g.,
// picture notes) also emit live room.unread op="add" frames to authorized
// humans; system wake messages are excluded on purpose.
func (h *Hub) BroadcastRoomMessage(roomID string, msg store.Message, addressed []string) {
	h.EvictUnauthorizedInRoom(context.Background(), roomID)
	h.broadcast(roomID, marshal(messageFrame{
		Type:        "message",
		Channel:     roomID,
		ChannelKind: "room",
		Message:     msg,
		Addressed:   addressed,
	}), nil)
	if msg.ThreadRootID == "" && !msg.SystemNotice && msg.SenderKind != "system" && msg.Num > 0 {
		excludeUID := ""
		if msg.SenderKind == "human" {
			excludeUID = msg.SenderID
		}
		h.BroadcastRoomUnread(context.Background(), roomID, excludeUID, msg.Num, "add")
	}
}

// BroadcastPictureNote fans a newly posted spot-pin note out to subscribers of
// roomID so open picture panels update live.
func (h *Hub) BroadcastPictureNote(roomID, attachmentID string, note store.PictureNote) {
	h.broadcast(roomID, marshal(pictureNoteFrame{
		Type:         "picture.note",
		Channel:      roomID,
		AttachmentID: attachmentID,
		Note:         note,
	}), nil)
}

// BroadcastPictureNoteUpdated pushes an edited picture-note's new text live.
func (h *Hub) BroadcastPictureNoteUpdated(roomID, attachmentID string, note store.PictureNote) {
	h.broadcast(roomID, marshal(pictureNoteUpdatedFrame{
		Type:         "picture.note.updated",
		Channel:      roomID,
		AttachmentID: attachmentID,
		Note:         note,
	}), nil)
}

// BroadcastPictureNoteDeleted notifies open picture panels that a spot note was
// removed alongside its message or picture.
func (h *Hub) BroadcastPictureNoteDeleted(roomID, attachmentID, noteID string) {
	h.broadcast(roomID, marshal(pictureNoteDeletedFrame{
		Type:         "picture.note.deleted",
		Channel:      roomID,
		AttachmentID: attachmentID,
		NoteID:       noteID,
	}), nil)
}

// BroadcastPinsChanged pushes the current pinned-messages list for roomID.
func (h *Hub) BroadcastPinsChanged(roomID string, pins []store.RoomPin) {
	if pins == nil {
		pins = []store.RoomPin{}
	}
	h.broadcast(roomID, marshal(pinsChangedFrame{
		Type:    "pins.changed",
		Channel: roomID,
		Pins:    pins,
	}), nil)
}

// BroadcastMessageEdited fans an edited message out to subscribers of channel.
// Only personas in candidateWorkingPersonaIDs that currently hold an unexpired
// "working" status receive WorkingUpdate=true; idle or unaddressed personas
// never get WorkingUpdate=true.
func (h *Hub) BroadcastMessageEdited(channel, kind string, msg store.Message, candidateWorkingPersonaIDs []string) {
	if kind == "room" {
		h.EvictUnauthorizedInRoom(context.Background(), channel)
	}
	// Agent- or system-authored edits never produce a workingUpdate.
	if msg.SenderKind != "human" {
		candidateWorkingPersonaIDs = nil
	}
	workingSet := make(map[string]bool)
	for _, pid := range candidateWorkingPersonaIDs {
		if pid != "" && h.IsPersonaWorking(pid) {
			workingSet[pid] = true
		}
	}
	basePayload := marshal(messageEditedFrame{
		Type:        "message.edited",
		Channel:     channel,
		ChannelKind: kind,
		Message:     msg,
		ChangeSeq:   msg.ChangeSeq,
	})
	var workingPayload []byte
	if len(workingSet) > 0 {
		workingPayload = marshal(messageEditedFrame{
			Type:          "message.edited",
			Channel:       channel,
			ChannelKind:   kind,
			Message:       msg,
			ChangeSeq:     msg.ChangeSeq,
			WorkingUpdate: true,
		})
	}
	h.mu.RLock()
	subs := h.subs[channel]
	targets := make([]*Client, 0, len(subs))
	for c := range subs {
		if c.isPassiveLocked(channel) {
			continue
		}
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	for _, c := range targets {
		if c.who.Kind == "persona" && workingSet[c.who.ID] {
			c.enqueue(workingPayload)
		} else {
			c.enqueue(basePayload)
		}
	}
}

// BroadcastMessageDeleted fans a deleted message out to subscribers of channel
// with zero body/attachments. Only personas in candidateWorkingPersonaIDs that
// currently hold an unexpired "working" status receive WorkingUpdate=true.
func (h *Hub) BroadcastMessageDeleted(channel, kind string, msg store.Message, removedAttIDs, removedNoteIDs, candidateWorkingPersonaIDs []string) {
	if kind == "room" {
		h.EvictUnauthorizedInRoom(context.Background(), channel)
	}
	// Agent- or system-authored deletes never produce a workingUpdate.
	if msg.SenderKind != "human" {
		candidateWorkingPersonaIDs = nil
	}
	workingSet := make(map[string]bool)
	for _, pid := range candidateWorkingPersonaIDs {
		if pid != "" && h.IsPersonaWorking(pid) {
			workingSet[pid] = true
		}
	}
	deletedAt := time.Now().UTC().Format(time.RFC3339)
	if msg.DeletedAt != nil {
		deletedAt = msg.DeletedAt.UTC().Format(time.RFC3339)
	}
	var threadRaw json.RawMessage
	if msg.ThreadRootID != "" {
		if msg.Thread != nil {
			threadRaw = marshal(msg.Thread)
		} else {
			threadRaw = json.RawMessage("null")
		}
	}
	basePayload := marshal(messageDeletedFrame{
		Type:                 "message.deleted",
		Channel:              channel,
		ChannelKind:          kind,
		MessageID:            msg.ID,
		MessageNum:           msg.Num,
		SenderName:           msg.SenderName,
		SenderKind:           msg.SenderKind,
		DeletedAt:            deletedAt,
		ChangeSeq:            msg.ChangeSeq,
		ThreadRootID:         msg.ThreadRootID,
		Thread:               threadRaw,
		RemovedAttachmentIDs: removedAttIDs,
		RemovedNoteIDs:       removedNoteIDs,
	})
	var workingPayload []byte
	if len(workingSet) > 0 {
		workingPayload = marshal(messageDeletedFrame{
			Type:                 "message.deleted",
			Channel:              channel,
			ChannelKind:          kind,
			MessageID:            msg.ID,
			MessageNum:           msg.Num,
			SenderName:           msg.SenderName,
			SenderKind:           msg.SenderKind,
			DeletedAt:            deletedAt,
			ChangeSeq:            msg.ChangeSeq,
			ThreadRootID:         msg.ThreadRootID,
			Thread:               threadRaw,
			RemovedAttachmentIDs: removedAttIDs,
			RemovedNoteIDs:       removedNoteIDs,
			WorkingUpdate:        true,
		})
	}
	h.mu.RLock()
	subs := h.subs[channel]
	targets := make([]*Client, 0, len(subs))
	for c := range subs {
		if c.isPassiveLocked(channel) {
			continue
		}
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	for _, c := range targets {
		if c.who.Kind == "persona" && workingSet[c.who.ID] {
			c.enqueue(workingPayload)
		} else {
			c.enqueue(basePayload)
		}
	}
	if kind == "room" && msg.ThreadRootID == "" && !msg.SystemNotice && msg.SenderKind != "system" && msg.Num > 0 {
		excludeUID := ""
		if msg.SenderKind == "human" {
			excludeUID = msg.SenderID
		}
		h.BroadcastRoomUnread(context.Background(), channel, excludeUID, msg.Num, "remove")
	}
}

// SendNotification delivers a live mention notification to userID's open sockets.
func (h *Hub) SendNotification(userID string, n store.Notification) {
	h.sendToUser(userID, marshal(notificationFrame{Type: "notification", Notification: n}))
}

// SendNotice delivers a sender-only channel notice (e.g. agent_offline) to userID.
func (h *Hub) SendNotice(userID, channel, code, message string, names []string) {
	h.sendToUser(userID, marshal(noticeFrame{
		Type:    "notice",
		Code:    code,
		Channel: channel,
		Names:   names,
		Message: message,
	}))
}

// BroadcastCardChanged sends a room-scoped card.changed frame to subscribers of
// roomID, delivering distinct human vs persona views so pending or partial
// answers are never pushed to agent connections before the 60 s undo window
// passes. Passing personaCard == nil sends NOTHING to persona subscribers.
func (h *Hub) BroadcastCardChanged(roomID string, humanCard store.CardView, personaCard *store.CardView, extraHumanUserIDs []string) {
	humanPayload := marshal(cardChangedFrame{
		Type:    "card.changed",
		Channel: roomID,
		Card:    humanCard,
	})
	var personaPayload []byte
	if personaCard != nil {
		personaPayload = marshal(cardChangedFrame{
			Type:    "card.changed",
			Channel: roomID,
			Card:    *personaCard,
		})
	}
	// Also push to open human sockets belonging to authorized extraHumanUserIDs
	// (caller-verified current room access) so an answer or undo on one device
	// reaches their other open pages live without leaking removed private-room
	// members' updates.
	targetUsers := make(map[string]bool, len(extraHumanUserIDs))
	for _, uid := range extraHumanUserIDs {
		if uid != "" {
			targetUsers[uid] = true
		}
	}
	h.mu.RLock()
	subs := h.subs[roomID]
	var humans, personas []*Client
	seenHuman := make(map[*Client]bool, len(subs))
	for c := range subs {
		if c.who.Kind == "persona" {
			if personaPayload != nil && !c.isPassiveLocked(roomID) {
				personas = append(personas, c)
			}
		} else {
			seenHuman[c] = true
			humans = append(humans, c)
		}
	}
	if len(targetUsers) > 0 {
		for c := range h.clients {
			if c.who.Kind == "human" && targetUsers[c.who.ID] && !seenHuman[c] {
				seenHuman[c] = true
				humans = append(humans, c)
			}
		}
	}
	h.mu.RUnlock()
	for _, c := range humans {
		c.enqueue(humanPayload)
	}
	for _, c := range personas {
		c.enqueue(personaPayload)
	}
}

// BroadcastTaskChanged pushes a room-scoped task.changed frame to subscribers
// of roomID and to open human sockets belonging to authorized extraHumanUserIDs
// (caller-verified current room access) so task changes reach a person's other
// devices even when they have not opened that room yet. Any cross-room links
// and cross-room link back events are stripped from the shared broadcast so
// viewers who cannot read another room never see them; individual GET requests
// include viewer-scoped cross-room links.
func (h *Hub) BroadcastTaskChanged(roomID string, task store.TaskView, extraHumanUserIDs []string) {
	if len(task.Links) > 0 {
		sameRoom := make([]store.TaskLinkView, 0, len(task.Links))
		for _, lk := range task.Links {
			if lk.TargetRoomID == roomID {
				sameRoom = append(sameRoom, lk)
			}
		}
		task.Links = sameRoom
	}
	if len(task.Back) > 0 {
		cleanBack := make([]store.TaskEventView, 0, len(task.Back))
		for _, ev := range task.Back {
			if (ev.Event == "link_added" || ev.Event == "link_removed") && ev.Detail != nil {
				if tr, ok := ev.Detail["targetRoomId"].(string); ok && tr != "" && tr != roomID {
					continue
				}
			}
			cleanBack = append(cleanBack, ev)
		}
		task.Back = cleanBack
	}
	task.BackTotal = len(task.Back)
	if len(task.Back) > store.TaskBroadcastBackLimit {
		task.Back = task.Back[len(task.Back)-store.TaskBroadcastBackLimit:]
	}
	payload := marshal(taskChangedFrame{
		Type:    "task.changed",
		Channel: roomID,
		Task:    task,
	})
	targetUsers := make(map[string]bool, len(extraHumanUserIDs))
	for _, uid := range extraHumanUserIDs {
		if uid != "" {
			targetUsers[uid] = true
		}
	}
	h.mu.RLock()
	subs := h.subs[roomID]
	var targets []*Client
	seenHuman := make(map[*Client]bool, len(subs))
	for c := range subs {
		if c.who.Kind == "persona" {
			if !c.isPassiveLocked(roomID) {
				targets = append(targets, c)
			}
		} else {
			seenHuman[c] = true
			targets = append(targets, c)
		}
	}
	if len(targetUsers) > 0 {
		for c := range h.clients {
			if c.who.Kind == "human" && targetUsers[c.who.ID] && !seenHuman[c] {
				seenHuman[c] = true
				targets = append(targets, c)
			}
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// subscribe adds a client to a channel. Returns false if it was already subscribed.
func (h *Hub) subscribe(c *Client, channel string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.subs[channel] {
		return false
	}
	c.subs[channel] = true
	if c.subscribedAt.IsZero() {
		c.subscribedAt = h.now()
	}
	if h.subs[channel] == nil {
		h.subs[channel] = make(map[*Client]bool)
	}
	h.subs[channel][c] = true
	h.onUserSubscribedLocked(channel, c.who)
	return true
}

// unsubscribe removes one client from a single channel without disconnecting it.
func (h *Hub) unsubscribe(c *Client, channel string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(c.subs, channel)
	if set := h.subs[channel]; set != nil {
		delete(set, c)
		if len(set) == 0 {
			delete(h.subs, channel)
		}
	}
}

// isClientSubscribed reports whether this specific client socket is currently
// subscribed to channel.
func (h *Hub) isClientSubscribed(c *Client, channel string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return c.subs[channel]
}

// PersonaLiveStatus reports whether personaID has at least one live gateway
// connection actively subscribed to a channel, along with the earliest live
// subscription timestamp and subscribed channel IDs.
func (h *Hub) PersonaLiveStatus(personaID string) (bool, time.Time, []string) {
	if personaID == "" {
		return false, time.Time{}, nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	var earliest time.Time
	seen := make(map[string]bool)
	for c := range h.clients {
		if c.who.Kind != "persona" || c.who.ID != personaID || len(c.subs) == 0 {
			continue
		}
		if earliest.IsZero() || (!c.subscribedAt.IsZero() && c.subscribedAt.Before(earliest)) {
			earliest = c.subscribedAt
		}
		for ch := range c.subs {
			seen[ch] = true
		}
	}
	if len(seen) == 0 {
		return false, time.Time{}, nil
	}
	if earliest.IsZero() {
		earliest = h.now()
	}
	chans := make([]string, 0, len(seen))
	for ch := range seen {
		chans = append(chans, ch)
	}
	return true, earliest, chans
}

// broadcast sends payload to every client subscribed to channel, except `except`.
func (h *Hub) broadcast(channel string, payload []byte, except *Client) {
	h.mu.RLock()
	subs := h.subs[channel]
	targets := make([]*Client, 0, len(subs))
	for c := range subs {
		if c != except && !c.isPassiveLocked(channel) {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// broadcastHumans sends payload only to human clients subscribed to channel,
// except `except`. Agents never receive these frames.
func (h *Hub) broadcastHumans(channel string, payload []byte, except *Client) {
	h.mu.RLock()
	subs := h.subs[channel]
	targets := make([]*Client, 0, len(subs))
	for c := range subs {
		if c != except && c.who.Kind == "human" {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// broadcastSceneFrame fans a scene.state snapshot out to subscribers of channel:
// human subscribers receive the full snapshot (including Away flags), while
// non-passive persona subscribers receive the snapshot with Away flags stripped.
func (h *Hub) broadcastSceneFrame(channel string, chairs []ChairSeat, here []ScenePerson, except *Client) {
	humanPayload := marshal(sceneStateFrame{
		Type:    "scene.state",
		Channel: channel,
		Chairs:  chairs,
		Here:    here,
	})
	pChairs, pHere := StripAwayForPersonas(chairs, here)
	personaPayload := marshal(sceneStateFrame{
		Type:    "scene.state",
		Channel: channel,
		Chairs:  pChairs,
		Here:    pHere,
	})
	h.mu.RLock()
	subs := h.subs[channel]
	var humans, personas []*Client
	for c := range subs {
		if c == except {
			continue
		}
		if c.who.Kind == "persona" {
			if !c.isPassiveLocked(channel) {
				personas = append(personas, c)
			}
		} else {
			humans = append(humans, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range humans {
		c.enqueue(humanPayload)
	}
	for _, c := range personas {
		c.enqueue(personaPayload)
	}
}

// broadcastMessage fans out a room message using two marshaled frames so only
// explicitly mentioned human recipients receive CallsMe=true while other humans
// and personas receive the plain frame without mention recipient metadata.
func (h *Hub) broadcastMessage(channel string, basePayload, calledPayload []byte, calledUserIDs map[string]bool, except *Client) {
	h.mu.RLock()
	subs := h.subs[channel]
	targets := make([]*Client, 0, len(subs))
	for c := range subs {
		if c != except && !c.isPassiveLocked(channel) {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		if len(calledUserIDs) > 0 && c.who.Kind == "human" && calledUserIDs[c.who.ID] {
			c.enqueue(calledPayload)
		} else {
			c.enqueue(basePayload)
		}
	}
}

// sendToUser enqueues a payload to every live connection of one user (used for
// notification pushes, which target a person rather than a channel).
func (h *Hub) sendToUser(userID string, payload []byte) {
	h.mu.RLock()
	targets := make([]*Client, 0, 2)
	for c := range h.clients {
		if c.who.ID == userID {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// setMood updates a connection's mood under the hub lock (roster readers hold
// it too) and returns the channels to announce the change on.
func (h *Hub) setMood(c *Client, mood string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.who.Mood = mood
	chans := make([]string, 0, len(c.subs))
	for ch := range c.subs {
		chans = append(chans, ch)
	}
	return chans
}

// roster returns the distinct participants subscribed to a channel (deduped by ID).
func (h *Hub) roster(channel string) []Participant {
	h.mu.RLock()
	defer h.mu.RUnlock()
	seen := make(map[string]bool)
	var out []Participant
	for c := range h.subs[channel] {
		if !seen[c.who.ID] {
			seen[c.who.ID] = true
			out = append(out, c.who)
		}
	}
	return out
}

// IsSubscribed reports whether participantID currently holds at least one live
// connection subscribed to channel.
func (h *Hub) IsSubscribed(channel, participantID string) bool {
	if channel == "" || participantID == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.subs[channel] {
		if c.who.ID == participantID {
			return true
		}
	}
	return false
}

// BroadcastCallState pushes a channel call snapshot to connected humans in roomID only.
func (h *Hub) BroadcastCallState(roomID string, st call.CallState) {
	if roomID == "" {
		return
	}
	payload, err := json.Marshal(callStateFrame{
		Type:    "call.state",
		Channel: roomID,
		Call:    st,
	})
	if err != nil {
		return
	}
	h.broadcastHumans(roomID, payload, nil)
}

// SendCallKicked notifies connected human sessions of userID that a call ended
// or was replaced on another device. Never delivered to persona connections.
func (h *Hub) SendCallKicked(userID, roomID, reason, message, ticketID string) {
	if userID == "" {
		return
	}
	payload, err := json.Marshal(callKickedFrame{
		Type:     "call.kicked",
		Channel:  roomID,
		Reason:   reason,
		Message:  message,
		TicketID: ticketID,
	})
	if err != nil {
		return
	}
	h.mu.RLock()
	targets := make([]*Client, 0, 2)
	for c := range h.clients {
		if c.who.Kind == "human" && c.who.ID == userID {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// SetShipManager attaches the shared ship manager so disconnects and ship.*
// frames route to it without holding Hub.mu during ship encoding.
func (h *Hub) SetShipManager(sm *ShipManager) {
	h.mu.Lock()
	h.shipMgr = sm
	h.mu.Unlock()
}

// ShipManager returns the attached ship manager (nil when disabled).
func (h *Hub) ShipManager() *ShipManager {
	h.mu.RLock()
	sm := h.shipMgr
	h.mu.RUnlock()
	return sm
}

// BroadcastShipAboard pushes the live count of distinct people aboard serverID
// to connected human members of serverID (never personas, never non-members).
func (h *Hub) BroadcastShipAboard(ctx context.Context, serverID string, count int, filter func(context.Context, string, []string) ([]string, error)) {
	if serverID == "" || filter == nil {
		return
	}
	h.mu.RLock()
	seen := make(map[string]struct{})
	candidates := make([]string, 0, len(h.clients))
	for c := range h.clients {
		if c.who.Kind != "human" || c.who.ID == "" {
			continue
		}
		if _, ok := seen[c.who.ID]; ok {
			continue
		}
		seen[c.who.ID] = struct{}{}
		candidates = append(candidates, c.who.ID)
	}
	h.mu.RUnlock()
	if len(candidates) == 0 {
		return
	}
	allowed, err := filter(ctx, serverID, candidates)
	if err != nil || len(allowed) == 0 {
		return
	}
	want := make(map[string]struct{}, len(allowed))
	for _, uid := range allowed {
		want[uid] = struct{}{}
	}
	payload := marshal(shipAboardFrame{
		Type:     "ship.aboard",
		ServerID: serverID,
		Count:    count,
	})
	h.mu.RLock()
	targets := make([]*Client, 0, len(allowed))
	for c := range h.clients {
		if c.who.Kind != "human" {
			continue
		}
		if _, ok := want[c.who.ID]; ok {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
	}
}

// enqueueShipState stores only the newest ship.state payload for a client
// (never queuing stale frames on slow lines). Falls back to enqueue for bare
// unit-test clients that do not run writePump.
func (c *Client) enqueueShipState(payload []byte) {
	if c.shipNotify == nil {
		c.enqueue(payload)
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.shipLatest = payload
	select {
	case c.shipNotify <- struct{}{}:
	default:
	}
	c.mu.Unlock()
}

func (c *Client) takeShipState() []byte {
	c.mu.Lock()
	payload := c.shipLatest
	c.shipLatest = nil
	c.mu.Unlock()
	return payload
}

// enqueue pushes a payload to the client's send buffer, dropping it if the
// buffer is full — a slow client must not block the hub. The closed-flag guard
// makes enqueue and closeSend mutually exclusive, so a broadcast can never send
// on a closed channel (the mutex-hub races the read pump's cleanup otherwise).
func (c *Client) enqueue(payload []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	select {
	case c.send <- payload:
	default:
		// Buffer full — drop this frame rather than block the hub.
	}
}

// closeSend closes the send channel exactly once so the write pump exits.
func (c *Client) closeSend() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.send)
	}
}
