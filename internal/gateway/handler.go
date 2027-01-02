package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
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
	maxGIFsPerMessage      = 4
	maxTurnAckPerHour      = 180
	maxRoomRestingPerHour  = 6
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
	ackMu        sync.Mutex
	ackTimes     map[string][]time.Time
	restingTimes map[string][]time.Time
}

// NewHandler builds the gateway handler. dndClient may be a disabled client
// (no URL) — the D&D commands then explain themselves instead of working.
func NewHandler(hub *Hub, st *store.Store, resolve UserResolver, dndClient *dnd.Client) *Handler {
	if hub != nil && st != nil {
		hub.SetSessionValidator(func(ctx context.Context, token string) bool {
			_, ok, err := st.SessionUser(ctx, token)
			return err == nil && ok
		})
	}
	return &Handler{
		hub:      hub,
		store:    st,
		resolve:  resolve,
		dnd:      dndClient,
		ackTimes:     make(map[string][]time.Time),
		restingTimes: make(map[string][]time.Time),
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
	who, human, persona, keyID, ok, authErr := h.authenticate(r)
	if authErr != nil {
		log.Printf("gateway authenticate: %v", authErr)
		http.Error(w, `{"error":"service temporarily unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("gateway upgrade: %v", err)
		return
	}
	var sessionToken string
	if who.Kind == "human" {
		if ck, cerr := r.Cookie("chattermax_session"); cerr == nil {
			sessionToken = ck.Value
		}
	}
	c := &Client{
		hub:          h.hub,
		conn:         conn,
		send:         make(chan []byte, sendBuffer),
		shipNotify:   make(chan struct{}, 1),
		who:          who,
		keyID:        keyID,
		sessionToken: sessionToken,
		subs:         make(map[string]bool),
	}
	h.hub.register(c)
	c.enqueue(marshal(readyFrame{Type: "ready", Session: who, Version: h.version, BootID: h.hub.BootID()}))

	go c.writePump()
	h.readPump(c, human, persona)
}

func (h *Handler) authenticate(r *http.Request) (who Participant, human *store.User, persona *store.Persona, keyID string, ok bool, err error) {
	if u, found := h.resolve(r); found {
		who = Participant{ID: u.ID, Name: u.DisplayName, Kind: "human", Avatar: store.SanitizeAvatarURL(u.AvatarURL), Mood: u.Mood}
		return who, &u, nil, "", true, nil
	}
	var key string
	if authz := r.Header.Get("Authorization"); strings.HasPrefix(authz, "Bearer ") {
		key = strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	}
	if key == "" {
		key = r.URL.Query().Get("key")
	}
	if key != "" {
		p, kid, found, verr := h.store.ValidatePersonaKeyWithID(r.Context(), key)
		if verr != nil {
			return Participant{}, nil, nil, "", false, verr
		}
		if found {
			who = Participant{ID: p.ID, Name: p.DisplayName, Kind: "persona", Avatar: store.SanitizeAvatarURL(p.AvatarURL), RespondPolicy: store.WireRespondPolicy(p.RespondPolicy), Paused: p.Paused}
			return who, nil, &p, kid, true, nil
		}
	}
	return Participant{}, nil, nil, "", false, nil
}

// readPump reads frames until the connection closes, then cleans up presence.
func (h *Handler) readPump(c *Client, human *store.User, persona *store.Persona) {
	defer func() {
		if sm := h.hub.ShipManager(); sm != nil {
			sm.Leave(c)
		}
		chans, sceneChans, awayOnlyChans := h.hub.unregister(c)
		who := h.hub.snapshotWho(c)
		for _, ch := range chans {
			h.hub.broadcast(ch, marshal(presenceFrame{Type: "presence", Channel: ch, State: "leave", Who: &who}), c)
		}
		for _, ch := range sceneChans {
			h.hub.BroadcastRoomSceneState(context.Background(), ch)
		}
		for _, ch := range awayOnlyChans {
			h.hub.BroadcastRoomSceneStateHumans(context.Background(), ch)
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
				h.handleSubscribe(c, ch, human, persona, f.AfterChangeSeq, f.Threaded)
			}
			if f.Channel != "" {
				h.handleSubscribe(c, f.Channel, human, persona, f.AfterChangeSeq, f.Threaded)
			}
		case "message":
			h.handleMessage(c, f, human, persona)
		case "history":
			if kind, ok := h.channelKind(c, f.Channel, human, persona); ok {
				if persona != nil && kind == "room" {
					_, effPolicy, gerr := h.store.EffectiveGrantForPersonaRoom(context.Background(), persona.ID, f.Channel)
					if gerr != nil {
						log.Printf("gateway history grant check %s/%q: %v", persona.ID, f.Channel, gerr)
						continue
					}
					isCursored := f.AfterID != "" || f.AfterNum != 0 || f.AfterChangeSeq != nil
					if effPolicy == "passive" && isCursored {
						// Complete reconnect catch-up immediately with zero pushed messages.
						c.enqueue(marshal(historyFrame{
							Type:        "history",
							Channel:     f.Channel,
							ChannelKind: kind,
							AfterID:     f.AfterID,
							AfterNum:    f.AfterNum,
							Messages:    []store.Message{},
						}))
						continue
					}
				}
				h.sendHistory(c, f.Channel, kind, f.AfterID, f.AfterNum, f.AfterChangeSeq, f.Limit, f.Threaded)
			}
		case "typing":
			if f.Channel != "" {
				if persona != nil && h.isPersonaPaused(context.Background(), persona.ID) {
					continue
				}
				if kind, ok := h.channelKind(c, f.Channel, human, persona); ok {
					if persona != nil && kind == "room" {
						if err := h.store.CheckPersonaCanWriteRoom(context.Background(), f.Channel, persona.ID); err != nil {
							continue
						}
					}
					if c.allowTyping(f.Channel, f.Stop, h.hub.now()) {
						h.hub.broadcast(f.Channel, marshal(typingFrame{Type: "typing", Channel: f.Channel, Who: c.who.Name, WhoID: c.who.ID, WhoKind: c.who.Kind, Stop: f.Stop}), c)
					}
				}
			}
		case "status":
			if persona != nil && ValidPersonaStatus(f.State) {
				if h.isPersonaPaused(context.Background(), persona.ID) {
					continue
				}
				if !c.allowStatus(f.State, h.hub.now()) {
					continue
				}
				noteCh := ""
				note := ""
				if f.Channel != "" && f.Note != "" {
					if kind, ok := h.channelKind(c, f.Channel, human, persona); ok {
						if kind != "room" || h.store.CheckPersonaCanWriteRoom(context.Background(), f.Channel, persona.ID) == nil {
							noteCh = f.Channel
							note = CleanStatusNote(f.Note)
						}
					}
				}
				h.hub.setPersonaStatus(persona.ID, f.State, noteCh, note)
				h.hub.broadcastPersonaStatus(persona.ID, f.State, noteCh, note)
			}
		case "reaction":
			h.handleReaction(c, f, human, persona)
		case "mood":
			h.handleMood(c, f, human)
		case "turn.ack":
			h.handleTurnAck(c, f, persona)
		case "room.resting":
			h.handleRoomResting(c, f, persona)
		case "ping":
			c.enqueue(marshal(struct {
				Type string `json:"type"`
			}{Type: "pong"}))
			if f.Channel != "" {
				if _, ok := h.channelKind(c, f.Channel, human, persona); ok {
					c.enqueue(marshal(presenceFrame{Type: "presence", Channel: f.Channel, Roster: h.hub.rosterFor(f.Channel, c.who.Kind)}))
				}
			}
		case "scene.sit":
			h.handleSceneSit(c, f, human, persona)
		case "scene.stand":
			h.handleSceneStand(c, f, human, persona)
		case "scene.away":
			h.handleSceneAway(c, f, human)
		case "scene.focus":
			h.handleSceneFocus(c, f, human)
		case "ship.join":
			h.handleShipJoin(c, f, human, persona)
		case "ship.me":
			h.handleShipMe(c, data, human, persona)
		case "ship.table":
			h.handleShipTable(c, f, human, persona)
		case "ship.leave":
			h.handleShipLeave(c, human, persona)
		}
	}
}

func (h *Handler) isPersonaPaused(ctx context.Context, personaID string) bool {
	if personaID == "" {
		return false
	}
	latest, err := h.store.GetPersona(ctx, personaID)
	if err != nil {
		// Fail closed on pause check errors so a paused agent never leaks typing/status.
		log.Printf("gateway pause check %s: %v", personaID, err)
		return true
	}
	return latest.Paused
}

func (h *Handler) handleSceneSit(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if human == nil || persona != nil {
		c.enqueue(marshal(errorFrame{Type: "error", Message: ErrChairHumanOnly.Error()}))
		return
	}
	if f.Channel == "" || strings.TrimSpace(f.Chair) == "" {
		c.enqueue(marshal(errorFrame{Type: "error", Message: "channel and chair are required"}))
		return
	}
	ctx := context.Background()
	ok, err := h.store.UserCanAccessRoom(ctx, f.Channel, human.ID)
	if err != nil {
		log.Printf("gateway scene.sit access check %s/%q: %v", human.ID, f.Channel, err)
		c.enqueue(marshal(errorFrame{Type: "error", Message: "temporarily unable to verify access; retry shortly"}))
		return
	}
	if !ok {
		h.hub.UnsubscribeUserChannel(human.ID, f.Channel)
		c.enqueue(marshal(errorFrame{Type: "error", Message: "room not found"}))
		return
	}
	rec, exists, err := h.store.GetRoomScene(ctx, f.Channel, false)
	if err != nil || !exists {
		c.enqueue(marshal(errorFrame{Type: "error", Message: "this channel has no room scene"}))
		return
	}
	chairName := strings.TrimSpace(f.Chair)
	if !rec.Scene.ChairNames()[chairName] {
		c.enqueue(marshal(errorFrame{Type: "error", Message: "unknown chair"}))
		return
	}
	if _, _, err := h.hub.SitChair(ctx, f.Channel, chairName, c.who); err != nil {
		c.enqueue(marshal(errorFrame{Type: "error", Message: err.Error()}))
	}
}

func (h *Handler) handleSceneStand(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if human == nil || persona != nil {
		c.enqueue(marshal(errorFrame{Type: "error", Message: ErrChairHumanOnly.Error()}))
		return
	}
	if f.Channel == "" {
		return
	}
	ctx := context.Background()
	ok, err := h.store.UserCanAccessRoom(ctx, f.Channel, human.ID)
	if err != nil {
		log.Printf("gateway scene.stand access check %s/%q: %v", human.ID, f.Channel, err)
		c.enqueue(marshal(errorFrame{Type: "error", Message: "temporarily unable to verify access; retry shortly"}))
		return
	}
	if !ok {
		h.hub.UnsubscribeUserChannel(human.ID, f.Channel)
		return
	}
	h.hub.StandChair(ctx, f.Channel, human.ID)
}

func (h *Handler) handleSceneAway(c *Client, f clientFrame, human *store.User) {
	if human == nil || f.Channel == "" {
		return
	}
	ctx := context.Background()
	ok, err := h.store.UserCanAccessRoom(ctx, f.Channel, human.ID)
	if err != nil {
		log.Printf("gateway scene.away access check %s/%q: %v", human.ID, f.Channel, err)
		return
	}
	if !ok {
		h.hub.UnsubscribeUserChannel(human.ID, f.Channel)
		return
	}
	h.hub.SetUserAway(ctx, c, f.Channel, f.Away)
}

func (h *Handler) handleSceneFocus(c *Client, f clientFrame, human *store.User) {
	if human == nil {
		return
	}
	ctx := context.Background()
	roomID := strings.TrimSpace(f.Channel)
	if roomID != "" {
		ok, err := h.store.UserCanAccessRoom(ctx, roomID, human.ID)
		if err != nil {
			log.Printf("gateway scene.focus access check %s/%q: %v", human.ID, roomID, err)
		} else if !ok {
			h.hub.UnsubscribeUserChannel(human.ID, roomID)
			roomID = ""
		}
	}
	h.hub.SetUserFocus(ctx, c, roomID)
}

func (h *Handler) handleSubscribe(c *Client, channel string, human *store.User, persona *store.Persona, afterChangeSeq *int64, threaded bool) {
	if channel == "" {
		return
	}
	kind, ok := h.channelKind(c, channel, human, persona)
	if !ok {
		return
	}
	if kind == "dm" {
		h.hub.markChannelDM(channel)
	}
	isPassive := false
	if persona != nil && kind == "room" {
		_, effPolicy, gerr := h.store.EffectiveGrantForPersonaRoom(context.Background(), persona.ID, channel)
		if gerr != nil {
			log.Printf("gateway subscribe grant check %s/%q: %v", persona.ID, channel, gerr)
			return
		}
		isPassive = effPolicy == "passive"
		h.hub.setClientPassiveRoom(c, channel, isPassive)
	}
	if !h.hub.subscribe(c, channel) {
		// Already subscribed: still send a fresh presence snapshot so a waking
		// tab or re-subscribing client refreshes its live roster cleanly.
		c.enqueue(marshal(presenceFrame{Type: "presence", Channel: channel, Roster: h.hub.rosterFor(channel, c.who.Kind)}))
		return
	}
	// Re-check room/channel access AFTER entering h.subs[channel] so a removal
	// that committed and ran Unsubscribe*Channel right before h.hub.subscribe
	// can never leave a stale subscriber behind.
	if _, stillOK := h.channelKind(c, channel, human, persona); !stillOK {
		h.hub.unsubscribe(c, channel)
		c.enqueue(marshal(unsubscribedFrame{Type: "unsubscribed", Channel: channel}))
		return
	}
	if !h.hub.isClientSubscribed(c, channel) {
		return
	}
	// Passive rooms receive no catch-up history, initiative, or cast push on subscribe.
	if isPassive {
		c.enqueue(marshal(presenceFrame{Type: "presence", Channel: channel, Roster: h.hub.rosterFor(channel, c.who.Kind)}))
		h.hub.broadcast(channel, marshal(presenceFrame{Type: "presence", Channel: channel, State: "join", Who: &c.who}), c)
		return
	}
	// History + roster snapshot to the new subscriber, then announce to others.
	h.sendHistory(c, channel, kind, "", 0, afterChangeSeq, historyOnJoin, threaded)
	if !h.hub.isClientSubscribed(c, channel) {
		return
	}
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
		chairs, here := h.hub.RoomScenePresence(context.Background(), channel)
		if c.who.Kind == "persona" {
			chairs, here = StripAwayForPersonas(chairs, here)
		}
		c.enqueue(marshal(sceneStateFrame{Type: "scene.state", Channel: channel, Chairs: chairs, Here: here}))
	}
	if !h.hub.isClientSubscribed(c, channel) {
		return
	}
	who := h.hub.snapshotWho(c)
	h.hub.broadcast(channel, marshal(presenceFrame{Type: "presence", Channel: channel, State: "join", Who: &who}), c)
	if kind == "room" {
		h.hub.BroadcastRoomSceneState(context.Background(), channel)
	}
}

func (h *Handler) handleMessage(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if f.Channel == "" || (f.Body == "" && len(f.AttachmentIDs) == 0 && len(f.Gifs) == 0) {
		return
	}
	if f.Spoken && human == nil {
		c.enqueue(marshal(errorFrame{Type: "error", Message: "only signed-in people can mark a message as spoken"}))
		return
	}
	kind, ok := h.channelKind(c, f.Channel, human, persona)
	if !ok {
		return
	}
	// Server-enforced pause: a paused persona cannot post messages even if its
	// host reconnects, mints a new key, or ignores the paused flag.
	if persona != nil {
		latest, perr := h.store.GetPersona(context.Background(), persona.ID)
		if perr != nil {
			log.Printf("gateway pause check (%s): %v", persona.ID, perr)
			c.enqueue(marshal(errorFrame{Type: "error", Message: "temporarily unable to verify access; retry shortly"}))
			return
		}
		if latest.Paused {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "this agent is paused"}))
			return
		}
	}
	if persona != nil && kind == "room" {
		if err := h.store.CheckPersonaCanWriteRoom(context.Background(), f.Channel, persona.ID); store.IsAgentWriteRefusal(err) {
			sendWriteRefusal(c, f.Channel, err)
			return
		} else if err != nil {
			log.Printf("gateway people_only check: %v", err)
			c.enqueue(marshal(errorFrame{Type: "error", Message: "could not send message"}))
			return
		}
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
	// Server-owned thread root resolution (one level only, same room enforced):
	// 1) Explicit threadRootId resolves to its canonical top-level root and sets
	//    replyToID = root when empty so old clients still see the answer as a reply.
	// 2) Older clients (e.g. attached agents) that only pass replyTo targeting a
	//    message already inside a thread inherit that thread's root automatically.
	var threadRootID *string
	if kind == "room" {
		if strings.TrimSpace(f.ThreadRootID) != "" {
			rootID, terr := h.store.ResolveThreadRootInChannel(ctx, f.Channel, f.ThreadRootID)
			if terr != nil || rootID == "" {
				c.enqueue(marshal(errorFrame{Type: "error", Message: "thread message not found in this channel"}))
				return
			}
			threadRootID = &rootID
			if replyToID == nil {
				r := rootID
				replyToID = &r
			}
		} else if replyToID != nil {
			if inherited, terr := h.store.ThreadRootForMessageInChannel(ctx, f.Channel, *replyToID); terr == nil && inherited != "" {
				threadRootID = &inherited
			}
		}
	}
	var aboutCardID *string
	if strings.TrimSpace(f.AboutCardID) != "" {
		if kind != "room" {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "could not link that card"}))
			return
		}
		var uid, pid string
		if human != nil {
			uid = human.ID
		}
		if persona != nil {
			pid = persona.ID
		}
		ref, cerr := h.store.ResolveCardForRoomMessage(ctx, f.Channel, strings.TrimSpace(f.AboutCardID), uid, pid)
		if cerr != nil {
			switch cerr {
			case store.ErrCardRoomPaused:
				c.enqueue(marshal(errorFrame{Type: "error", Message: "this room is paused"}))
			case store.ErrCardRoomReadOnly:
				c.enqueue(marshal(errorFrame{Type: "error", Message: "agents cannot answer in this room"}))
			default:
				c.enqueue(marshal(errorFrame{Type: "error", Message: "could not link that card"}))
			}
			return
		}
		id := ref.ID
		aboutCardID = &id
	}
	var (
		msg store.Message
		err error
	)
	spoken := f.Spoken && human != nil && !transformed
	switch {
	case human != nil && kind == "dm":
		msg, err = h.store.InsertDMUserMessageReplySpoken(ctx, f.Channel, human.ID, f.Body, replyToID, spoken)
	case human != nil && (len(f.AttachmentIDs) > 0 || len(validGIFs) > 0):
		uid := human.ID
		msg, err = h.store.InsertRoomMessageWithAttachmentsThreadSpokenAboutCard(ctx, f.Channel, &uid, nil, nil, replyToID, threadRootID, f.Body, f.AttachmentIDs, validGIFs, spoken, aboutCardID)
		if len(msg.Attachments) > 0 {
			transformed = true // echo authoritative message with resolved URLs/ids to sender
		}
	case human != nil:
		msg, err = h.store.InsertRoomUserMessageInThreadSpokenAboutCard(ctx, f.Channel, human.ID, f.Body, replyToID, threadRootID, spoken, aboutCardID)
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
			msg, err = h.store.InsertRoomMessageWithAttachmentsThreadSpokenAboutCard(ctx, f.Channel, nil, &pid, subID, replyToID, threadRootID, f.Body, f.AttachmentIDs, validGIFs, false, aboutCardID)
			if len(msg.Attachments) > 0 {
				transformed = true
			}
		} else {
			msg, err = h.store.InsertRoomPersonaMessageInThreadAboutCard(ctx, f.Channel, persona.ID, subID, replyToID, threadRootID, f.Body, aboutCardID)
		}
	}
	if err != nil {
		if store.IsAgentWriteRefusal(err) {
			sendWriteRefusal(c, f.Channel, err)
			return
		}
		if err == store.ErrNoValidAttachments {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "could not attach those files"}))
			return
		}
		log.Printf("gateway persist message: %v", err)
		c.enqueue(marshal(errorFrame{Type: "error", Message: "could not send message"}))
		return
	}
	addressed, ambiguous, suppressed, suppressedIDs := h.addressedPersonas(ctx, f.Channel, kind, msg)
	if suppressed {
		_ = h.store.MarkMessageAddressingSuppressed(ctx, msg.ID)
	}
	if len(suppressedIDs) > 0 {
		_ = h.store.MarkMessageSuppressedPersonas(ctx, msg.ID, suppressedIDs)
	}
	if kind == "room" && (human != nil || isSubstantiveRoomMessage(msg)) {
		_ = h.store.ClearRoomResting(ctx, f.Channel)
	}
	var (
		calledUserIDs map[string]bool
		notifFrames   []pendingUserFrame
	)
	if kind == "room" {
		h.hub.EvictUnauthorizedInRoom(ctx, f.Channel)
		mentionCtx, cancelMentions := context.WithTimeout(ctx, 2*time.Second)
		var mentioned []string
		mentioned, notifFrames = h.prepareMentions(mentionCtx, f.Channel, msg)
		cancelMentions()
		if len(mentioned) > 0 {
			calledUserIDs = make(map[string]bool, len(mentioned))
			for _, uid := range mentioned {
				calledUserIDs[uid] = true
			}
		}
	}
	msg.Addressed = addressed
	basePayload := marshal(messageFrame{
		Type:        "message",
		Channel:     f.Channel,
		ChannelKind: kind,
		Message:     msg,
		Addressed:   addressed,
	})
	var calledPayload []byte
	if len(calledUserIDs) > 0 {
		calledMsg := msg
		calledMsg.CallsMe = true
		calledPayload = marshal(messageFrame{
			Type:        "message",
			Channel:     f.Channel,
			ChannelKind: kind,
			Message:     calledMsg,
			Addressed:   addressed,
		})
	}
	h.hub.broadcastMessage(f.Channel, basePayload, calledPayload, calledUserIDs, broadcastExcept(c, transformed, f.Echo))
	if kind == "room" && msg.ThreadRootID == "" && !msg.SystemNotice && msg.SenderKind != "system" && msg.Num > 0 {
		excludeUID := ""
		if human != nil {
			excludeUID = human.ID
		}
		h.hub.BroadcastRoomUnread(ctx, f.Channel, excludeUID, msg.Num, "add")
	}
	if kind == "dm" {
		if summaries, serr := h.store.DMHumanSummaries(ctx, f.Channel); serr == nil {
			for _, item := range summaries {
				hasUnread := human == nil || item.UserID != human.ID
				h.hub.SendDMAdded(item.UserID, item.Summary, hasUnread)
			}
		}
	}
	for _, nf := range notifFrames {
		h.hub.sendToUser(nf.uid, nf.frame)
	}
	if kind == "room" {
		if persona != nil {
			_ = h.store.RecordRoomTurnEvent(ctx, f.Channel, persona.ID, "reply")
		}
		for _, pid := range addressed {
			_ = h.store.RecordRoomTurnEvent(ctx, f.Channel, pid, "delivery")
		}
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
//
// Server-enforced STOP rules:
//   - System notices never address any persona.
//   - While a room has working_paused=true, agent-authored messages never address
//     any persona (suppressed=true so reconnect catch-up never wakes them either).
//   - A persona with paused=true is stripped from addressed across all channels.
func (h *Handler) addressedPersonas(ctx context.Context, channel, kind string, msg store.Message) ([]string, []string, bool, []string) {
	if msg.SystemNotice || msg.SuppressedAddressing {
		return nil, nil, false, nil
	}
	if kind == "dm" {
		pid, err := h.store.DMOtherPersonaID(ctx, channel, msg.SenderID)
		if err != nil || pid == "" {
			return nil, nil, false, nil
		}
		if p, err := h.store.GetPersona(ctx, pid); err == nil && p.Paused {
			return nil, nil, true, []string{pid}
		}
		return []string{pid}, nil, false, nil
	}
	peopleOnly := false
	if room, err := h.store.GetRoom(ctx, channel); err == nil {
		peopleOnly = room.PeopleOnly
		if room.PeopleOnly {
			return nil, nil, true, nil
		}
		if msg.SenderKind == "persona" && room.WorkingPaused {
			return nil, nil, true, nil
		}
	}
	personas, err := h.store.PersonasForRoom(ctx, channel)
	if err != nil || len(personas) == 0 {
		return nil, nil, false, nil
	}
	cast, _ := h.store.RoomCast(ctx, channel)
	ids, amb := store.ResolvePersonaMentions(msg.Body, msg.SenderID, personas, cast)
	ids = mergeReplyPersona(ids, msg, personas)
	ids = mergeAboutCardPersona(ids, msg, personas)
	if len(ids) == 0 {
		return nil, amb, false, nil
	}
	pausedSet := make(map[string]bool, len(personas))
	for _, p := range personas {
		if p.Paused {
			pausedSet[p.ID] = true
		}
	}
	grants, gerr := h.store.EffectiveGrantsForRoom(ctx, channel)
	if gerr != nil {
		log.Printf("gateway addressedPersonas grants %q: %v", channel, gerr)
		return nil, nil, true, nil
	}
	filtered := make([]string, 0, len(ids))
	var suppressedIDs []string
	for _, id := range ids {
		suppress := pausedSet[id]
		if !suppress {
			if g, ok := grants[id]; ok {
				if g.EffectiveRespondPolicy == "passive" || store.EffectiveWriteMode(peopleOnly, g.WriteMode) != "write" {
					suppress = true
				}
			}
		}
		if suppress {
			suppressedIDs = append(suppressedIDs, id)
		} else {
			filtered = append(filtered, id)
		}
	}
	// Mark message suppressed if every resolved persona target was paused so a
	// later resume+reconnect does not wake on messages sent during STOP; also
	// return per-persona suppressedIDs for partial-pause multi-mention messages.
	allPaused := len(filtered) == 0
	return filtered, amb, allPaused, suppressedIDs
}

var (
	substantivePathRe = regexp.MustCompile(`(?:\b[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+\b|\b[A-Za-z0-9_.-]+\.(?:go|ts|tsx|js|mjs|vue|sql|md|json|ya?ml|sh|py|css|html|txt)\b)`)
	substantiveNumRe  = regexp.MustCompile(`\d`)
)

func isSubstantiveRoomMessage(msg store.Message) bool {
	if len(msg.Attachments) > 0 {
		return true
	}
	body := strings.TrimSpace(msg.Body)
	return strings.Contains(body, "?") ||
		strings.Contains(body, "`") ||
		len([]rune(body)) > 120 ||
		substantivePathRe.MatchString(body) ||
		substantiveNumRe.MatchString(body)
}

// handleTurnAck records a client-reported turn ack, strictly bound to the
// authenticated persona and a room it is granted to, with an hourly rate cap.
func (h *Handler) handleTurnAck(c *Client, f clientFrame, persona *store.Persona) {
	if persona == nil || f.Channel == "" {
		return
	}
	kind, ok := h.channelKind(c, f.Channel, nil, persona)
	if !ok || kind != "room" {
		return
	}
	if err := h.store.CheckPersonaCanWriteRoom(context.Background(), f.Channel, persona.ID); err != nil {
		return
	}
	now := time.Now().UTC()
	if !h.allowTurnAck(persona.ID, f.Channel, now) {
		return
	}
	_ = h.store.RecordRoomTurnEvent(context.Background(), f.Channel, persona.ID, "reported")
}

func (h *Handler) allowTurnAck(personaID, channel string, now time.Time) bool {
	key := personaID + ":" + channel
	cutoff := now.Add(-time.Hour)
	h.ackMu.Lock()
	defer h.ackMu.Unlock()
	list := h.ackTimes[key]
	kept := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxTurnAckPerHour {
		h.ackTimes[key] = kept
		return false
	}
	kept = append(kept, now)
	h.ackTimes[key] = kept
	return true
}

func (h *Handler) allowRoomResting(personaID, channel string, now time.Time) bool {
	key := personaID + ":" + channel
	cutoff := now.Add(-time.Hour)
	h.ackMu.Lock()
	defer h.ackMu.Unlock()
	list := h.restingTimes[key]
	kept := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxRoomRestingPerHour {
		h.restingTimes[key] = kept
		return false
	}
	kept = append(kept, now)
	h.restingTimes[key] = kept
	return true
}

// handleRoomResting handles a persona client's report that a working room has
// entered automatic loop rest. Deduplicates per room and records ONE quiet
// notice on the server owner's alert list (buzzing and waking nobody).
func (h *Handler) handleRoomResting(c *Client, f clientFrame, persona *store.Persona) {
	if persona == nil || f.Channel == "" {
		return
	}
	kind, ok := h.channelKind(c, f.Channel, nil, persona)
	if !ok || kind != "room" {
		return
	}
	if err := h.store.CheckPersonaCanWriteRoom(context.Background(), f.Channel, persona.ID); err != nil {
		return
	}
	now := time.Now().UTC()
	if !h.allowRoomResting(persona.ID, f.Channel, now) {
		return
	}
	ctx := context.Background()
	room, newlyResting, err := h.store.MarkRoomRestingIfNew(ctx, f.Channel, now)
	if err != nil || !newlyResting {
		return
	}
	ownerID, err := h.store.RoomOwnerUserID(ctx, f.Channel)
	if err != nil || ownerID == "" {
		return
	}
	if ok, aerr := h.store.UserCanAccessRoom(ctx, f.Channel, ownerID); aerr != nil || !ok {
		return
	}
	body := "Agents are only thanking each other in #" + room.Name + ", so it rests. Anything new wakes it again."
	id, createdAt, err := h.store.CreateRoomRestingNotification(ctx, ownerID, f.Channel, body)
	if err != nil {
		log.Printf("gateway room.resting notify: %v", err)
		return
	}
	if ok, aerr := h.store.UserCanAccessRoom(ctx, f.Channel, ownerID); aerr != nil || !ok {
		return
	}
	h.hub.sendToUser(ownerID, marshal(notificationFrame{
		Type: "notification",
		Notification: store.Notification{
			ID:        id,
			Kind:      "room_resting",
			RoomID:    f.Channel,
			RoomName:  room.Name,
			From:      "Chattermax",
			Snippet:   body,
			Quiet:     true,
			CreatedAt: createdAt,
		},
	}))
}

// ExpireWorkingRoomsOnce checks for expired working rooms, reverts them to
// 'people', prunes stops left behind by departed members (keeping the room
// stopped), posts one server-authored room line for each, and broadcasts
// room.updated + the room line. Returns the count of expired rooms.
func ExpireWorkingRoomsOnce(ctx context.Context, st *store.Store, hub *Hub, now time.Time) int {
	if departed, derr := st.PruneDepartedRoomStops(ctx); derr == nil {
		for _, d := range departed {
			if hub != nil {
				hub.BroadcastRoomUpdated(d.Room)
			}
			who := strings.TrimSpace(d.Name)
			if who == "" {
				who = "Someone"
			}
			body := who + " is no longer in this room. Their stop is lifted."
			if ownerID, err := st.RoomOwnerUserID(ctx, d.Room.ID); err == nil && ownerID != "" {
				if msg, merr := st.InsertRoomSystemNotice(ctx, d.Room.ID, ownerID, body); merr == nil && hub != nil {
					hub.BroadcastSystemMessage(d.Room.ID, msg)
				}
			}
		}
	} else {
		log.Printf("prune departed room stops: %v", derr)
	}
	expired, err := st.ExpireWorkingRooms(ctx, now)
	if err != nil {
		log.Printf("expire working rooms: %v", err)
		return 0
	}
	for _, r := range expired {
		if hub != nil {
			hub.BroadcastRoomUpdated(r)
		}
		if ownerID, err := st.RoomOwnerUserID(ctx, r.ID); err == nil && ownerID != "" {
			if msg, merr := st.InsertRoomSystemNotice(ctx, r.ID, ownerID, "Working room expired and returned to a people room."); merr == nil && hub != nil {
				hub.BroadcastSystemMessage(r.ID, msg)
			}
		}
	}
	return len(expired)
}

func mergeReplyPersona(ids []string, msg store.Message, granted []store.Persona) []string {
	if msg.ReplyTo == nil || msg.ReplyTo.SenderKind != "persona" || msg.ReplyTo.SenderID == "" || msg.ReplyTo.SenderID == msg.SenderID {
		return ids
	}
	// Inside a thread, reply_to_id defaults to thread_root_id for Release 12 /
	// old-client compatibility. Only wake an agent in a thread when explicitly
	// named with @ or directly replying to a specific in-thread message.
	if msg.ThreadRootID != "" && msg.ReplyTo.ID == msg.ThreadRootID {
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

// mergeAboutCardPersona addresses the persona that asked a card (or the granted
// persona matching the card's owner name) when a human sends a message linked to
// that card and has not explicitly mentioned a different persona.
func mergeAboutCardPersona(ids []string, msg store.Message, granted []store.Persona) []string {
	if msg.SenderKind != "human" || msg.AboutCard == nil || len(ids) > 0 {
		return ids
	}
	targetID := msg.AboutCard.OwnerPersonaID
	if targetID != "" {
		for _, p := range granted {
			if p.ID == targetID {
				return append(ids, p.ID)
			}
		}
	}
	ownerName := strings.TrimSpace(msg.AboutCard.OwnerName)
	if ownerName != "" {
		for _, p := range granted {
			if strings.EqualFold(p.DisplayName, ownerName) || strings.EqualFold(p.Slug, ownerName) {
				return append(ids, p.ID)
			}
		}
	}
	return ids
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

type pendingUserFrame struct {
	uid   string
	frame []byte
}

// prepareMentions resolves @tokens in a room message against the room's
// members, persists a notification per mentioned user, and returns the exact
// mentioned user IDs (for live CallsMe parity with the bell) plus queued
// notification frames to send right after the message broadcast. Bounded by
// ctx so a slow database never stalls message delivery. Best-effort: failures
// log only.
func (h *Handler) prepareMentions(ctx context.Context, roomID string, msg store.Message) ([]string, []pendingUserFrame) {
	members, err := h.store.MembersForRoom(ctx, roomID)
	if err != nil {
		log.Printf("gateway mentions: members: %v", err)
		return nil, nil
	}
	var mentioned []string
	var frames []pendingUserFrame
	notified := map[string]bool{}
	sendBell := func(uid, kind string) {
		if uid == "" || uid == msg.SenderID || notified[uid] {
			return
		}
		notified[uid] = true
		if ok, aerr := h.store.UserCanAccessRoom(ctx, roomID, uid); aerr != nil || !ok {
			return
		}
		quiet, qerr := h.store.IsRoomNotifQuiet(ctx, uid, roomID, kind, msg.SenderKind)
		if qerr != nil {
			log.Printf("gateway mentions: quiet check: %v", qerr)
			return
		}
		id, createdAt, err := h.store.CreateNotificationWithQuiet(ctx, uid, kind, msg.ID, roomID, quiet)
		if err != nil {
			log.Printf("gateway mentions: %v", err)
			return
		}
		if ok, aerr := h.store.UserCanAccessRoom(ctx, roomID, uid); aerr != nil || !ok {
			return
		}
		if kind == "mention" {
			// Keep the gold edge in the room even when the bell is silent.
			mentioned = append(mentioned, uid)
		}
		if quiet {
			return
		}
		snippet := store.TruncateRunes(msg.Body, 120)
		frames = append(frames, pendingUserFrame{
			uid: uid,
			frame: marshal(notificationFrame{Type: "notification", Notification: store.Notification{
				ID: id, Kind: kind, RoomID: roomID, MessageID: msg.ID, ThreadRootID: msg.ThreadRootID,
				From: msg.SenderName, Snippet: snippet, CreatedAt: createdAt,
			}}),
		})
	}
	for _, uid := range store.MentionedUserIDs(msg.Body, msg.SenderID, members) {
		sendBell(uid, "mention")
	}
	if msg.ThreadRootID != "" {
		if participants, perr := h.store.ThreadParticipantUserIDs(ctx, roomID, msg.ThreadRootID, msg.SenderID); perr == nil {
			for _, uid := range participants {
				sendBell(uid, "thread")
			}
		} else {
			log.Printf("gateway thread participants: %v", perr)
		}
	}
	return mentioned, frames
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
		return h.handleDndCheck(c, f.Channel, kind, args, false)
	case "save":
		return h.handleDndCheck(c, f.Channel, kind, args, true)
	case "attack":
		return h.handleDndAttack(c, f.Channel, kind, args)
	case "cast":
		return h.handleDndCast(c, f.Channel, kind, args)
	case "hp":
		return h.handleDndHP(c, f.Channel, kind, args)
	case "archive", "resume":
		return h.handleProgram(c, f.Channel, kind, strings.ToLower(cmd), human, persona)
	case "dnd":
		return h.handleDndToggle(c, f.Channel, kind, args, human, persona)
	case "campaign":
		return h.handleCampaign(c, f.Channel, kind, args, human, persona)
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
	chans := h.hub.setMood(c, f.Mood)
	who := h.hub.snapshotWho(c)
	for _, ch := range chans {
		h.hub.broadcast(ch, marshal(moodFrame{Type: "mood", Channel: ch, Who: who}), nil)
	}
}

// handleReaction validates and persists an emoji reaction, then broadcasts it to
// the whole channel (sender included — reactions are idempotent, so no optimistic
// UI special case). The MessageInChannel guard stops cross-channel UUID guessing.
// Custom server emoji reactions use "custom:<uuid>" and are restricted to rooms
// whose server owns that emoji.
func (h *Handler) handleReaction(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if f.Channel == "" || f.MessageID == "" || f.Emoji == "" {
		return
	}
	if f.Op != "add" && f.Op != "remove" {
		return
	}
	kind, ok := h.channelKind(c, f.Channel, human, persona)
	if !ok {
		return
	}
	// Server-enforced pause: a paused persona cannot react even if its host
	// reconnects, mints a new key, or ignores the paused flag.
	if persona != nil {
		latest, perr := h.store.GetPersona(context.Background(), persona.ID)
		if perr != nil {
			log.Printf("gateway pause check (%s): %v", persona.ID, perr)
			c.enqueue(marshal(errorFrame{Type: "error", Message: "temporarily unable to verify access; retry shortly"}))
			return
		}
		if latest.Paused {
			c.enqueue(marshal(errorFrame{Type: "error", Message: "this agent is paused"}))
			return
		}
	}
	ctx := context.Background()
	if persona != nil && kind == "room" {
		if err := h.store.CheckPersonaCanReactRoom(ctx, f.Channel, persona.ID); store.IsAgentWriteRefusal(err) {
			sendWriteRefusal(c, f.Channel, err)
			return
		} else if err != nil {
			log.Printf("gateway reaction write_mode check: %v", err)
			return
		}
	}
	emoji := f.Emoji
	emojiName := ""
	if emojiID, isCustom := store.ParseCustomEmojiReaction(emoji); isCustom {
		if kind != "room" {
			return
		}
		name, active, exists, err := h.store.LookupCustomEmojiForRoom(ctx, emojiID, f.Channel)
		if err != nil {
			log.Printf("gateway reaction lookup: %v", err)
			return
		}
		if f.Op == "add" && !active {
			return
		}
		if f.Op == "remove" && !exists {
			return
		}
		emoji = "custom:" + strings.ToLower(emojiID)
		if active {
			emojiName = name
		}
	} else {
		if strings.HasPrefix(emoji, "custom:") || len(emoji) > 32 {
			return
		}
	}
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
		err = h.store.AddReaction(ctx, f.MessageID, userID, personaID, emoji)
	} else {
		err = h.store.RemoveReaction(ctx, f.MessageID, userID, personaID, emoji)
	}
	if err != nil {
		if store.IsAgentWriteRefusal(err) {
			sendWriteRefusal(c, f.Channel, err)
			return
		}
		if errors.Is(err, store.ErrReactionLimit) {
			c.enqueue(marshal(errorFrame{Type: "error", Code: "reaction_limit", Channel: f.Channel, Message: store.ErrReactionLimit.Error()}))
			return
		}
		log.Printf("gateway reaction: %v", err)
		return
	}
	who := h.hub.snapshotWho(c)
	h.hub.broadcast(f.Channel, marshal(reactionFrame{
		Type: "reaction", Channel: f.Channel, MessageID: f.MessageID,
		Emoji: emoji, EmojiName: emojiName, Op: f.Op, Who: who,
	}), nil)
}

func (h *Handler) sendHistory(c *Client, channel, kind, afterID string, afterNum int64, afterChangeSeq *int64, limit int, threaded bool) {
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
		case threaded:
			msgs, err = h.store.ListRoomMessagesTopLevel(ctx, channel, limit)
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
	if len(msgs) > 0 && kind == "room" && c.who.Kind == "human" {
		_ = h.store.MarkCallsMe(ctx, c.who.ID, msgs)
	}
	changeSeq, _ := h.store.ChannelChangeSeq(ctx, channel, kind)
	var updated []store.Message
	if afterChangeSeq != nil && *afterChangeSeq >= 0 {
		const changeLimit = 200
		if chg, cerr := h.store.ListChannelChangesAfterSeq(ctx, channel, kind, *afterChangeSeq, changeLimit); cerr == nil && len(chg) > 0 {
			updated = chg
			if len(chg) >= changeLimit {
				changeSeq = chg[len(chg)-1].ChangeSeq
			}
			if kind == "room" && c.who.Kind == "human" {
				_ = h.store.MarkCallsMe(ctx, c.who.ID, updated)
			}
		}
	}
	c.enqueue(marshal(historyFrame{
		Type:        "history",
		Channel:     channel,
		ChannelKind: kind,
		AfterID:     afterID,
		AfterNum:    afterNum,
		ChangeSeq:   changeSeq,
		Messages:    msgs,
		Updated:     updated,
	}))
}

func (h *Handler) annotateAddressed(ctx context.Context, channel, kind string, msgs []store.Message) {
	if kind == "dm" {
		for i := range msgs {
			if msgs[i].SystemNotice || msgs[i].SuppressedAddressing {
				continue
			}
			if pid, err := h.store.DMOtherPersonaID(ctx, channel, msgs[i].SenderID); err == nil && pid != "" {
				if p, perr := h.store.GetPersona(ctx, pid); perr == nil && p.Paused {
					continue
				}
				msgs[i].Addressed = []string{pid}
			}
		}
		return
	}
	roomPaused := false
	peopleOnly := false
	if room, err := h.store.GetRoom(ctx, channel); err == nil {
		roomPaused = room.WorkingPaused
		peopleOnly = room.PeopleOnly
	}
	if peopleOnly {
		return
	}
	personas, err := h.store.PersonasForRoom(ctx, channel)
	if err != nil || len(personas) == 0 {
		return
	}
	pausedSet := make(map[string]bool, len(personas))
	for _, p := range personas {
		if p.Paused {
			pausedSet[p.ID] = true
		}
	}
	grants, gerr := h.store.EffectiveGrantsForRoom(ctx, channel)
	if gerr != nil {
		log.Printf("gateway annotateAddressed grants %q: %v", channel, gerr)
		return
	}
	isSuppressedTarget := func(pid string) bool {
		if pausedSet[pid] {
			return true
		}
		if g, ok := grants[pid]; ok {
			if g.EffectiveRespondPolicy == "passive" || store.EffectiveWriteMode(peopleOnly, g.WriteMode) != "write" {
				return true
			}
		}
		return false
	}
	cast, _ := h.store.RoomCast(ctx, channel)
	for i := range msgs {
		if msgs[i].SystemNotice || msgs[i].SuppressedAddressing {
			continue
		}
		// Server-authored card wake notices address only their exact target
		// persona ID (never parse @names out of the title/body, even if deleted).
		// Paused/passive/non-write personas stay silent.
		if msgs[i].SenderKind == "system" {
			if msgs[i].SystemTargetPersonaID != "" && !isSuppressedTarget(msgs[i].SystemTargetPersonaID) {
				msgs[i].Addressed = []string{msgs[i].SystemTargetPersonaID}
			} else {
				msgs[i].Addressed = nil
			}
			continue
		}
		if roomPaused && msgs[i].SenderKind == "persona" {
			continue
		}
		ids := mergeReplyPersona(store.MentionedPersonaIDs(msgs[i].Body, msgs[i].SenderID, personas, cast), msgs[i], personas)
		ids = mergeAboutCardPersona(ids, msgs[i], personas)
		if len(ids) == 0 {
			continue
		}
		supSet := make(map[string]bool, len(msgs[i].SuppressedPersonaIDs))
		for _, sid := range msgs[i].SuppressedPersonaIDs {
			supSet[sid] = true
		}
		filtered := make([]string, 0, len(ids))
		for _, id := range ids {
			if !isSuppressedTarget(id) && !supSet[id] {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) > 0 {
			msgs[i].Addressed = filtered
		}
	}
}

func sendWriteRefusal(c *Client, channel string, err error) {
	code := "read_only"
	switch {
	case errors.Is(err, store.ErrPeopleOnlyRoom):
		code = "people_only"
	case errors.Is(err, store.ErrPersonaReactOnly):
		code = "react_only"
	}
	c.enqueue(marshal(errorFrame{Type: "error", Code: code, Channel: channel, Message: err.Error()}))
}

// channelKind reports whether the connection may access a channel and whether it
// is a "room" or a "dm" (so the message + history paths route correctly).
func (h *Handler) channelKind(c *Client, channel string, human *store.User, persona *store.Persona) (string, bool) {
	ctx := context.Background()
	switch {
	case human != nil:
		okRoom, errRoom := h.store.UserCanAccessRoom(ctx, channel, human.ID)
		if errRoom == nil && okRoom {
			return "room", true
		}
		okDM, errDM := h.store.UserCanAccessDM(ctx, channel, human.ID)
		if errDM == nil && okDM {
			return "dm", true
		}
		if errRoom == nil && errDM == nil && h.hub.IsSubscribed(channel, human.ID) {
			h.hub.UnsubscribeUserChannel(human.ID, channel)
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
func (h *Handler) handleShipJoin(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if human == nil || persona != nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: f.ServerID, Message: "only people can board the ship"}))
		return
	}
	sm := h.hub.ShipManager()
	if sm == nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: f.ServerID, Message: "ship is not available"}))
		return
	}
	if err := sm.Join(context.Background(), c, *human, f.ServerID, f.Win); err != nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: f.ServerID, Message: err.Error()}))
	}
}

type shipMeWire struct {
	ServerID string          `json:"serverId"`
	Win      string          `json:"win"`
	At       string          `json:"at"`
	E        json.RawMessage `json:"e"`
	Y        json.RawMessage `json:"y"`
	P        json.RawMessage `json:"p"`
	Front    *bool           `json:"front"`
}

func (h *Handler) handleShipMe(c *Client, raw []byte, human *store.User, persona *store.Persona) {
	if human == nil || persona != nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", Message: "only people can board the ship"}))
		return
	}
	sm := h.hub.ShipManager()
	if sm == nil {
		return
	}
	var m shipMeWire
	if err := json.Unmarshal(raw, &m); err != nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", Message: "invalid ship pose"}))
		return
	}
	var e []float64
	eTrim := strings.TrimSpace(string(m.E))
	if eTrim != "" && eTrim != "null" {
		if err := json.Unmarshal(m.E, &e); err != nil {
			c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: m.ServerID, Message: "invalid ship coordinates"}))
			return
		}
	}
	var y, p float64
	if len(m.Y) > 0 {
		if err := json.Unmarshal(m.Y, &y); err != nil {
			c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: m.ServerID, Message: "invalid ship yaw"}))
			return
		}
	}
	if len(m.P) > 0 {
		if err := json.Unmarshal(m.P, &p); err != nil {
			c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: m.ServerID, Message: "invalid ship pitch"}))
			return
		}
	}
	if _, err := sm.UpdatePose(c, m.ServerID, m.Win, m.At, e, y, p, m.Front); err != nil {
		if errors.Is(err, ErrShipNotAboard) {
			c.enqueue(marshal(shipRejoinFrame{Type: "ship.rejoin", ServerID: m.ServerID}))
			return
		}
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: m.ServerID, Message: err.Error()}))
	}
}

func (h *Handler) handleShipTable(c *Client, f clientFrame, human *store.User, persona *store.Persona) {
	if human == nil || persona != nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: f.ServerID, Message: "only people can change the ship table"}))
		return
	}
	sm := h.hub.ShipManager()
	if sm == nil {
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: f.ServerID, Message: "ship is not available"}))
		return
	}
	what := ""
	if f.What != nil {
		what = *f.What
	}
	if err := sm.SetTable(context.Background(), c, f.ServerID, what); err != nil {
		if errors.Is(err, ErrShipTableThrottled) {
			return
		}
		if errors.Is(err, ErrShipNotAboard) {
			c.enqueue(marshal(shipRejoinFrame{Type: "ship.rejoin", ServerID: f.ServerID}))
			return
		}
		c.enqueue(marshal(shipErrorFrame{Type: "ship.error", ServerID: f.ServerID, Message: err.Error()}))
	}
}

func (h *Handler) handleShipLeave(c *Client, human *store.User, persona *store.Persona) {
	if human == nil || persona != nil {
		return
	}
	if sm := h.hub.ShipManager(); sm != nil {
		sm.Leave(c)
	}
}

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
		case <-c.shipNotify:
			payload := c.takeShipState()
			if len(payload) == 0 {
				continue
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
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
