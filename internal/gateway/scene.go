package gateway

import (
	"context"
	"errors"
	"sort"
	"time"
)

const defaultSeatGrace = 15 * time.Second

var (
	// ErrChairHumanOnly is returned when an agent attempts to sit in a chair.
	ErrChairHumanOnly = errors.New("only a person can sit in a chair")
	// ErrChairTaken is returned when another person already holds the chair.
	ErrChairTaken = errors.New("that chair is already taken")
)

// ChairSeat is the wire representation of one occupied chair in a channel scene.
type ChairSeat struct {
	Chair  string `json:"chair"`
	UserID string `json:"userId"`
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
	State  string `json:"state"` // "sitting" | "reconnecting"
	Away   bool   `json:"away,omitempty"`
	SatAt  string `json:"satAt"`
}

// ScenePerson is one real connected participant in a channel scene.
type ScenePerson struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"` // "human" | "persona"
	Avatar string `json:"avatar,omitempty"`
	Chair  string `json:"chair,omitempty"`
	State  string `json:"state,omitempty"` // "sitting" | "reconnecting" | ""
	Away   bool   `json:"away,omitempty"`
	Paused bool   `json:"paused,omitempty"`
	Status string `json:"status,omitempty"`
}

type chairRecord struct {
	chair      string
	userID     string
	name       string
	avatar     string
	satAt      time.Time
	graceUntil time.Time // non-zero only while connection broke and waiting up to 15 s
	graceTimer *time.Timer
}

type sceneStateFrame struct {
	Type    string        `json:"type"` // "scene.state"
	Channel string        `json:"channel"`
	Chairs  []ChairSeat   `json:"chairs"`
	Here    []ScenePerson `json:"here"`
}

type sceneUpdatedFrame struct {
	Type     string `json:"type"` // "scene.updated"
	Channel  string `json:"channel"`
	HasScene bool   `json:"hasScene"`
}

type sceneTableUpdatedFrame struct {
	Type    string `json:"type"` // "scene.table.updated"
	Channel string `json:"channel"`
	Table   string `json:"table"`
}

// SetSeatGrace overrides the broken-connection chair grace period (for tests).
func (h *Hub) SetSeatGrace(d time.Duration) {
	h.mu.Lock()
	h.seatGrace = d
	h.mu.Unlock()
}

func (h *Hub) seatGraceDurationLocked() time.Duration {
	if h.seatGrace > 0 {
		return h.seatGrace
	}
	return defaultSeatGrace
}

// SetRoomAccessChecker installs a live DB membership checker used to evict
// users or personas who lose channel access immediately with zero grace.
// Transient DB errors (err != nil) do not trigger eviction.
func (h *Hub) SetRoomAccessChecker(fn func(ctx context.Context, roomID string, who Participant) (bool, error)) {
	h.mu.Lock()
	h.roomAccess = fn
	h.mu.Unlock()
}

func (h *Hub) checkAccess(ctx context.Context, roomID string, who Participant) (bool, error) {
	h.mu.RLock()
	fn := h.roomAccess
	h.mu.RUnlock()
	if fn == nil {
		return true, nil
	}
	return fn(ctx, roomID, who)
}

// SetRoomPeopleOnlyChecker installs a live DB check for whether a room is
// people-only. People-only rooms exclude all agents from scene presence.
func (h *Hub) SetRoomPeopleOnlyChecker(fn func(ctx context.Context, roomID string) (bool, error)) {
	h.mu.Lock()
	h.roomPeopleOnly = fn
	h.mu.Unlock()
}

func (h *Hub) setRoomPeopleOnly(roomID string, peopleOnly bool) {
	if roomID == "" {
		return
	}
	h.mu.Lock()
	if peopleOnly {
		h.peopleOnly[roomID] = true
	} else {
		delete(h.peopleOnly, roomID)
	}
	h.mu.Unlock()
}

func (h *Hub) refreshRoomPeopleOnly(ctx context.Context, roomID string) {
	if roomID == "" {
		return
	}
	h.mu.RLock()
	fn := h.roomPeopleOnly
	h.mu.RUnlock()
	if fn == nil {
		return
	}
	po, err := fn(ctx, roomID)
	if err != nil {
		return
	}
	h.setRoomPeopleOnly(roomID, po)
}

func (h *Hub) hasSubscribedHumanLocked(roomID, userID string) bool {
	for c := range h.subs[roomID] {
		if c.who.Kind == "human" && c.who.ID == userID {
			return true
		}
	}
	return false
}

// StripAwayForPersonas returns shallow copies of chairs and here with Away
// cleared so agent recipients never receive human tab-away presence state.
func StripAwayForPersonas(chairs []ChairSeat, here []ScenePerson) ([]ChairSeat, []ScenePerson) {
	pChairs := make([]ChairSeat, len(chairs))
	for i, c := range chairs {
		c.Away = false
		pChairs[i] = c
	}
	pHere := make([]ScenePerson, len(here))
	for i, p := range here {
		p.Away = false
		pHere[i] = p
	}
	return pChairs, pHere
}

func (h *Hub) isUserAwayLocked(roomID, userID string) bool {
	subs := h.subs[roomID]
	hasAny := false
	for c := range subs {
		if c.who.Kind == "human" && c.who.ID == userID {
			hasAny = true
			if c.hasFocus {
				if c.focusRoom == roomID && (c.away == nil || !c.away[roomID]) {
					return false
				}
			} else if c.away == nil || !c.away[roomID] {
				return false
			}
		}
	}
	return hasAny
}

func (h *Hub) clearGraceTimerLocked(rec *chairRecord) {
	if rec.graceTimer != nil {
		rec.graceTimer.Stop()
		rec.graceTimer = nil
	}
	rec.graceUntil = time.Time{}
}

func (h *Hub) snapshotScenePresenceLocked(roomID string) ([]ChairSeat, []ScenePerson) {
	now := h.now()
	roomChairs := h.chairs[roomID]
	chairs := make([]ChairSeat, 0, len(roomChairs))
	userChair := make(map[string]ChairSeat)

	for cname, rec := range roomChairs {
		if !rec.graceUntil.IsZero() && !now.Before(rec.graceUntil) {
			h.clearGraceTimerLocked(rec)
			delete(roomChairs, cname)
			continue
		}
		state := "sitting"
		away := false
		if !rec.graceUntil.IsZero() {
			state = "reconnecting"
		} else {
			away = h.isUserAwayLocked(roomID, rec.userID)
		}
		cs := ChairSeat{
			Chair:  rec.chair,
			UserID: rec.userID,
			Name:   rec.name,
			Avatar: rec.avatar,
			State:  state,
			Away:   away,
			SatAt:  rec.satAt.UTC().Format(time.RFC3339),
		}
		chairs = append(chairs, cs)
		userChair[rec.userID] = cs
	}
	if len(roomChairs) == 0 {
		delete(h.chairs, roomID)
	}
	sort.Slice(chairs, func(i, j int) bool { return chairs[i].Chair < chairs[j].Chair })

	peopleOnly := h.peopleOnly[roomID]
	seen := make(map[string]bool)
	here := make([]ScenePerson, 0, len(h.subs[roomID])+len(chairs))
	for c := range h.subs[roomID] {
		if seen[c.who.ID] {
			continue
		}
		// Paused agents do not show as present in the room scene, and
		// people-only rooms exclude all agents from scene presence.
		if c.who.Kind == "persona" && (c.who.Paused || peopleOnly) {
			continue
		}
		seen[c.who.ID] = true
		sp := ScenePerson{
			ID:     c.who.ID,
			Name:   c.who.Name,
			Kind:   c.who.Kind,
			Avatar: c.who.Avatar,
			Paused: c.who.Paused,
		}
		if c.who.Kind == "human" {
			sp.Away = h.isUserAwayLocked(roomID, c.who.ID)
			if cs, ok := userChair[c.who.ID]; ok {
				sp.Chair = cs.Chair
				sp.State = cs.State
			}
		} else if c.who.Kind == "persona" {
			st, _, _ := h.personaStatusLocked(c.who.ID, roomID, now)
			sp.Status = st
		}
		here = append(here, sp)
	}
	// Include reconnecting sitters who are still inside their 15 s grace window.
	for _, cs := range chairs {
		if seen[cs.UserID] {
			continue
		}
		seen[cs.UserID] = true
		here = append(here, ScenePerson{
			ID:     cs.UserID,
			Name:   cs.Name,
			Kind:   "human",
			Avatar: cs.Avatar,
			Chair:  cs.Chair,
			State:  cs.State,
		})
	}
	sort.Slice(here, func(i, j int) bool {
		if here[i].Kind != here[j].Kind {
			return here[i].Kind < here[j].Kind // human before persona
		}
		if here[i].Name != here[j].Name {
			return here[i].Name < here[j].Name
		}
		return here[i].ID < here[j].ID
	})
	return chairs, here
}

// RoomScenePresence returns the current in-memory chairs and live connected participants
// for roomID after evicting any subscribers who have lost channel access.
func (h *Hub) RoomScenePresence(ctx context.Context, roomID string) ([]ChairSeat, []ScenePerson) {
	h.refreshRoomPeopleOnly(ctx, roomID)
	h.EvictUnauthorizedInRoom(ctx, roomID)
	h.mu.Lock()
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	return chairs, here
}

// SitChair seats a human user in chairName atomically under Hub.mu.
// Moving from another chair in the same room frees the old chair atomically.
// Two concurrent taps on the same chair: one succeeds, the other gets ErrChairTaken.
// Without an actively subscribed page of who in roomID, the seat starts in the
// 15 s reconnecting grace window, and only a real subscription clears grace.
func (h *Hub) SitChair(ctx context.Context, roomID, chairName string, who Participant) ([]ChairSeat, []ScenePerson, error) {
	if who.Kind != "human" || who.ID == "" {
		return nil, nil, ErrChairHumanOnly
	}
	h.EvictUnauthorizedInRoom(ctx, roomID)

	h.mu.Lock()
	if h.chairs[roomID] == nil {
		h.chairs[roomID] = make(map[string]*chairRecord)
	}
	roomChairs := h.chairs[roomID]
	now := h.now()
	subscribed := h.hasSubscribedHumanLocked(roomID, who.ID)

	if existing, ok := roomChairs[chairName]; ok {
		if !existing.graceUntil.IsZero() && !now.Before(existing.graceUntil) {
			h.clearGraceTimerLocked(existing)
			delete(roomChairs, chairName)
		} else if existing.userID != who.ID {
			h.mu.Unlock()
			return nil, nil, ErrChairTaken
		} else {
			// Same user re-sitting in their own chair: only clear grace when
			// a real subscribed page is connected; without one, keep the
			// existing grace timer running (or start grace if somehow ungraced).
			existing.name = who.Name
			existing.avatar = who.Avatar
			if subscribed {
				h.clearGraceTimerLocked(existing)
			} else if existing.graceUntil.IsZero() {
				h.startChairGraceLocked(roomID, who.ID)
			}
			chairs, here := h.snapshotScenePresenceLocked(roomID)
			h.mu.Unlock()
			h.broadcastSceneState(ctx, roomID, chairs, here)
			return chairs, here, nil
		}
	}

	// Free any other chair this user currently holds in this room.
	for cname, rec := range roomChairs {
		if rec.userID == who.ID {
			h.clearGraceTimerLocked(rec)
			delete(roomChairs, cname)
		}
	}

	roomChairs[chairName] = &chairRecord{
		chair:  chairName,
		userID: who.ID,
		name:   who.Name,
		avatar: who.Avatar,
		satAt:  now,
	}
	if !subscribed {
		h.startChairGraceLocked(roomID, who.ID)
	}
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	h.broadcastSceneState(ctx, roomID, chairs, here)
	return chairs, here, nil
}

// StandChair empties userID's chair immediately with zero grace.
func (h *Hub) StandChair(ctx context.Context, roomID, userID string) ([]ChairSeat, []ScenePerson, bool) {
	h.mu.Lock()
	changed := false
	if roomChairs := h.chairs[roomID]; roomChairs != nil {
		for cname, rec := range roomChairs {
			if rec.userID == userID {
				h.clearGraceTimerLocked(rec)
				delete(roomChairs, cname)
				changed = true
			}
		}
		if len(roomChairs) == 0 {
			delete(h.chairs, roomID)
		}
	}
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	if changed {
		h.broadcastSceneState(ctx, roomID, chairs, here)
	}
	return chairs, here, changed
}

// SetUserAway updates one connection's hidden-tab away state for roomID and broadcasts
// updated scene presence when the user's combined away state across tabs changes.
func (h *Hub) SetUserAway(ctx context.Context, c *Client, roomID string, away bool) {
	if c == nil || c.who.Kind != "human" || roomID == "" {
		return
	}
	h.mu.Lock()
	if !c.subs[roomID] {
		h.mu.Unlock()
		return
	}
	prev := h.isUserAwayLocked(roomID, c.who.ID)
	if c.away == nil {
		c.away = make(map[string]bool)
	}
	if away {
		c.away[roomID] = true
	} else {
		delete(c.away, roomID)
	}
	next := h.isUserAwayLocked(roomID, c.who.ID)
	if prev == next {
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	h.BroadcastRoomSceneStateHumans(ctx, roomID)
}

// SetUserFocus records the single room this human connection is currently
// looking at (or "" when looking at no room, such as a DM, Settings, Bridge,
// Ship, or a hidden tab). In every other subscribed room this connection counts
// as away while keeping any chair it holds. Clients that never send scene.focus
// continue working under legacy SetUserAway semantics.
func (h *Hub) SetUserFocus(ctx context.Context, c *Client, roomID string) {
	if c == nil || c.who.Kind != "human" {
		return
	}
	h.mu.Lock()
	prevAway := make(map[string]bool, len(c.subs))
	for ch := range c.subs {
		if h.dmChans[ch] {
			continue
		}
		prevAway[ch] = h.isUserAwayLocked(ch, c.who.ID)
	}
	c.hasFocus = true
	c.focusRoom = roomID
	if roomID != "" && c.away != nil {
		delete(c.away, roomID)
	}
	var changedRooms []string
	for ch, wasAway := range prevAway {
		if h.isUserAwayLocked(ch, c.who.ID) != wasAway {
			changedRooms = append(changedRooms, ch)
		}
	}
	h.mu.Unlock()
	sort.Strings(changedRooms)
	for _, ch := range changedRooms {
		h.BroadcastRoomSceneStateHumans(ctx, ch)
	}
}

// PruneRoomChairs removes any seats whose chair name is no longer in validChairs.
func (h *Hub) PruneRoomChairs(ctx context.Context, roomID string, validChairs map[string]bool) {
	h.mu.Lock()
	changed := false
	if roomChairs := h.chairs[roomID]; roomChairs != nil {
		for cname, rec := range roomChairs {
			if !validChairs[cname] {
				h.clearGraceTimerLocked(rec)
				delete(roomChairs, cname)
				changed = true
			}
		}
		if len(roomChairs) == 0 {
			delete(h.chairs, roomID)
		}
	}
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	if changed {
		h.broadcastSceneState(ctx, roomID, chairs, here)
	}
}

// ClearRoomChairs empties every chair in roomID immediately (e.g. when a scene is deleted).
func (h *Hub) ClearRoomChairs(ctx context.Context, roomID string) {
	h.mu.Lock()
	if roomChairs := h.chairs[roomID]; roomChairs != nil {
		for _, rec := range roomChairs {
			h.clearGraceTimerLocked(rec)
		}
		delete(h.chairs, roomID)
	}
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	h.broadcastSceneState(ctx, roomID, chairs, here)
}

// EvictUnauthorizedInRoom re-checks live room membership for every subscriber and
// sitting user in roomID, immediately evicting anyone who lost access (zero grace).
func (h *Hub) EvictUnauthorizedInRoom(ctx context.Context, roomID string) {
	h.mu.RLock()
	fn := h.roomAccess
	if fn == nil {
		h.mu.RUnlock()
		return
	}
	checkList := make(map[string]Participant)
	for c := range h.subs[roomID] {
		checkList[c.who.Kind+":"+c.who.ID] = c.who
	}
	for _, rec := range h.chairs[roomID] {
		key := "human:" + rec.userID
		if _, ok := checkList[key]; !ok {
			checkList[key] = Participant{ID: rec.userID, Name: rec.name, Kind: "human"}
		}
	}
	h.mu.RUnlock()

	for _, who := range checkList {
		allowed, err := fn(ctx, roomID, who)
		if err != nil {
			continue
		}
		if !allowed {
			if who.Kind == "human" {
				h.UnsubscribeUserChannel(who.ID, roomID)
			} else if who.Kind == "persona" {
				h.UnsubscribePersonaChannel(who.ID, roomID)
			}
		}
	}
}

// BroadcastSceneUpdated notifies authorized subscribers of roomID that its scene
// changed or was removed.
func (h *Hub) BroadcastSceneUpdated(ctx context.Context, roomID string, hasScene bool) {
	h.EvictUnauthorizedInRoom(ctx, roomID)
	h.broadcast(roomID, marshal(sceneUpdatedFrame{
		Type:     "scene.updated",
		Channel:  roomID,
		HasScene: hasScene,
	}), nil)
}

// BroadcastSceneTableUpdated notifies authorized subscribers of roomID that
// items or sticky notes on tableName changed. Wakes nobody (no mention).
func (h *Hub) BroadcastSceneTableUpdated(ctx context.Context, roomID, tableName string) {
	h.EvictUnauthorizedInRoom(ctx, roomID)
	h.broadcast(roomID, marshal(sceneTableUpdatedFrame{
		Type:    "scene.table.updated",
		Channel: roomID,
		Table:   tableName,
	}), nil)
}

func (h *Hub) broadcastSceneState(ctx context.Context, roomID string, chairs []ChairSeat, here []ScenePerson) {
	h.refreshRoomPeopleOnly(ctx, roomID)
	h.EvictUnauthorizedInRoom(ctx, roomID)
	h.mu.Lock()
	chairs, here = h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	h.broadcastSceneFrame(roomID, chairs, here, nil)
}

// BroadcastRoomSceneState pushes the latest chairs + live presence for roomID.
func (h *Hub) BroadcastRoomSceneState(ctx context.Context, roomID string) {
	h.refreshRoomPeopleOnly(ctx, roomID)
	h.EvictUnauthorizedInRoom(ctx, roomID)
	h.mu.Lock()
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	h.broadcastSceneFrame(roomID, chairs, here, nil)
}

// BroadcastRoomSceneStateHumans pushes the latest scene.state only to human
// subscribers of roomID (used for away-only updates so agents never receive them).
func (h *Hub) BroadcastRoomSceneStateHumans(ctx context.Context, roomID string) {
	h.refreshRoomPeopleOnly(ctx, roomID)
	h.EvictUnauthorizedInRoom(ctx, roomID)
	h.mu.Lock()
	chairs, here := h.snapshotScenePresenceLocked(roomID)
	h.mu.Unlock()
	h.broadcastHumans(roomID, marshal(sceneStateFrame{
		Type:    "scene.state",
		Channel: roomID,
		Chairs:  chairs,
		Here:    here,
	}), nil)
}

// onUserSubscribedLocked clears any active reconnecting grace timer when the
// user reconnects to roomID within the 15 s grace window.
func (h *Hub) onUserSubscribedLocked(roomID string, who Participant) bool {
	if who.Kind != "human" {
		return false
	}
	roomChairs := h.chairs[roomID]
	if roomChairs == nil {
		return false
	}
	resumed := false
	for _, rec := range roomChairs {
		if rec.userID == who.ID && !rec.graceUntil.IsZero() {
			h.clearGraceTimerLocked(rec)
			resumed = true
		}
	}
	return resumed
}

// startChairGraceLocked marks userID's chair in roomID as reconnecting for 15 s
// when their last connection to roomID breaks unexpectedly.
func (h *Hub) startChairGraceLocked(roomID, userID string) bool {
	roomChairs := h.chairs[roomID]
	if roomChairs == nil {
		return false
	}
	grace := h.seatGraceDurationLocked()
	started := false
	for cname, rec := range roomChairs {
		if rec.userID != userID {
			continue
		}
		h.clearGraceTimerLocked(rec)
		deadline := h.now().Add(grace)
		rec.graceUntil = deadline
		roomCopy, chairCopy, uidCopy := roomID, cname, userID
		rec.graceTimer = time.AfterFunc(grace, func() {
			h.expireChairGrace(roomCopy, chairCopy, uidCopy, deadline)
		})
		started = true
	}
	return started
}

func (h *Hub) expireChairGrace(roomID, chairName, userID string, deadline time.Time) {
	h.mu.Lock()
	changed := false
	if roomChairs := h.chairs[roomID]; roomChairs != nil {
		if rec, ok := roomChairs[chairName]; ok && rec.userID == userID && rec.graceUntil.Equal(deadline) {
			rec.graceTimer = nil
			delete(roomChairs, chairName)
			if len(roomChairs) == 0 {
				delete(h.chairs, roomID)
			}
			changed = true
		}
	}
	var chairs []ChairSeat
	var here []ScenePerson
	if changed {
		chairs, here = h.snapshotScenePresenceLocked(roomID)
	}
	h.mu.Unlock()
	if changed {
		h.broadcastSceneFrame(roomID, chairs, here, nil)
	}
}
