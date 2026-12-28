package gateway

import (
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

// Client is one live gateway connection.
type Client struct {
	hub    *Hub
	conn   *websocket.Conn
	send   chan []byte
	who    Participant
	keyID  string // persona_keys.id for persona connections; empty for humans
	mu         sync.Mutex
	closed     bool
	subs       map[string]bool      // channels this client is subscribed to
	lastTyping map[string]time.Time // channel -> last typing frame timestamp
	lastStatus time.Time            // last non-clear persona status frame timestamp
}

// Hub fans messages out to the clients subscribed to each channel.
type Hub struct {
	mu       sync.RWMutex
	clients  map[*Client]bool
	subs     map[string]map[*Client]bool // channel -> subscribers
	statuses map[string]personaStatusRec // personaID -> explicit status
	nowFn    func() time.Time
}

// NewHub builds an empty hub.
func NewHub() *Hub {
	return &Hub{
		clients:  make(map[*Client]bool),
		subs:     make(map[string]map[*Client]bool),
		statuses: make(map[string]personaStatusRec),
	}
}

func (h *Hub) register(c *Client) {
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
}

// unregister removes a client from the hub and every channel, returning the
// channels it had been subscribed to (so the caller can emit presence leaves).
func (h *Hub) unregister(c *Client) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	var chans []string
	for ch := range c.subs {
		chans = append(chans, ch)
		if set := h.subs[ch]; set != nil {
			delete(set, c)
			if len(set) == 0 {
				delete(h.subs, ch)
			}
		}
	}
	clear(c.subs)
	if c.who.Kind == "persona" && !h.hasPersonaConnectionLocked(c.who.ID) {
		delete(h.statuses, c.who.ID)
	}
	return chans
}

type disconnectedClient struct {
	client *Client
	chans  []string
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
		dropped = append(dropped, disconnectedClient{client: c, chans: chans})
	}
	h.mu.Unlock()

	for _, d := range dropped {
		for _, ch := range d.chans {
			h.broadcast(ch, marshal(presenceFrame{Type: "presence", Channel: ch, State: "leave", Who: &d.client.who}), d.client)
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
// connection for personaID and pushes a "policy" frame so agent clients switch
// immediately without reconnecting.
func (h *Hub) UpdatePersonaPolicy(personaID, policy string) {
	if personaID == "" || policy == "" {
		return
	}
	h.mu.Lock()
	var targets []*Client
	for c := range h.clients {
		if c.who.Kind == "persona" && c.who.ID == personaID {
			c.who.RespondPolicy = policy
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	payload := marshal(policyFrame{Type: "policy", RespondPolicy: policy})
	for _, c := range targets {
		c.enqueue(payload)
	}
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
	}
}

// BroadcastAttachmentRemoved notifies every client in roomID that an attachment
// was removed so live views replace it with "File removed".
func (h *Hub) BroadcastAttachmentRemoved(roomID, messageID, attachmentID string, removedAt time.Time) {
	h.broadcast(roomID, marshal(attachmentRemovedFrame{
		Type:         "attachment.removed",
		Channel:      roomID,
		MessageID:    messageID,
		AttachmentID: attachmentID,
		RemovedAt:    removedAt.UTC().Format(time.RFC3339),
	}), nil)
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
// a card wake notice) out to subscribers of roomID with explicit addressed IDs.
func (h *Hub) BroadcastRoomMessage(roomID string, msg store.Message, addressed []string) {
	h.broadcast(roomID, marshal(messageFrame{
		Type:        "message",
		Channel:     roomID,
		ChannelKind: "room",
		Message:     msg,
		Addressed:   addressed,
	}), nil)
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
func (h *Hub) BroadcastCardChanged(roomID string, humanCard store.CardView, personaCard *store.CardView) {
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
	h.mu.RLock()
	subs := h.subs[roomID]
	var humans, personas []*Client
	for c := range subs {
		if c.who.Kind == "persona" {
			if personaPayload != nil {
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

// subscribe adds a client to a channel. Returns false if it was already subscribed.
func (h *Hub) subscribe(c *Client, channel string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.subs[channel] {
		return false
	}
	c.subs[channel] = true
	if h.subs[channel] == nil {
		h.subs[channel] = make(map[*Client]bool)
	}
	h.subs[channel][c] = true
	return true
}

// broadcast sends payload to every client subscribed to channel, except `except`.
func (h *Hub) broadcast(channel string, payload []byte, except *Client) {
	h.mu.RLock()
	subs := h.subs[channel]
	targets := make([]*Client, 0, len(subs))
	for c := range subs {
		if c != except {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(payload)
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
