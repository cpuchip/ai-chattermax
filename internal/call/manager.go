package call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
)

const (
	MaxCallParticipants  = 4
	DefaultMaxDuration   = 2 * time.Hour
	DefaultWarnBefore    = 5 * time.Minute
	DefaultPollInterval  = 2 * time.Second
	DefaultTicketTTL     = 3 * time.Minute
	joinConnectGrace     = 20 * time.Second
	lkRoomPrefix         = "call-"
)

var (
	ErrDisabled         = errors.New("calls are not configured")
	ErrRoomNotFound     = errors.New("room not found")
	ErrCallFull         = errors.New("The call is full (4)")
	ErrQuietUnconfirmed = errors.New("I can't tell whether your listening device at home is quiet.")
	ErrNotInCall        = errors.New("not in this call")
	ErrShareBusy        = errors.New("someone else is already showing")
)

// ShareBusyError names the person currently showing a window or screen.
type ShareBusyError struct {
	PresenterName string
}

func (e *ShareBusyError) Error() string {
	name := strings.TrimSpace(e.PresenterName)
	if name == "" {
		name = "Someone"
	}
	return name + " is showing"
}

// Is allows errors.Is(err, ErrShareBusy).
func (e *ShareBusyError) Is(target error) bool { return target == ErrShareBusy }

// CallParticipant is the public wire view of a person in a channel call.
type CallParticipant struct {
	UserID          string `json:"userId"`
	DisplayName     string `json:"displayName"`
	AvatarURL       string `json:"avatarUrl,omitempty"`
	QuietConfigured bool   `json:"quietConfigured,omitempty"`
	QuietOK         bool   `json:"quietOk,omitempty"`
	QuietWarning    bool   `json:"quietWarning,omitempty"`
	Sharing         bool   `json:"sharing,omitempty"`
}

// CallState is the channel call snapshot returned by REST and pushed via WebSocket.
type CallState struct {
	RoomID          string            `json:"roomId"`
	Active          bool              `json:"active"`
	Participants    []CallParticipant `json:"participants"`
	PresenterUserID string            `json:"presenterUserId,omitempty"`
	StartedAt       string            `json:"startedAt,omitempty"`
	EndsAt          string            `json:"endsAt,omitempty"`
	WarnEnding      bool              `json:"warnEnding,omitempty"`
	MaxParticipants int               `json:"maxParticipants"`
}

// JoinResult is returned by POST /api/rooms/{id}/call/join.
type JoinResult struct {
	Token      string    `json:"token"`
	RoomName   string    `json:"roomName"`
	TicketID   string    `json:"ticketId"`
	ICEServers []string  `json:"iceServers"`
	State      CallState `json:"state"`
}

// Broadcaster pushes live call state and eviction notices to connected humans.
type Broadcaster interface {
	BroadcastCallState(roomID string, state CallState)
	SendCallKicked(userID, roomID, reason, message, ticketID string)
}

// AccessStore is the minimal store interface needed by Manager.
type AccessStore interface {
	UserCanAccessRoom(ctx context.Context, roomID, userID string) (bool, error)
	GetUserByID(ctx context.Context, id string) (store.User, error)
}

// ProxyCloser disconnects active proxied /call/rtc WebSockets on leave/kick/replace.
type ProxyCloser interface {
	CloseUser(roomID, userID, onlyTicketID string, code int, reason string)
	CloseRoom(roomID string, code int, reason string)
}

type callMember struct {
	userID      string
	displayName string
	avatarURL   string
	jti         string
	clientID    string
	joinedAt    time.Time
	graceUntil  time.Time
	joinAnyway  bool
}

type roomCall struct {
	roomID          string
	lkRoom          string
	startedAt       time.Time
	endsAt          time.Time
	warnEnding      bool
	presenterUserID string
	members         map[string]*callMember
	lastDigest      string
}

// ManagerConfig configures the channel call manager.
type ManagerConfig struct {
	URL          string
	Key          string
	Secret       string
	MaxDuration  time.Duration
	WarnBefore   time.Duration
	PollInterval time.Duration
	TicketTTL    time.Duration
	Now          func() time.Time
}

// Manager coordinates active channel calls, LiveKit control RPCs, single-device
// enforcement, single-presenter screen share, 2-hour limits, and quiet-device gating.
type Manager struct {
	lk           *LiveKitClient
	store        AccessStore
	broadcaster  Broadcaster
	quiet        *QuietCoordinator
	proxy        ProxyCloser
	apiKey       string
	apiSecret    string
	maxDuration  time.Duration
	warnBefore   time.Duration
	pollInterval time.Duration
	ticketTTL    time.Duration
	nowFn        func() time.Time

	mu            sync.Mutex
	calls         map[string]*roomCall  // roomID -> active call
	roomLocks     map[string]*sync.Mutex // per-channel serialization for call-server RPCs
	inFlightJoins map[string]int        // userID -> active Join() calls in progress
	synced        bool                  // true after at least one full ListRooms + ListParticipants round succeeded
	stopCh        chan struct{}
	stopped       sync.Once
	wg            sync.WaitGroup
}

// EntryDecision is the authorization verdict for a /call/rtc* request.
type EntryDecision int

const (
	EntryDeny EntryDecision = iota
	EntryAllow
	EntryNotReady
)

// LKRoomName maps a Chattermax channel UUID to its LiveKit room name.
func LKRoomName(roomID string) string { return lkRoomPrefix + roomID }

// RoomIDFromLKRoom extracts the Chattermax channel UUID from a LiveKit room name.
func RoomIDFromLKRoom(name string) (string, bool) {
	if !strings.HasPrefix(name, lkRoomPrefix) {
		return "", false
	}
	id := strings.TrimPrefix(name, lkRoomPrefix)
	if !store.IsValidUUID(id) {
		return "", false
	}
	return id, true
}

// NewManager creates a Manager. If URL, Key, or Secret is empty, returns nil (calls disabled).
func NewManager(cfg ManagerConfig, st AccessStore, b Broadcaster, q *QuietCoordinator) *Manager {
	url := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	key := strings.TrimSpace(cfg.Key)
	secret := strings.TrimSpace(cfg.Secret)
	if url == "" || key == "" || secret == "" {
		return nil
	}
	m := &Manager{
		lk:           NewLiveKitClient(url, key, secret),
		store:        st,
		broadcaster:  b,
		quiet:        q,
		apiKey:       key,
		apiSecret:    secret,
		maxDuration:  cfg.MaxDuration,
		warnBefore:   cfg.WarnBefore,
		pollInterval: cfg.PollInterval,
		ticketTTL:    cfg.TicketTTL,
		nowFn:         cfg.Now,
		calls:         make(map[string]*roomCall),
		roomLocks:     make(map[string]*sync.Mutex),
		inFlightJoins: make(map[string]int),
		stopCh:        make(chan struct{}),
	}
	if m.maxDuration <= 0 {
		m.maxDuration = DefaultMaxDuration
	}
	if m.warnBefore <= 0 {
		m.warnBefore = DefaultWarnBefore
	}
	if m.warnBefore > m.maxDuration {
		m.warnBefore = m.maxDuration / 2
	}
	if m.pollInterval <= 0 {
		m.pollInterval = DefaultPollInterval
	}
	if m.ticketTTL <= 0 {
		m.ticketTTL = DefaultTicketTTL
	}
	if m.nowFn == nil {
		m.nowFn = time.Now
	}
	m.lk.Now = m.nowFn
	if q != nil {
		q.SetOnStateChange(m.onQuietStateChanged)
		q.SetReadyChecker(m.Synced)
		q.SetBusyChecker(m.IsUserBusy)
	}
	return m
}

// lockRoom serializes LiveKit room RPCs (CreateRoom, RemoveParticipant, DeleteRoom)
// for a single channel so a slow Leave/DeleteRoom cannot race with a fresh Join.
// Never hold m.mu while calling lockRoom.
func (m *Manager) lockRoom(roomID string) func() {
	m.mu.Lock()
	rmu, ok := m.roomLocks[roomID]
	if !ok {
		rmu = &sync.Mutex{}
		m.roomLocks[roomID] = rmu
	}
	m.mu.Unlock()
	rmu.Lock()
	return rmu.Unlock
}

// Synced reports whether at least one full PollOnce round (ListRooms + ListParticipants
// for every active call) has completed cleanly since startup.
func (m *Manager) Synced() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	ok := m.synced
	m.mu.Unlock()
	return ok
}

// IsUserBusy reports whether userID is currently in any active call or mid-Join.
func (m *Manager) IsUserBusy(userID string) bool {
	if m == nil || userID == "" {
		return false
	}
	m.mu.Lock()
	busy := m.isUserBusyLocked(userID)
	m.mu.Unlock()
	return busy
}

func (m *Manager) isUserBusyLocked(userID string) bool {
	if m.inFlightJoins[userID] > 0 {
		return true
	}
	return m.userInAnyCallLocked(userID)
}

// SetProxy wires the /call/rtc proxy so evictions immediately drop open WebSockets.
func (m *Manager) SetProxy(p ProxyCloser) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.proxy = p
	m.mu.Unlock()
}

// LiveKitClient returns the underlying RoomService client (internal/proxy use).
func (m *Manager) LiveKitURL() string {
	if m == nil {
		return ""
	}
	return m.lk.BaseURL
}

// Start launches the 2-second poll & chat-restart recovery loop.
func (m *Manager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		// Immediate recovery pass on startup so a restarted chat rediscovers live calls.
		m.PollOnce(ctx)
		ticker := time.NewTicker(m.pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.stopCh:
				return
			case <-ticker.C:
				m.PollOnce(ctx)
			}
		}
	}()
}

// Stop stops the background poll loop cleanly.
func (m *Manager) Stop() {
	if m == nil {
		return
	}
	m.stopped.Do(func() {
		close(m.stopCh)
	})
	m.wg.Wait()
}

// State returns the current CallState snapshot for roomID.
func (m *Manager) State(roomID string) CallState {
	if m == nil {
		return CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.calls[roomID]
	if !ok {
		return CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
	}
	return m.snapshotLocked(c)
}

// ActiveStates returns active CallState snapshots for any roomID in roomIDs.
func (m *Manager) ActiveStates(roomIDs []string) []CallState {
	if m == nil || len(roomIDs) == 0 {
		return []CallState{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]CallState, 0)
	for _, rid := range roomIDs {
		if c, ok := m.calls[rid]; ok && len(c.members) > 0 {
			out = append(out, m.snapshotLocked(c))
		}
	}
	return out
}

func (m *Manager) snapshotLocked(c *roomCall) CallState {
	now := m.nowFn()
	list := make([]CallParticipant, 0, len(c.members))
	for _, mem := range c.members {
		cfg, isQuiet, warn := false, false, false
		if m.quiet != nil {
			cfg, isQuiet, warn = m.quiet.Status(mem.userID)
		}
		list = append(list, CallParticipant{
			UserID:          mem.userID,
			DisplayName:     mem.displayName,
			AvatarURL:       mem.avatarURL,
			QuietConfigured: cfg,
			QuietOK:         isQuiet,
			QuietWarning:    warn,
			Sharing:         c.presenterUserID == mem.userID,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].DisplayName != list[j].DisplayName {
			return list[i].DisplayName < list[j].DisplayName
		}
		return list[i].UserID < list[j].UserID
	})
	warnEnding := !c.endsAt.IsZero() && !now.Add(m.warnBefore).Before(c.endsAt)
	c.warnEnding = warnEnding
	st := CallState{
		RoomID:          c.roomID,
		Active:          len(list) > 0,
		Participants:    list,
		PresenterUserID: c.presenterUserID,
		WarnEnding:      warnEnding,
		MaxParticipants: MaxCallParticipants,
	}
	if !c.startedAt.IsZero() {
		st.StartedAt = c.startedAt.UTC().Format(time.RFC3339)
	}
	if !c.endsAt.IsZero() {
		st.EndsAt = c.endsAt.UTC().Format(time.RFC3339)
	}
	return st
}

func stateDigest(st CallState) string {
	b, _ := json.Marshal(st)
	return string(b)
}

func (m *Manager) broadcastState(st CallState) {
	if m.broadcaster != nil {
		m.broadcaster.BroadcastCallState(st.RoomID, st)
	}
}

func (m *Manager) userInAnyCallLocked(userID string) bool {
	for _, c := range m.calls {
		if _, ok := c.members[userID]; ok {
			return true
		}
	}
	return false
}

// Join admits a signed-in human member into roomID's call, enforcing capacity,
// quiet-device gating, single-device replacement, and broadcasting state BEFORE
// issuing the ticket.
func (m *Manager) Join(ctx context.Context, user store.User, roomID, clientID string, joinAnyway bool) (JoinResult, error) {
	if m == nil {
		return JoinResult{}, ErrDisabled
	}
	if !store.IsValidUUID(roomID) {
		return JoinResult{}, ErrRoomNotFound
	}
	ok, err := m.store.UserCanAccessRoom(ctx, roomID, user.ID)
	if err != nil {
		return JoinResult{}, err
	}
	if !ok {
		return JoinResult{}, ErrRoomNotFound
	}

	// Capacity check before waiting on quiet device.
	m.mu.Lock()
	if c, exists := m.calls[roomID]; exists {
		if _, already := c.members[user.ID]; !already && len(c.members) >= MaxCallParticipants {
			m.mu.Unlock()
			return JoinResult{}, ErrCallFull
		}
	}
	m.mu.Unlock()

	// Track in-flight join so the quiet-device coordinator never flips to "free"
	// mid-join, and on ANY error exit from Join() release the wish if not in a call.
	m.mu.Lock()
	m.inFlightJoins[user.ID]++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.inFlightJoins[user.ID] > 1 {
			m.inFlightJoins[user.ID]--
		} else {
			delete(m.inFlightJoins, user.ID)
		}
		busy := m.isUserBusyLocked(user.ID)
		m.mu.Unlock()
		if !busy && m.quiet != nil {
			m.quiet.ScheduleFree(user.ID)
		}
	}()

	// Quiet-device check (when CALL_QUIET_KEYS includes this user).
	if m.quiet != nil && m.quiet.HasUser(user.ID) {
		if !joinAnyway {
			confirmed := m.quiet.WaitQuiet(ctx, user.ID)
			if !confirmed {
				return JoinResult{}, ErrQuietUnconfirmed
			}
		} else {
			// Still request quiet in case the helper is reachable, but do not block join.
			m.quiet.RequestQuiet(user.ID)
		}
	}

	// Re-check room access after any wait.
	ok, err = m.store.UserCanAccessRoom(ctx, roomID, user.ID)
	if err != nil {
		return JoinResult{}, err
	}
	if !ok {
		return JoinResult{}, ErrRoomNotFound
	}

	// Enforce one person, one device: evict any existing call device for user.ID
	// in OTHER channels first (serialized per other channel), then serialize target
	// room operations under lockRoom(roomID).
	m.mu.Lock()
	var otherRoomIDs []string
	for otherRoomID, otherCall := range m.calls {
		if otherRoomID == roomID {
			continue
		}
		if _, present := otherCall.members[user.ID]; present {
			otherRoomIDs = append(otherRoomIDs, otherRoomID)
		}
	}
	m.mu.Unlock()

	for _, otherRoomID := range otherRoomIDs {
		unlockOther := m.lockRoom(otherRoomID)
		var oldLKRoom, oldJTI string
		var newState *CallState
		var proxy ProxyCloser
		m.mu.Lock()
		proxy = m.proxy
		if otherCall, ok := m.calls[otherRoomID]; ok {
			if oldMem, present := otherCall.members[user.ID]; present {
				oldLKRoom = otherCall.lkRoom
				oldJTI = oldMem.jti
				delete(otherCall.members, user.ID)
				if otherCall.presenterUserID == user.ID {
					otherCall.presenterUserID = ""
				}
				if len(otherCall.members) == 0 {
					delete(m.calls, otherRoomID)
					emptySt := CallState{RoomID: otherRoomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
					newState = &emptySt
				} else {
					st := m.snapshotLocked(otherCall)
					otherCall.lastDigest = stateDigest(st)
					newState = &st
				}
			}
		}
		m.mu.Unlock()
		if oldLKRoom != "" {
			if proxy != nil {
				proxy.CloseUser(otherRoomID, user.ID, oldJTI, 4001, "Ended because you joined on another device.")
			}
			if m.broadcaster != nil {
				m.broadcaster.SendCallKicked(user.ID, otherRoomID, "replaced", "Ended because you joined on another device.", oldJTI)
			}
			if err := m.lk.RemoveParticipant(ctx, oldLKRoom, user.ID); err != nil && !IsNotFound(err) {
				log.Printf("call: remove replaced participant %s in %s: %v", user.ID, oldLKRoom, err)
			}
			if newState != nil && !newState.Active {
				_ = m.lk.DeleteRoom(ctx, oldLKRoom)
			}
		}
		unlockOther()
		if newState != nil {
			m.broadcastState(*newState)
		}
	}

	unlockRoom := m.lockRoom(roomID)
	var sameOldJTI string
	var proxy ProxyCloser
	m.mu.Lock()
	proxy = m.proxy
	if c, exists := m.calls[roomID]; exists {
		if oldMem, already := c.members[user.ID]; already {
			sameOldJTI = oldMem.jti
		} else if len(c.members) >= MaxCallParticipants {
			m.mu.Unlock()
			unlockRoom()
			return JoinResult{}, ErrCallFull
		}
	}
	m.mu.Unlock()

	lkRoom := LKRoomName(roomID)
	if sameOldJTI != "" {
		if proxy != nil {
			proxy.CloseUser(roomID, user.ID, sameOldJTI, 4001, "Ended because you joined on another device.")
		}
		if m.broadcaster != nil {
			m.broadcaster.SendCallKicked(user.ID, roomID, "replaced", "Ended because you joined on another device.", sameOldJTI)
		}
		if err := m.lk.RemoveParticipant(ctx, lkRoom, user.ID); err != nil && !IsNotFound(err) {
			log.Printf("call: remove replaced participant %s in %s: %v", user.ID, lkRoom, err)
		}
	}

	if _, err := m.lk.CreateRoom(ctx, lkRoom, MaxCallParticipants); err != nil {
		unlockRoom()
		return JoinResult{}, fmt.Errorf("create call room: %w", err)
	}

	now := m.nowFn()
	jti := RandomID(16)
	displayName := strings.TrimSpace(user.DisplayName)
	if displayName == "" {
		displayName = "Member"
	}

	m.mu.Lock()
	c, exists := m.calls[roomID]
	if !exists {
		c = &roomCall{
			roomID:    roomID,
			lkRoom:    lkRoom,
			startedAt: now,
			endsAt:    now.Add(m.maxDuration),
			members:   make(map[string]*callMember),
		}
		m.calls[roomID] = c
	} else {
		if _, already := c.members[user.ID]; !already && len(c.members) >= MaxCallParticipants {
			m.mu.Unlock()
			unlockRoom()
			return JoinResult{}, ErrCallFull
		}
	}
	c.members[user.ID] = &callMember{
		userID:      user.ID,
		displayName: displayName,
		avatarURL:   user.AvatarURL,
		jti:         jti,
		clientID:    strings.TrimSpace(clientID),
		joinedAt:    now,
		graceUntil:  now.Add(joinConnectGrace),
		joinAnyway:  joinAnyway,
	}
	st := m.snapshotLocked(c)
	c.lastDigest = stateDigest(st)
	m.mu.Unlock()
	unlockRoom()

	// Broadcast state BEFORE returning the ticket so everyone already in the call
	// sees "<Name>'s listening device at home may be on" BEFORE their microphone can open.
	m.broadcastState(st)

	tok, err := ParticipantToken(m.apiKey, m.apiSecret, lkRoom, user.ID, displayName, jti, m.ticketTTL, now)
	if err != nil {
		// Roll back member on ticket failure so Join never leaves a ghost member or stuck quiet wish.
		m.mu.Lock()
		if cur, ok := m.calls[roomID]; ok {
			if mem, present := cur.members[user.ID]; present && mem.jti == jti {
				delete(cur.members, user.ID)
				if len(cur.members) == 0 {
					delete(m.calls, roomID)
				}
			}
		}
		m.mu.Unlock()
		return JoinResult{}, err
	}
	return JoinResult{
		Token:      tok,
		RoomName:   lkRoom,
		TicketID:   jti,
		ICEServers: []string{},
		State:      st,
	}, nil
}

// Leave removes userID from roomID's call. If ticketID is non-empty and does not
// match the user's current active ticket (e.g. a replaced device cleaning up),
// the call is a safe no-op so the old device never evicts the new one.
func (m *Manager) Leave(ctx context.Context, userID, roomID, ticketID string) (CallState, error) {
	if m == nil {
		return CallState{}, ErrDisabled
	}
	if !store.IsValidUUID(roomID) {
		return CallState{}, ErrRoomNotFound
	}
	unlockRoom := m.lockRoom(roomID)
	var lkRoom string
	var deleteRoom bool
	var scheduleFree bool
	var proxy ProxyCloser
	var st CallState

	m.mu.Lock()
	proxy = m.proxy
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		unlockRoom()
		return CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}, nil
	}
	mem, present := c.members[userID]
	if !present {
		st = m.snapshotLocked(c)
		m.mu.Unlock()
		unlockRoom()
		return st, nil
	}
	if ticketID != "" && mem.jti != ticketID {
		// Stale leave from a replaced device; keep the new device active.
		st = m.snapshotLocked(c)
		m.mu.Unlock()
		unlockRoom()
		return st, nil
	}
	lkRoom = c.lkRoom
	delete(c.members, userID)
	if c.presenterUserID == userID {
		c.presenterUserID = ""
	}
	if len(c.members) == 0 {
		delete(m.calls, roomID)
		deleteRoom = true
		st = CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
	} else {
		st = m.snapshotLocked(c)
		c.lastDigest = stateDigest(st)
	}
	scheduleFree = !m.isUserBusyLocked(userID)
	m.mu.Unlock()

	if proxy != nil {
		proxy.CloseUser(roomID, userID, ticketID, 1000, "left call")
	}
	if deleteRoom {
		if err := m.lk.DeleteRoom(ctx, lkRoom); err != nil && !IsNotFound(err) {
			log.Printf("call: delete empty room %s: %v", lkRoom, err)
		}
	} else {
		if err := m.lk.RemoveParticipant(ctx, lkRoom, userID); err != nil && !IsNotFound(err) {
			log.Printf("call: remove leaving participant %s: %v", userID, err)
		}
	}
	unlockRoom()
	if scheduleFree && m.quiet != nil {
		m.quiet.ScheduleFree(userID)
	}
	m.broadcastState(st)
	return st, nil
}

// StartShare grants single-presenter screen share rights to userID in roomID.
func (m *Manager) StartShare(ctx context.Context, userID, roomID string) (CallState, error) {
	if m == nil {
		return CallState{}, ErrDisabled
	}
	m.mu.Lock()
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		return CallState{}, ErrNotInCall
	}
	if _, present := c.members[userID]; !present {
		m.mu.Unlock()
		return CallState{}, ErrNotInCall
	}
	if c.presenterUserID != "" && c.presenterUserID != userID {
		pName := "Someone"
		if pm, ok := c.members[c.presenterUserID]; ok {
			pName = pm.displayName
		}
		m.mu.Unlock()
		return CallState{}, &ShareBusyError{PresenterName: pName}
	}
	c.presenterUserID = userID
	lkRoom := c.lkRoom
	m.mu.Unlock()

	err := m.lk.UpdateParticipant(ctx, lkRoom, userID, ParticipantPermission{
		CanSubscribe:      true,
		CanPublish:        true,
		CanPublishData:    false,
		CanUpdateMetadata: false,
		CanPublishSources: []string{"MICROPHONE", "CAMERA", "SCREEN_SHARE"},
	})
	if err != nil {
		m.mu.Lock()
		if cur, ok := m.calls[roomID]; ok && cur.presenterUserID == userID {
			cur.presenterUserID = ""
		}
		m.mu.Unlock()
		return CallState{}, err
	}

	m.mu.Lock()
	cur, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		return CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}, nil
	}
	st := m.snapshotLocked(cur)
	cur.lastDigest = stateDigest(st)
	m.mu.Unlock()
	m.broadcastState(st)
	return st, nil
}

// StopShare revokes screen share rights for userID in roomID.
func (m *Manager) StopShare(ctx context.Context, userID, roomID string) (CallState, error) {
	if m == nil {
		return CallState{}, ErrDisabled
	}
	m.mu.Lock()
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		return CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}, nil
	}
	lkRoom := c.lkRoom
	if c.presenterUserID == userID {
		c.presenterUserID = ""
	}
	st := m.snapshotLocked(c)
	c.lastDigest = stateDigest(st)
	m.mu.Unlock()

	if err := m.lk.UpdateParticipant(ctx, lkRoom, userID, ParticipantPermission{
		CanSubscribe:      true,
		CanPublish:        true,
		CanPublishData:    false,
		CanUpdateMetadata: false,
		CanPublishSources: []string{"MICROPHONE", "CAMERA"},
	}); err != nil && !IsNotFound(err) {
		log.Printf("call: revoke share for %s: %v", userID, err)
	}
	m.broadcastState(st)
	return st, nil
}

// Extend resets roomID's call deadline to at most now + maxDuration (2h from now).
func (m *Manager) Extend(ctx context.Context, userID, roomID string) (CallState, error) {
	if m == nil {
		return CallState{}, ErrDisabled
	}
	now := m.nowFn()
	m.mu.Lock()
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		return CallState{}, ErrNotInCall
	}
	if _, present := c.members[userID]; !present {
		m.mu.Unlock()
		return CallState{}, ErrNotInCall
	}
	c.endsAt = now.Add(m.maxDuration)
	st := m.snapshotLocked(c)
	c.lastDigest = stateDigest(st)
	m.mu.Unlock()
	m.broadcastState(st)
	return st, nil
}

// AuthorizeEntry checks on EVERY /call/rtc* entry whether userID + ticket is
// allowed to enter roomID right now (synced after startup, active call, active member,
// matching/non-evicted ticket, AND still a member of the channel in Postgres).
func (m *Manager) AuthorizeEntry(ctx context.Context, roomID, userID, jti string, nbf int64) EntryDecision {
	if m == nil || !store.IsValidUUID(roomID) || userID == "" {
		return EntryDeny
	}
	m.mu.Lock()
	if !m.synced {
		m.mu.Unlock()
		return EntryNotReady
	}
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		return EntryDeny
	}
	mem, present := c.members[userID]
	if !present {
		m.mu.Unlock()
		return EntryDeny
	}
	// If the token carries a JTI (our minted ticket), it must match the user's current active ticket.
	// If LiveKit renewed a token without a JTI during a reconnect, ensure it was issued after this device joined.
	if jti != "" {
		if mem.jti != "" && jti != mem.jti {
			m.mu.Unlock()
			return EntryDeny
		}
	} else if !mem.joinedAt.IsZero() && nbf < mem.joinedAt.Unix()-10 {
		m.mu.Unlock()
		return EntryDeny
	}
	now := m.nowFn()
	if !c.endsAt.IsZero() && !now.Before(c.endsAt) {
		m.mu.Unlock()
		return EntryDeny
	}
	m.mu.Unlock()

	canAccess, err := m.store.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return EntryNotReady
	}
	if !canAccess {
		return EntryDeny
	}
	return EntryAllow
}

// KickUserFromRoom immediately removes userID from roomID's call (e.g. removed from a locked room).
func (m *Manager) KickUserFromRoom(ctx context.Context, userID, roomID, reason, message string) {
	if m == nil {
		return
	}
	var lkRoom string
	var deleteRoom bool
	var scheduleFree bool
	var proxy ProxyCloser
	var st CallState
	var wasInCall bool

	m.mu.Lock()
	proxy = m.proxy
	c, ok := m.calls[roomID]
	if ok {
		if _, present := c.members[userID]; present {
			wasInCall = true
			lkRoom = c.lkRoom
			delete(c.members, userID)
			if c.presenterUserID == userID {
				c.presenterUserID = ""
			}
			if len(c.members) == 0 {
				delete(m.calls, roomID)
				deleteRoom = true
				st = CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
			} else {
				st = m.snapshotLocked(c)
				c.lastDigest = stateDigest(st)
			}
			scheduleFree = !m.isUserBusyLocked(userID)
		}
	}
	m.mu.Unlock()

	if !wasInCall {
		return
	}
	if proxy != nil {
		proxy.CloseUser(roomID, userID, "", 4003, message)
	}
	if m.broadcaster != nil {
		m.broadcaster.SendCallKicked(userID, roomID, reason, message, "")
	}
	if deleteRoom {
		unlockRoom := m.lockRoom(roomID)
		m.mu.Lock()
		_, stillExists := m.calls[roomID]
		m.mu.Unlock()
		if !stillExists {
			_ = m.lk.DeleteRoom(ctx, lkRoom)
		}
		unlockRoom()
	} else {
		_ = m.lk.RemoveParticipant(ctx, lkRoom, userID)
	}
	if scheduleFree && m.quiet != nil {
		m.quiet.ScheduleFree(userID)
	}
	m.broadcastState(st)
}

// KickUserEverywhere immediately evicts userID from any active call (e.g. on sign-out).
func (m *Manager) KickUserEverywhere(ctx context.Context, userID, reason, message string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	var rooms []string
	for roomID, c := range m.calls {
		if _, ok := c.members[userID]; ok {
			rooms = append(rooms, roomID)
		}
	}
	m.mu.Unlock()
	for _, rid := range rooms {
		m.KickUserFromRoom(ctx, userID, rid, reason, message)
	}
}

// EndRoomCall ends an entire call (e.g. 2-hour timeout or channel deleted).
func (m *Manager) EndRoomCall(ctx context.Context, roomID, reason, message string) {
	if m == nil {
		return
	}
	unlockRoom := m.lockRoom(roomID)
	m.mu.Lock()
	proxy := m.proxy
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		unlockRoom()
		return
	}
	lkRoom := c.lkRoom
	var uids []string
	for uid := range c.members {
		uids = append(uids, uid)
	}
	delete(m.calls, roomID)
	var freeUIDs []string
	for _, uid := range uids {
		if !m.isUserBusyLocked(uid) {
			freeUIDs = append(freeUIDs, uid)
		}
	}
	m.mu.Unlock()

	if proxy != nil {
		proxy.CloseRoom(roomID, 4000, message)
	}
	for _, uid := range uids {
		if m.broadcaster != nil {
			m.broadcaster.SendCallKicked(uid, roomID, reason, message, "")
		}
	}
	_ = m.lk.DeleteRoom(ctx, lkRoom)
	unlockRoom()
	if m.quiet != nil {
		for _, uid := range freeUIDs {
			m.quiet.ScheduleFree(uid)
		}
	}
	m.broadcastState(CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants})
}

func (m *Manager) onQuietStateChanged(userID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	var changed []CallState
	for _, c := range m.calls {
		if _, ok := c.members[userID]; ok {
			st := m.snapshotLocked(c)
			dig := stateDigest(st)
			if dig != c.lastDigest {
				c.lastDigest = dig
				changed = append(changed, st)
			}
		}
	}
	m.mu.Unlock()
	for _, st := range changed {
		m.broadcastState(st)
	}
}

// PollOnce reconciles local call state against LiveKit, rediscovers running
// calls after a chat restart, checks room access and 2-hour deadlines, and
// reconciles quiet-device wishes every round.
func (m *Manager) PollOnce(ctx context.Context) {
	if m == nil {
		return
	}
	now := m.nowFn()

	// 1. Rediscover any running call-<roomID> rooms on LiveKit (chat restart recovery).
	lkRooms, listErr := m.lk.ListRooms(ctx)
	if listErr == nil {
		for _, lr := range lkRooms {
			rid, ok := RoomIDFromLKRoom(lr.Name)
			if !ok || lr.NumParticipants == 0 {
				continue
			}
			m.mu.Lock()
			_, exists := m.calls[rid]
			if !exists {
				started := time.Unix(int64(lr.CreationTime), 0)
				if lr.CreationTime <= 0 {
					started = now
				}
				// A call kept going past its original limit before a chat restart must never
				// end immediately on rediscovery; grant at least the warning window so the
				// "Keep going" notice appears instead.
				endsAt := started.Add(m.maxDuration)
				minEndsAt := now.Add(m.warnBefore)
				if endsAt.Before(minEndsAt) {
					endsAt = minEndsAt
				}
				m.calls[rid] = &roomCall{
					roomID:    rid,
					lkRoom:    lr.Name,
					startedAt: started,
					endsAt:    endsAt,
					members:   make(map[string]*callMember),
				}
			}
			m.mu.Unlock()
		}
	}

	// Snapshot active room IDs to inspect without holding lock across network calls.
	m.mu.Lock()
	roomIDs := make([]string, 0, len(m.calls))
	for rid := range m.calls {
		roomIDs = append(roomIDs, rid)
	}
	m.mu.Unlock()

	allRoomsOK := listErr == nil
	for _, rid := range roomIDs {
		if !m.pollRoom(ctx, rid, now) {
			allRoomsOK = false
		}
	}

	if allRoomsOK {
		m.mu.Lock()
		m.synced = true
		m.mu.Unlock()
	}

	if m.Synced() && m.quiet != nil {
		m.quiet.Reconcile(m.IsUserBusy)
	}
}

func (m *Manager) pollRoom(ctx context.Context, roomID string, now time.Time) bool {
	m.mu.Lock()
	c, ok := m.calls[roomID]
	if !ok {
		m.mu.Unlock()
		return true
	}
	lkRoom := c.lkRoom
	endsAt := c.endsAt
	m.mu.Unlock()

	if !endsAt.IsZero() && !now.Before(endsAt) {
		m.EndRoomCall(ctx, roomID, "timeout", "The call ended after two hours.")
		return true
	}

	parts, err := m.lk.ListParticipants(ctx, lkRoom)
	if err != nil {
		if IsNotFound(err) {
			// LiveKit room is gone (e.g. call server restarted or empty_timeout elapsed).
			m.mu.Lock()
			cur, exists := m.calls[roomID]
			if !exists {
				m.mu.Unlock()
				return true
			}
			// Keep members still inside their initial connect grace window; drop everyone else.
			var dropped []string
			for uid, mem := range cur.members {
				if now.After(mem.graceUntil) {
					delete(cur.members, uid)
					if cur.presenterUserID == uid {
						cur.presenterUserID = ""
					}
					dropped = append(dropped, uid)
				}
			}
			var st CallState
			var emit bool
			if len(cur.members) == 0 {
				delete(m.calls, roomID)
				st = CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
				emit = true
			} else if len(dropped) > 0 {
				st = m.snapshotLocked(cur)
				cur.lastDigest = stateDigest(st)
				emit = true
			}
			var freeUIDs []string
			for _, uid := range dropped {
				if !m.isUserBusyLocked(uid) {
					freeUIDs = append(freeUIDs, uid)
				}
			}
			m.mu.Unlock()
			if m.quiet != nil {
				for _, uid := range freeUIDs {
					m.quiet.ScheduleFree(uid)
				}
			}
			if emit {
				m.broadcastState(st)
			}
			return true
		}
		return false
	}

	lkByID := make(map[string]LKParticipant, len(parts))
	lkPresenter := ""
	for _, p := range parts {
		lkByID[p.Identity] = p
		for _, tr := range p.Tracks {
			if IsScreenShareSource(tr.Source) && !tr.Muted {
				lkPresenter = p.Identity
			}
		}
	}

	// Check room access for every participant present on LiveKit or in local memory.
	m.mu.Lock()
	cur, exists := m.calls[roomID]
	if !exists {
		m.mu.Unlock()
		return true
	}
	checkUIDs := make(map[string]bool, len(cur.members)+len(lkByID))
	for uid := range cur.members {
		checkUIDs[uid] = true
	}
	for uid := range lkByID {
		checkUIDs[uid] = true
	}
	m.mu.Unlock()

	revoked := make(map[string]bool)
	fetchedUsers := make(map[string]store.User)
	for uid := range checkUIDs {
		canAccess, aerr := m.store.UserCanAccessRoom(ctx, roomID, uid)
		if aerr == nil && !canAccess {
			revoked[uid] = true
			continue
		}
		if _, inLK := lkByID[uid]; inLK {
			if u, uerr := m.store.GetUserByID(ctx, uid); uerr == nil {
				fetchedUsers[uid] = u
			}
		}
	}

	for uid := range revoked {
		m.KickUserFromRoom(ctx, uid, roomID, "access_revoked", "You are no longer in this channel.")
		// Also kick on LiveKit in case user was recovered from LiveKit before being in local map.
		_ = m.lk.RemoveParticipant(ctx, lkRoom, uid)
	}

	var deleteRoom bool
	var freeUIDs []string
	var st CallState
	var shouldBroadcast bool

	m.mu.Lock()
	cur, exists = m.calls[roomID]
	if !exists {
		m.mu.Unlock()
		return true
	}

	// Adopt any LiveKit participant not yet in local map (chat restart recovery),
	// and clear initial connect grace only when LiveKit reports a join at or after
	// this member's own join time (ignoring snapshots of an evicted older device).
	for uid, lp := range lkByID {
		if revoked[uid] {
			continue
		}
		if mem, present := cur.members[uid]; present {
			if lp.JoinedAt == 0 || int64(lp.JoinedAt) >= mem.joinedAt.Unix() {
				mem.graceUntil = time.Time{}
			}
			continue
		}
		{
			name := lp.Name
			avatar := ""
			if u, ok := fetchedUsers[uid]; ok {
				if strings.TrimSpace(u.DisplayName) != "" {
					name = u.DisplayName
				}
				avatar = u.AvatarURL
			}
			if strings.TrimSpace(name) == "" {
				name = "Member"
			}
			joinedAt := now
			if lp.JoinedAt > 0 {
				joinedAt = time.Unix(int64(lp.JoinedAt), 0)
			}
			cur.members[uid] = &callMember{
				userID:      uid,
				displayName: name,
				avatarURL:   avatar,
				joinedAt:    joinedAt,
				graceUntil:  joinedAt,
			}
			if m.quiet != nil && m.quiet.HasUser(uid) {
				m.quiet.RequestQuiet(uid)
			}
		}
	}

	// Drop members who left LiveKit (and are past initial connect grace).
	var gone []string
	for uid, mem := range cur.members {
		if _, inLK := lkByID[uid]; !inLK && now.After(mem.graceUntil) {
			delete(cur.members, uid)
			if cur.presenterUserID == uid {
				cur.presenterUserID = ""
			}
			gone = append(gone, uid)
		}
	}

	// If recovered after restart and LiveKit already has an active screen share track, adopt presenter.
	if cur.presenterUserID == "" && lkPresenter != "" {
		if _, ok := cur.members[lkPresenter]; ok {
			cur.presenterUserID = lkPresenter
		}
	}
	if cur.presenterUserID != "" {
		if _, ok := cur.members[cur.presenterUserID]; !ok {
			cur.presenterUserID = ""
		}
	}

	if len(cur.members) == 0 {
		delete(m.calls, roomID)
		deleteRoom = true
		st = CallState{RoomID: roomID, Participants: []CallParticipant{}, MaxParticipants: MaxCallParticipants}
		shouldBroadcast = true
	} else {
		st = m.snapshotLocked(cur)
		dig := stateDigest(st)
		if dig != cur.lastDigest {
			cur.lastDigest = dig
			shouldBroadcast = true
		}
	}
	for _, uid := range gone {
		if !m.isUserBusyLocked(uid) {
			freeUIDs = append(freeUIDs, uid)
		}
	}
	m.mu.Unlock()

	if deleteRoom {
		unlockRoom := m.lockRoom(roomID)
		m.mu.Lock()
		_, stillExists := m.calls[roomID]
		m.mu.Unlock()
		if !stillExists {
			_ = m.lk.DeleteRoom(ctx, lkRoom)
		}
		unlockRoom()
	}
	if m.quiet != nil {
		for _, uid := range freeUIDs {
			m.quiet.ScheduleFree(uid)
		}
	}
	if shouldBroadcast {
		m.broadcastState(st)
	}
	return true
}
