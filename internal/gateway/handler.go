package gateway

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/giphy"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

const (
	writeWait         = 10 * time.Second
	pongWait          = 60 * time.Second
	pingPeriod        = (pongWait * 9) / 10
	maxMessageSize    = 8 << 10
	sendBuffer        = 256
	historyOnJoin     = 50
	maxGIFsPerMessage = 4
)

// originChecker returns a WebSocket Origin verifier. In strict mode (google auth),
// requests with no Origin header (persona/non-browser clients) are allowed, while
// browser requests must match the server's own Host over http or https.
func originChecker(strict bool) func(*http.Request) bool {
	if !strict {
		return func(*http.Request) bool { return true }
	}
	return func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return false
		}
		return strings.EqualFold(u.Host, r.Host)
	}
}

// UserResolver resolves the human behind a request (the session cookie).
type UserResolver func(r *http.Request) (store.User, bool)

// Handler upgrades /gateway connections and runs the per-client pumps.
type Handler struct {
	hub      *Hub
	store    *store.Store
	resolve  UserResolver
	dnd      *dnd.Client
	version  string
	upgrader websocket.Upgrader
}

// NewHandler builds the gateway handler. dndClient may be a disabled client
// (no URL) — the D&D commands then explain themselves instead of working.
func NewHandler(hub *Hub, st *store.Store, resolve UserResolver, dndClient *dnd.Client) *Handler {
	return &Handler{
		hub:     hub,
		store:   st,
		resolve: resolve,
		dnd:     dndClient,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			CheckOrigin:     originChecker(false),
		},
	}
}

// SetStrictOrigin enforces same-host (or absent) Origin on WebSocket upgrades.
func (h *Handler) SetStrictOrigin(strict bool) {
	h.upgrader.CheckOrigin = originChecker(strict)
}

// SetVersion attaches a server version string to every outbound "ready" frame
// so browser tabs can detect a newer deploy on reconnect and prompt a reload.
func (h *Handler) SetVersion(v string) {
	h.version = strings.TrimSpace(v)
}

// ServeHTTP authenticates (session cookie → human, or ?key= → persona), upgrades
// to WebSocket, and runs the read/write pumps.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	who, human, persona, keyID, ok := h.authenticate(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("gateway upgrade: %v", err)
		return
	}
	c := &Client{
		hub:   h.hub,
		conn:  conn,
		send:  make(chan []byte, sendBuffer),
		who:   who,
		keyID: keyID,
		subs:  make(map[string]bool),
	}
	h.hub.register(c)
	c.enqueue(marshal(readyFrame{Type: "ready", Session: who, Version: h.version}))

	go c.writePump()
	h.readPump(c, human, persona)
}

func (h *Handler) authenticate(r *http.Request) (who Participant, human *store.User, persona *store.Persona, keyID string, ok bool) {
	if u, found := h.resolve(r); found {
		who = Participant{ID: u.ID, Name: u.DisplayName, Kind: "human", Avatar: u.AvatarURL, Mood: u.Mood}
		return who, &u, nil, "", true
	}
	if key := r.URL.Query().Get("key"); key != "" {
		p, kid, found, err := h.store.ValidatePersonaKeyWithID(r.Context(), key)
		if err == nil && found {
			who = Participant{ID: p.ID, Name: p.DisplayName, Kind: "persona", Avatar: p.AvatarURL, RespondPolicy: p.RespondPolicy}
			return who, nil, &p, kid, true
		}
	}
	return Participant{}, nil, nil, "", false
}

// readPump reads frames until the connection closes, then cleans up presence.
func (h *Handler) readPump(c *Client, human *store.User, persona *store.Persona) {
	defer func() {
		chans := h.hub.unregister(c)
		for _, ch := range chans {
			h.hub.broadcast(ch, marshal(presenceFrame{Type: "presence", Channel: ch, State: "leave", Who: &c.who}), c)
		}
		c.closeSend()
		c.conn.Close()
	}()

	c.conn.SetReadLimit(maxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var f clientFrame
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		switch f.Type {
		case "subscribe":
			for _, ch := range f.Channels {
				h.handleSubscribe(c, ch, human, persona)
			}
			if f.Channel != "" {
				h.handleSubscribe(c, f.Channel, human, persona)
			}
		case "message":
			h.handleMessage(c, f, human, persona)
		case "history":
			if kind, ok := h.channelKind(c, f.Channel, human, persona); ok {
				h.sendHistory(c, f.Channel, kind, f.AfterID, f.AfterNum, f.Limit)
			}
		case "typing":
			if f.Channel != "" {
				if _, ok := h.channelKind(c, f.Channel, human, persona); ok {
					if c.allowTyping(f.Channel, f.Stop, h.hub.now()) {
						h.hub.broadcast(f.Channel, marshal(typingFrame{Type: "typing", Channel: f.Channel, Who: c.who.Name, WhoID: c.who.ID, WhoKind: c.who.Kind, Stop: f.Stop}), c)
					}
				}
			}
		case "status":
			if persona != nil && ValidPersonaStatus(f.State) && c.allowStatus(f.State, h.hub.now()) {
				noteCh := ""
				note := ""
				if f.Channel != "" && f.Note != "" {
					if _, ok := h.channelKind(c, f.Channel, human, persona); ok {
						noteCh = f.Channel
						note = CleanStatusNote(f.Note)
					}
				}
				h.hub.setPersonaStatus(persona.ID, f.State, noteCh, note)
				h.hub.broadcastPersonaStatus(persona.ID, f.State, noteCh, note)
			}
		case "reaction":
			h.handleReaction(c, f, human, persona)
		case "mood":
			h.handleMood(c, f, human)
		}
	}
}

func (h *Handler) handleSubscribe(c *Client, channel string, human *store.User, persona *store.Persona) {
	if channel == "" {
		return
	}
	kind, ok := h.channelKind(c, channel, human, persona)
	if !ok {
		return
	}
	if !h.hub.subscribe(c, channel) {
		return // already subscribed
	}
	// History + roster snapshot to the new subscriber, then announce to others.
	h.sendHistory(c, channel, kind, "", 0, historyOnJoin)
	c.enqueue(marshal(presenceFrame{Type: "presence", Channel: channel, Roster: h.hub.rosterFor(channel, c.who.Kind)}))
	// Active initiative round (DH-1/D8) — the panel survives reloads.
	if kind == "room" {
		if r, ok, _ := h.store.ActiveInitiative(context.Background(), channel); ok {
			c.enqueue(marshal(initiativeFrame{Type: "initiative", Channel: channel, Round: r}))
		}
		// The room's cast (DH-2) — roster nesting survives reloads too.
		if cast, err := h.store.RoomCast(context.Background(), channel); err == nil && len(cast) > 0 {
			c.enqueue(marshal(castFrame{Type: "cast", Channel: channel, Cast: cast}))
		}
	}
	h.hub.broadcast(channel, marshal(presenceFrame{Type: "presence", Channel: channel, State: "join", Who: &c.who}), c)
}

func (h *Handler) handleMessage(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if f.Channel == "" || (f.Body == "" && len(f.AttachmentIDs) == 0 && len(f.Gifs) == 0) {
		return
	}
	kind, ok := h.channelKind(c, f.Channel, human, persona)
	if !ok {
		return
	}
	// Attachments and GIFs are channel-scoped only (no DM attachments yet).
	if kind == "dm" && (len(f.AttachmentIDs) > 0 || len(f.Gifs) > 0) {
		f.AttachmentIDs = nil
		f.Gifs = nil
		if f.Body == "" {
			return
		}
	}
	var validGIFs []giphy.GIF
	if kind == "room" && len(f.Gifs) > 0 {
		if len(f.Gifs) > maxGIFsPerMessage {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "a message can include at most 4 GIFs"}))
			return
		}
		for _, raw := range f.Gifs {
			g, err := giphy.ValidateGIF(raw)
			if err != nil {
				c.enqueue(marshal(errorFrame{Type: "error", Message: "invalid GIF attachment"}))
				return
			}
			validGIFs = append(validGIFs, g)
		}
	}
	// Slash commands (DH-1/D3): same surface for humans and personas. A
	// command either transforms the body (e.g. /roll → the rolled result,
	// which persists + broadcasts normally) or consumes the message.
	transformed := false
	if strings.HasPrefix(f.Body, "/") {
		newBody, consumed := h.handleCommand(c, f, kind, human, persona)
		if consumed {
			return
		}
		f.Body = newBody
		transformed = true
	} else if strings.Contains(f.Body, "/roll ") || strings.Contains(f.Body, "/init ") {
		// Inline commands mid-message: "I lunge! /roll 1d20+5" rolls in place.
		if nb, changed := h.expandInline(context.Background(), c, f.Channel, kind, f.Body); changed {
			f.Body = nb
			transformed = true
		}
	}
	ctx := context.Background()
	var replyToID *string
	if strings.TrimSpace(f.ReplyTo) != "" {
		rid, rerr := h.store.ResolveMessageIDInChannel(ctx, f.Channel, f.ReplyTo)
		if rerr != nil || rid == "" {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "replied message not found in this channel"}))
			return
		}
		replyToID = &rid
	}
	var (
		msg store.Message
		err error
	)
	switch {
	case human != nil && kind == "dm":
		msg, err = h.store.InsertDMUserMessageReply(ctx, f.Channel, human.ID, f.Body, replyToID)
	case human != nil && (len(f.AttachmentIDs) > 0 || len(validGIFs) > 0):
		uid := human.ID
		msg, err = h.store.InsertRoomMessageWithAttachmentsReply(ctx, f.Channel, &uid, nil, nil, replyToID, f.Body, f.AttachmentIDs, validGIFs)
		if len(msg.Attachments) > 0 {
			transformed = true // echo authoritative message with resolved URLs/ids to sender
		}
	case human != nil:
		msg, err = h.store.InsertRoomUserMessageReply(ctx, f.Channel, human.ID, f.Body, replyToID)
	case persona != nil && kind == "dm":
		msg, err = h.store.InsertDMPersonaMessageReply(ctx, f.Channel, persona.ID, f.Body, replyToID)
	case persona != nil:
		// Cast attribution (DH-2): a persona may speak as a named cast member,
		// auto-created on first use ("Grimble exists because the DM spoke as
		// him"). Resolution failure falls back to the persona's own name —
		// the line must never be lost over attribution.
		var subID *string
		if f.SubPersona != "" {
			if sp, created, serr := h.store.ResolveSubPersona(ctx, persona.ID, f.Channel, f.SubPersona); serr == nil {
				subID = &sp.ID
				if created {
					h.broadcastCast(ctx, f.Channel)
				}
			} else {
				log.Printf("gateway cast resolve %q: %v", f.SubPersona, serr)
			}
		}
		if len(f.AttachmentIDs) > 0 || len(validGIFs) > 0 {
			pid := persona.ID
			msg, err = h.store.InsertRoomMessageWithAttachmentsReply(ctx, f.Channel, nil, &pid, subID, replyToID, f.Body, f.AttachmentIDs, validGIFs)
			if len(msg.Attachments) > 0 {
				transformed = true
			}
		} else {
			msg, err = h.store.InsertRoomPersonaMessageReply(ctx, f.Channel, persona.ID, subID, replyToID, f.Body)
		}
	}
	if err != nil {
		if err == store.ErrNoValidAttachments {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "could not attach those files"}))
			return
		}
		log.Printf("gateway persist message: %v", err)
		c.enqueue(marshal(errorFrame{Type: "error", Message: "could not send message"}))
		return
	}
	addressed, ambiguous := h.addressedPersonas(ctx, f.Channel, kind, msg)
	msg.Addressed = addressed
	h.hub.broadcast(f.Channel, marshal(messageFrame{
		Type:        "message",
		Channel:     f.Channel,
		ChannelKind: kind,
		Message:     msg,
		Addressed:   addressed,
	}), broadcastExcept(c, transformed, f.Echo))
	if kind == "room" {
		h.notifyMentions(f.Channel, msg)
	}
	if human != nil && len(ambiguous) > 0 {
		c.enqueue(marshal(noticeFrame{
			Type:    "notice",
			Code:    "ambiguous_mention",
			Channel: f.Channel,
			Names:   ambiguous,
			Message: "More than one agent in this room is named " + strings.Join(ambiguous, ", ") + " — nobody was woken; use their @slug instead.",
		}))
	}
	if human != nil && len(addressed) > 0 {
		h.notifySenderOfflineAgents(ctx, c, f.Channel, addressed)
	}
}

// notifySenderOfflineAgents sends a quiet sender-only notice when a human
// addresses one or more agents that have no live connection in this channel,
// so nobody waits for nothing.
func (h *Handler) notifySenderOfflineAgents(ctx context.Context, c *Client, channel string, addressed []string) {
	var offline []string
	for _, pid := range addressed {
		if h.hub.IsSubscribed(channel, pid) {
			continue
		}
		if p, err := h.store.GetPersona(ctx, pid); err == nil && p.DisplayName != "" {
			offline = append(offline, p.DisplayName)
		}
	}
	if len(offline) == 0 {
		return
	}
	verb := "is"
	if len(offline) > 1 {
		verb = "are"
	}
	c.enqueue(marshal(noticeFrame{
		Type:    "notice",
		Code:    "agent_offline",
		Channel: channel,
		Names:   offline,
		Message: strings.Join(offline, ", ") + " " + verb + " not connected right now — your message is saved and they will catch up on reconnect.",
	}))
}

// addressedPersonas resolves which granted personas a message is explicitly for:
// in a DM, the other persona participant; in a room, personas named with @
// (by slug, display name, unique first word, or cast character name) plus the
// persona authored a replied-to message (if any).
func (h *Handler) addressedPersonas(ctx context.Context, channel, kind string, msg store.Message) ([]string, []string) {
	if kind == "dm" {
		pid, err := h.store.DMOtherPersonaID(ctx, channel, msg.SenderID)
		if err != nil || pid == "" {
			return nil, nil
		}
		return []string{pid}, nil
	}
	personas, err := h.store.PersonasForRoom(ctx, channel)
	if err != nil || len(personas) == 0 {
		return nil, nil
	}
	cast, _ := h.store.RoomCast(ctx, channel)
	ids, amb := store.ResolvePersonaMentions(msg.Body, msg.SenderID, personas, cast)
	return mergeReplyPersona(ids, msg, personas), amb
}

func mergeReplyPersona(ids []string, msg store.Message, granted []store.Persona) []string {
	if msg.ReplyTo == nil || msg.ReplyTo.SenderKind != "persona" || msg.ReplyTo.SenderID == "" || msg.ReplyTo.SenderID == msg.SenderID {
		return ids
	}
	isGranted := false
	for _, p := range granted {
		if p.ID == msg.ReplyTo.SenderID {
			isGranted = true
			break
		}
	}
	if !isGranted {
		return ids
	}
	for _, existing := range ids {
		if existing == msg.ReplyTo.SenderID {
			return ids
		}
	}
	return append(ids, msg.ReplyTo.SenderID)
}

// broadcastExcept decides who is excluded from a message broadcast — the one
// place the echo policy lives. Default: the sender is excluded (its UI renders
// optimistically — AX3-2 carried forward). Two opt-outs return everyone:
//   - transformed: a command rewrote the body (the raw "/roll …" isn't the
//     message), so the sender needs the authoritative result;
//   - echo: the client asked for its own broadcast frame — the server-assigned
//     id/ts — because it doesn't render optimistically (agent clients; claks
//     treaty Q3, ruled 2026-08-25).
func broadcastExcept(c *Client, transformed, echo bool) *Client {
	if transformed || echo {
		return nil
	}
	return c
}

// notifyMentions resolves @tokens in a room message against the server's
// members, persists a notification per mentioned user, and pushes a live
// notification frame to their connections. Best-effort: failures log only.
func (h *Handler) notifyMentions(roomID string, msg store.Message) {
	ctx := context.Background()
	members, err := h.store.MembersForRoom(ctx, roomID)
	if err != nil {
		log.Printf("gateway mentions: members: %v", err)
		return
	}
	for _, uid := range store.MentionedUserIDs(msg.Body, msg.SenderID, members) {
		id, createdAt, err := h.store.CreateMentionNotification(ctx, uid, msg.ID, roomID)
		if err != nil {
			log.Printf("gateway mentions: %v", err)
			continue
		}
		snippet := msg.Body
		if len(snippet) > 120 {
			snippet = snippet[:120]
		}
		h.hub.sendToUser(uid, marshal(notificationFrame{Type: "notification", Notification: store.Notification{
			ID: id, Kind: "mention", RoomID: roomID, MessageID: msg.ID,
			From: msg.SenderName, Snippet: snippet, CreatedAt: createdAt,
		}}))
	}
}

// handleCommand routes a slash-prefixed body. Returns the (possibly
// transformed) body to persist, or consumed=true when the command produced no
// room message (mood set, or an error sent back to the sender only).
// commentRe captures an optional trailing [comment] on any command — flavor
// text rendered with the result: /roll 1d20+5 [swinging at the goblin].
var commentRe = regexp.MustCompile(`\s*\[([^\[\]]{1,200})\]\s*$`)

func splitComment(args string) (string, string) {
	if m := commentRe.FindStringSubmatch(args); m != nil {
		return strings.TrimSpace(strings.TrimSuffix(args, m[0])), strings.TrimSpace(m[1])
	}
	return args, ""
}

func (h *Handler) handleCommand(c *Client, f clientFrame, kind string, human *store.User, persona *store.Persona) (string, bool) {
	args0 := strings.TrimPrefix(f.Body, "/")
	args0, comment := splitComment(args0)
	body, consumed := h.runCommand(c, f, kind, args0, human, persona)
	if !consumed && comment != "" {
		body += " — *" + comment + "*"
	}
	return body, consumed
}

func (h *Handler) runCommand(c *Client, f clientFrame, kind, trimmed string, human *store.User, persona *store.Persona) (string, bool) {
	cmd, args, _ := strings.Cut(trimmed, " ")
	args = strings.TrimSpace(args)
	switch strings.ToLower(cmd) {
	case "initiative", "init":
		return h.handleInitiative(c, f.Channel, kind, args, human, persona)
	case "roll":
		out, err := rollCommand(args)
		if err != nil {
			c.enqueue(marshal(errorFrame{Type: "error", Message: err.Error()}))
			return "", true
		}
		return out, false
	case "me":
		if args == "" {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "usage: /me does something"}))
			return "", true
		}
		return "*" + c.who.Name + " " + args + "*", false
	case "mood":
		h.handleMood(c, clientFrame{Mood: args}, human)
		return "", true
	case "check":
		return h.handleDndCheck(c, f.Channel, args, false)
	case "save":
		return h.handleDndCheck(c, f.Channel, args, true)
	case "attack":
		return h.handleDndAttack(c, f.Channel, args)
	case "cast":
		return h.handleDndCast(c, f.Channel, args)
	case "hp":
		return h.handleDndHP(c, f.Channel, args)
	case "archive", "resume":
		return h.handleProgram(c, f.Channel, strings.ToLower(cmd), human, persona)
	case "dnd":
		return h.handleDndToggle(c, f.Channel, args, human, persona)
	case "campaign":
		return h.handleCampaign(c, f.Channel, args, human, persona)
	default:
		c.enqueue(marshal(errorFrame{Type: "error", Message: "unknown command /" + cmd + " — try /roll, /init, /check, /attack, /me, /mood"}))
		return "", true
	}
}

// broadcastCast pushes the room's full cast list (roster nesting refresh).
func (h *Handler) broadcastCast(ctx context.Context, channel string) {
	cast, err := h.store.RoomCast(ctx, channel)
	if err != nil {
		log.Printf("gateway cast: %v", err)
		return
	}
	h.hub.broadcast(channel, marshal(castFrame{Type: "cast", Channel: channel, Cast: cast}), nil)
}

// handleMood persists a human's roster mood and announces it to every channel
// the connection is subscribed to.
func (h *Handler) handleMood(c *Client, f clientFrame, human *store.User) {
	if human == nil || len(f.Mood) > 32 {
		return
	}
	if err := h.store.SetUserMood(context.Background(), human.ID, f.Mood); err != nil {
		log.Printf("gateway mood: %v", err)
		return
	}
	for _, ch := range h.hub.setMood(c, f.Mood) {
		h.hub.broadcast(ch, marshal(moodFrame{Type: "mood", Channel: ch, Who: c.who}), nil)
	}
}

// handleReaction validates and persists an emoji reaction, then broadcasts it to
// the whole channel (sender included — reactions are idempotent, so no optimistic
//-UI special case). The MessageInChannel guard stops cross-channel UUID guessing.
func (h *Handler) handleReaction(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if f.Channel == "" || f.MessageID == "" || f.Emoji == "" || len(f.Emoji) > 32 {
		return
	}
	if f.Op != "add" && f.Op != "remove" {
		return
	}
	if _, ok := h.channelKind(c, f.Channel, human, persona); !ok {
		return
	}
	ctx := context.Background()
	if ok, err := h.store.MessageInChannel(ctx, f.MessageID, f.Channel); err != nil || !ok {
		return
	}
	var userID, personaID *string
	switch {
	case human != nil:
		userID = &human.ID
	case persona != nil:
		personaID = &persona.ID
	default:
		return
	}
	var err error
	if f.Op == "add" {
		err = h.store.AddReaction(ctx, f.MessageID, userID, personaID, f.Emoji)
	} else {
		err = h.store.RemoveReaction(ctx, f.MessageID, userID, personaID, f.Emoji)
	}
	if err != nil {
		log.Printf("gateway reaction: %v", err)
		return
	}
	h.hub.broadcast(f.Channel, marshal(reactionFrame{
		Type: "reaction", Channel: f.Channel, MessageID: f.MessageID,
		Emoji: f.Emoji, Op: f.Op, Who: c.who,
	}), nil)
}

func (h *Handler) sendHistory(c *Client, channel, kind, afterID string, afterNum int64, limit int) {
	if channel == "" {
		return
	}
	if limit <= 0 {
		limit = historyOnJoin
	}
	ctx := context.Background()
	var (
		msgs []store.Message
		err  error
	)
	if kind == "dm" {
		switch {
		case afterNum > 0:
			msgs, err = h.store.ListDMMessagesAfterNum(ctx, channel, afterNum, limit)
		case afterID != "":
			msgs, err = h.store.ListDMMessagesAfter(ctx, channel, afterID, limit)
		default:
			msgs, err = h.store.ListDMMessages(ctx, channel, limit)
		}
	} else {
		switch {
		case afterNum > 0:
			msgs, err = h.store.ListRoomMessagesAfterNum(ctx, channel, afterNum, limit)
		case afterID != "":
			msgs, err = h.store.ListRoomMessagesAfter(ctx, channel, afterID, limit)
		default:
			msgs, err = h.store.ListRoomMessages(ctx, channel, limit)
		}
	}
	if err != nil {
		log.Printf("gateway history: %v", err)
		c.enqueue(marshal(errorFrame{Type: "error", Message: "could not load history"}))
		return
	}
	if len(msgs) > 0 && c.who.Kind == "persona" {
		h.annotateAddressed(ctx, channel, kind, msgs)
	}
	c.enqueue(marshal(historyFrame{
		Type:        "history",
		Channel:     channel,
		ChannelKind: kind,
		AfterID:     afterID,
		AfterNum:    afterNum,
		Messages:    msgs,
	}))
}

func (h *Handler) annotateAddressed(ctx context.Context, channel, kind string, msgs []store.Message) {
	if kind == "dm" {
		for i := range msgs {
			if pid, err := h.store.DMOtherPersonaID(ctx, channel, msgs[i].SenderID); err == nil && pid != "" {
				msgs[i].Addressed = []string{pid}
			}
		}
		return
	}
	personas, err := h.store.PersonasForRoom(ctx, channel)
	if err != nil || len(personas) == 0 {
		return
	}
	cast, _ := h.store.RoomCast(ctx, channel)
	for i := range msgs {
		// Server-authored card wake notices address only their exact target
		// persona ID (never parse @names out of the title/body, even if deleted).
		if msgs[i].SenderKind == "system" {
			if msgs[i].SystemTargetPersonaID != "" {
				msgs[i].Addressed = []string{msgs[i].SystemTargetPersonaID}
			} else {
				msgs[i].Addressed = nil
			}
			continue
		}
		msgs[i].Addressed = mergeReplyPersona(store.MentionedPersonaIDs(msgs[i].Body, msgs[i].SenderID, personas, cast), msgs[i], personas)
	}
}

// channelKind reports whether the connection may access a channel and whether it
// is a "room" or a "dm" (so the message + history paths route correctly).
func (h *Handler) channelKind(c *Client, channel string, human *store.User, persona *store.Persona) (string, bool) {
	ctx := context.Background()
	switch {
	case human != nil:
		if ok, _ := h.store.UserCanAccessRoom(ctx, channel, human.ID); ok {
			return "room", true
		}
		if ok, _ := h.store.UserCanAccessDM(ctx, channel, human.ID); ok {
			return "dm", true
		}
	case persona != nil:
		active, err := h.store.IsPersonaKeyActive(ctx, persona.ID, c.keyID)
		if err != nil {
			// Transient DB hiccup: refuse this frame and keep the line open.
			log.Printf("gateway key check %s: %v", persona.ID, err)
			c.enqueue(marshal(errorFrame{Type: "error", Message: "temporarily unable to verify access; retry shortly"}))
			return "", false
		}
		if !active {
			h.hub.DisconnectPersonaKey(persona.ID, c.keyID)
			return "", false
		}
		if ok, _ := h.store.PersonaCanAccessRoom(ctx, persona.ID, channel); ok {
			return "room", true
		}
		if ok, _ := h.store.PersonaCanAccessDM(ctx, channel, persona.ID); ok {
			return "dm", true
		}
	}
	return "", false
}

// writePump drains the send channel and keeps the connection alive with pings.
func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()
	for {
		select {
		case payload, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func marshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"type":"error","message":"encode failed"}`)
	}
	return b
}
