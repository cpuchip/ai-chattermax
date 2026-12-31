package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/ship"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

const (
	defaultShipTickInterval         = 100 * time.Millisecond // at most 10 pictures/s
	defaultShipSilenceTimeout       = 150 * time.Second      // 2.5 minutes of silence = gone
	defaultShipMembershipInterval   = 30 * time.Second       // re-check all aboard in ONE query
	defaultShipPartnerCheckInterval = 2 * time.Second        // poll live partner connections outside s.mu
	defaultShipPartnerGrace         = 60 * time.Second       // keep partner aboard up to 60 s after last live check
	shipMaxMePerSecond              = 12                     // headroom above the ship's 125 ms pace
	shipTableMinInterval            = 400 * time.Millisecond // per-connection throttle on DB table writes
)

var (
	// ErrShipNotAboard reports that a connection sent ship.me or ship.table while
	// not currently aboard (for example after the 150 s silence sweep).
	ErrShipNotAboard = errors.New("not aboard the ship")
	// ErrShipTableThrottled reports that a connection sent ship.table faster than
	// shipTableMinInterval and the write was dropped silently.
	ErrShipTableThrottled = errors.New("table update throttled")
)

// ShipCrewMember is one entry in the ship.state crew array (WORDS.md).
// Never persisted to Postgres and never written to logs.
type ShipCrewMember struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Kind string    `json:"kind"` // "person" | "partner"
	Of   *string   `json:"of"`
	Look string    `json:"look,omitempty"`
	Seat *int      `json:"seat"`
	At   string    `json:"at"`
	E    []float64 `json:"e"`
	Y    float64   `json:"y"`
	P    float64   `json:"p"`
}

type shipStateTail struct {
	Crew  []ShipCrewMember      `json:"crew"`
	Table *store.ShipTableState `json:"table"`
}

type shipKickedFrame struct {
	Type     string `json:"type"` // "ship.kicked"
	ServerID string `json:"serverId"`
	Reason   string `json:"reason"`
}

type shipAboardFrame struct {
	Type     string `json:"type"` // "ship.aboard"
	ServerID string `json:"serverId"`
	Count    int    `json:"count"`
}

type shipRejoinFrame struct {
	Type     string `json:"type"` // "ship.rejoin"
	ServerID string `json:"serverId"`
}

type shipErrorFrame struct {
	Type     string `json:"type"` // "ship.error"
	ServerID string `json:"serverId,omitempty"`
	Message  string `json:"message"`
}

type shipConnState struct {
	client       *Client
	userID       string
	userName     string
	win          string
	at           string
	e            []float64
	y            float64
	p            float64
	front        bool
	joinedAt     time.Time
	lastActivity time.Time
	lastTable    time.Time
	meWindow     []time.Time // sliding 1s window for 8 me/s rate limit
}

type shipPersonState struct {
	userID       string
	name         string
	seat         *int
	joinedAt     time.Time
	conns        map[*Client]*shipConnState
	activeClient *Client // front window that drives pose
}

// ShipManager owns all in-memory state for the single configured ship server
// under its own short lock (s.mu). It NEVER holds Hub.mu while encoding JSON
// or querying Postgres, so ship traffic never stalls chat message delivery.
type ShipManager struct {
	serverID   string
	fixedSeats map[string]int
	allowedAt  map[string]bool
	partners   map[string][]ship.PartnerConfig
	partnerIDs []string
	st         *store.Store
	hub        *Hub

	mu                    sync.Mutex
	aboardMu              sync.Mutex // serializes ship.aboard broadcasts so rapid join/leave never sends stale counts
	tableMu               sync.Mutex // serializes DB ship_table write + in-memory s.table update
	partnerRefreshMu      sync.Mutex // serializes DB+Hub partner checks outside s.mu so older queries never overwrite newer ones
	people                map[string]*shipPersonState
	connToUser            map[*Client]string
	table                 *store.ShipTableState
	tableLoaded           bool
	partnerValid          map[string]bool
	partnerValidityLoaded bool
	partnerLastSeen       map[string]time.Time
	lastVisiblePartners   string
	dirty                 bool
	lastBroadcastCount    int

	tickInterval         time.Duration
	silenceTimeout       time.Duration
	membershipInterval   time.Duration
	partnerCheckInterval time.Duration
	partnerGrace         time.Duration
	nowFn                func() time.Time

	stopOnce sync.Once
	stopCh   chan struct{}
}

func collectPartnerIDs(partners map[string][]ship.PartnerConfig) []string {
	if len(partners) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var ids []string
	for _, list := range partners {
		for _, p := range list {
			if p.ID != "" && !seen[p.ID] {
				seen[p.ID] = true
				ids = append(ids, p.ID)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

// NewShipManager builds a ShipManager for asset.ServerID and starts its
// background broadcast, silence-timeout, partner-presence, and membership loops.
func NewShipManager(ctx context.Context, asset *ship.Asset, st *store.Store, hub *Hub) *ShipManager {
	if asset == nil {
		return nil
	}
	allowedAt := asset.AllowedAt
	if len(allowedAt) == 0 {
		allowedAt = ship.DefaultAllowedAt()
	}
	sm := &ShipManager{
		serverID:             asset.ServerID,
		fixedSeats:           asset.Seats,
		allowedAt:            allowedAt,
		partners:             asset.Partners,
		partnerIDs:           collectPartnerIDs(asset.Partners),
		st:                   st,
		hub:                  hub,
		people:               make(map[string]*shipPersonState),
		connToUser:           make(map[*Client]string),
		partnerValid:         make(map[string]bool),
		partnerLastSeen:      make(map[string]time.Time),
		lastBroadcastCount:   -1,
		tickInterval:         defaultShipTickInterval,
		silenceTimeout:       defaultShipSilenceTimeout,
		membershipInterval:   defaultShipMembershipInterval,
		partnerCheckInterval: defaultShipPartnerCheckInterval,
		partnerGrace:         defaultShipPartnerGrace,
		stopCh:               make(chan struct{}),
	}
	if st != nil {
		if tbl, err := st.GetShipTable(ctx, asset.ServerID); err == nil {
			sm.table = tbl
			sm.tableLoaded = true
		}
	}
	go sm.run(ctx)
	return sm
}

// NewShipManagerForTest creates a ShipManager with customizable intervals and
// clock without requiring callers to wait 30s or 150s.
func NewShipManagerForTest(
	ctx context.Context,
	asset *ship.Asset,
	st *store.Store,
	hub *Hub,
	tickInterval, silenceTimeout, membershipInterval time.Duration,
	nowFn func() time.Time,
) *ShipManager {
	allowedAt := asset.AllowedAt
	if len(allowedAt) == 0 {
		allowedAt = ship.DefaultAllowedAt()
	}
	sm := &ShipManager{
		serverID:             asset.ServerID,
		fixedSeats:           asset.Seats,
		allowedAt:            allowedAt,
		partners:             asset.Partners,
		partnerIDs:           collectPartnerIDs(asset.Partners),
		st:                   st,
		hub:                  hub,
		people:               make(map[string]*shipPersonState),
		connToUser:           make(map[*Client]string),
		partnerValid:         make(map[string]bool),
		partnerLastSeen:      make(map[string]time.Time),
		lastBroadcastCount:   -1,
		tickInterval:         tickInterval,
		silenceTimeout:       silenceTimeout,
		membershipInterval:   membershipInterval,
		partnerCheckInterval: defaultShipPartnerCheckInterval,
		partnerGrace:         defaultShipPartnerGrace,
		nowFn:                nowFn,
		stopCh:               make(chan struct{}),
	}
	if sm.tickInterval <= 0 {
		sm.tickInterval = 10 * time.Millisecond
	}
	if sm.tickInterval <= 50*time.Millisecond {
		sm.partnerCheckInterval = 25 * time.Millisecond
	}
	if sm.silenceTimeout <= 0 {
		sm.silenceTimeout = defaultShipSilenceTimeout
	}
	if sm.membershipInterval <= 0 {
		sm.membershipInterval = defaultShipMembershipInterval
	}
	if st != nil {
		if tbl, err := st.GetShipTable(ctx, asset.ServerID); err == nil {
			sm.table = tbl
			sm.tableLoaded = true
		}
	}
	go sm.run(ctx)
	return sm
}

// Stop shuts down the background loop cleanly.
func (s *ShipManager) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *ShipManager) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// ServerID returns the single configured ship server ID.
func (s *ShipManager) ServerID() string {
	if s == nil {
		return ""
	}
	return s.serverID
}

// AboardCount returns the number of distinct people currently aboard serverID.
func (s *ShipManager) AboardCount(serverID string) int {
	if s == nil || serverID != s.serverID {
		return 0
	}
	s.mu.Lock()
	n := len(s.people)
	s.mu.Unlock()
	return n
}

// Join adds a verified human member connection to the ship.
func (s *ShipManager) Join(ctx context.Context, c *Client, user store.User, serverID, win string) error {
	if s == nil || serverID != s.serverID {
		return errors.New("ship is not available on this server")
	}
	if c.who.Kind != "human" || user.ID == "" {
		return errors.New("only people can board the ship")
	}
	if s.st != nil {
		if _, ok, err := s.st.ServerRole(ctx, serverID, user.ID); err != nil || !ok {
			return errors.New("not a member of this server")
		}
	}
	// Step 1: seats 0, 1, 2 only from SHIP_SEATS; unseated members see a plain
	// sentence instead of boarding.
	fixedSeat, hasSeat := s.fixedSeats[user.ID]
	if !hasSeat || fixedSeat < 0 || fixedSeat > ship.MaxSeat {
		return errors.New("you do not have a chair on the ship yet")
	}

	win = trimShipWin(win)
	now := s.now()

	var loadedTable *store.ShipTableState
	s.mu.Lock()
	needTable := !s.tableLoaded && s.st != nil
	s.mu.Unlock()
	if needTable {
		if tbl, err := s.st.GetShipTable(ctx, serverID); err == nil {
			loadedTable = tbl
		}
	}

	// Refresh partner validity and live hub status OUTSIDE s.mu before building
	// the first picture so a connected partner appears immediately on Join.
	if len(s.partnerIDs) > 0 {
		s.RefreshPartners(ctx, len(s.partners[user.ID]) > 0)
	}

	now = s.now()
	s.mu.Lock()
	if needTable && !s.tableLoaded {
		s.table = loadedTable
		s.tableLoaded = true
	}
	person := s.people[user.ID]
	if person == nil {
		seatVal := fixedSeat
		person = &shipPersonState{
			userID:   user.ID,
			name:     user.DisplayName,
			seat:     &seatVal,
			joinedAt: now,
			conns:    make(map[*Client]*shipConnState),
		}
		s.people[user.ID] = person
	} else {
		person.name = user.DisplayName
	}
	cs := person.conns[c]
	if cs == nil {
		cs = &shipConnState{
			client:       c,
			userID:       user.ID,
			userName:     user.DisplayName,
			win:          win,
			at:           "outside",
			e:            nil,
			y:            0,
			p:            0,
			front:        true,
			joinedAt:     now,
			lastActivity: now,
		}
		person.conns[c] = cs
	} else {
		cs.win = win
		cs.lastActivity = now
		cs.front = true
	}
	person.activeClient = c
	s.connToUser[c] = user.ID
	s.lastVisiblePartners = s.visiblePartnersKeyLocked(now)
	s.dirty = true
	crew, tbl, count := s.snapshotLocked()
	s.mu.Unlock()

	// Send an immediate snapshot to the joining client so it never waits for the
	// next 100ms tick; other clients receive the coalesced tick.
	tail := encodeShipTail(crew, tbl)
	c.enqueueShipState(encodeShipStateForUser(s.serverID, user.ID, tail))
	s.maybeBroadcastAboard(count)
	return nil
}

// UpdatePose records a validated pose from an aboard human connection.
// Returns (accepted, err): rate-limited frames return (false, nil); invalid
// frames return (false, err).
func (s *ShipManager) UpdatePose(c *Client, serverID, win, at string, e []float64, y, p float64, front *bool) (bool, error) {
	if s == nil || serverID != s.serverID {
		return false, errors.New("ship is not available on this server")
	}
	if err := ship.ValidatePoseWithPlaces(s.allowedAt, at, e, y, p); err != nil {
		return false, err
	}
	now := s.now()

	s.mu.Lock()
	uid, ok := s.connToUser[c]
	if !ok {
		s.mu.Unlock()
		return false, ErrShipNotAboard
	}
	person := s.people[uid]
	if person == nil {
		s.mu.Unlock()
		return false, ErrShipNotAboard
	}
	cs := person.conns[c]
	if cs == nil {
		s.mu.Unlock()
		return false, ErrShipNotAboard
	}

	// Sliding 1-second rate limit: at most 12 me/s per connection.
	cutoff := now.Add(-time.Second)
	kept := cs.meWindow[:0]
	for _, ts := range cs.meWindow {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= shipMaxMePerSecond {
		cs.meWindow = kept
		s.mu.Unlock()
		return false, nil
	}
	cs.meWindow = append(kept, now)
	cs.lastActivity = now
	if win = trimShipWin(win); win != "" {
		cs.win = win
	}
	var eCopy []float64
	if e != nil {
		eCopy = []float64{e[0], e[1], e[2]}
	}
	cs.at = at
	cs.e = eCopy
	cs.y = y
	cs.p = p

	isFront := true
	if front != nil {
		isFront = *front
	}
	cs.front = isFront
	if isFront || person.activeClient == nil || person.conns[person.activeClient] == nil {
		person.activeClient = c
	}
	if person.activeClient == c {
		s.dirty = true
	}
	s.mu.Unlock()
	return true, nil
}

// SetTable updates the persisted ship table item ("star" or empty/null to
// clear) for an aboard human connection, throttled to once per 400 ms per
// connection to prevent DB write spam.
func (s *ShipManager) SetTable(ctx context.Context, c *Client, serverID, what string) error {
	if s == nil || serverID != s.serverID {
		return errors.New("ship is not available on this server")
	}
	what = strings.TrimSpace(what)
	if !ship.IsAllowedTableWhat(what) {
		return errors.New("invalid table item")
	}
	now := s.now()
	s.mu.Lock()
	uid, ok := s.connToUser[c]
	byName := ""
	throttled := false
	if ok {
		if p := s.people[uid]; p != nil {
			byName = p.name
			if cs := p.conns[c]; cs != nil {
				cs.lastActivity = now
				if !cs.lastTable.IsZero() && now.Sub(cs.lastTable) < shipTableMinInterval {
					throttled = true
				} else {
					cs.lastTable = now
				}
			}
		}
	}
	s.mu.Unlock()
	if !ok {
		return ErrShipNotAboard
	}
	if throttled {
		return ErrShipTableThrottled
	}

	// Serialize DB write and in-memory state update under tableMu (never holding
	// s.mu or Hub.mu during Postgres I/O) so concurrent star/clear cannot leave
	// screen and database disagreeing.
	s.tableMu.Lock()
	defer s.tableMu.Unlock()

	var tbl *store.ShipTableState
	var err error
	if s.st != nil {
		tbl, err = s.st.SetShipTable(ctx, serverID, what, uid, byName)
		if err != nil {
			return err
		}
	} else if what != "" {
		tbl = &store.ShipTableState{What: what, By: uid, ByName: byName, When: s.now().UTC().UnixMilli()}
	}

	s.mu.Lock()
	s.table = tbl
	s.tableLoaded = true
	s.dirty = true
	s.mu.Unlock()
	return nil
}

// Leave removes a single connection from the ship (preserving the person if
// another window of theirs is still aboard).
func (s *ShipManager) Leave(c *Client) {
	if s == nil || c == nil {
		return
	}
	s.mu.Lock()
	changed, count := s.removeClientLocked(c)
	s.mu.Unlock()
	if changed {
		s.maybeBroadcastAboard(count)
	}
}

// EvictUser immediately removes all connections of userID from the ship and
// sends ship.kicked to each of them. Called by the 30s membership check and
// available for any future server-removal handler.
func (s *ShipManager) EvictUser(serverID, userID, reason string) {
	if s == nil || serverID != s.serverID || userID == "" {
		return
	}
	if reason == "" {
		reason = "You are no longer a member of this server."
	}
	var kicked []*Client
	s.mu.Lock()
	person := s.people[userID]
	if person != nil {
		for c := range person.conns {
			delete(s.connToUser, c)
			kicked = append(kicked, c)
		}
		delete(s.people, userID)
		s.dirty = true
	}
	count := len(s.people)
	s.mu.Unlock()

	if len(kicked) > 0 {
		payload := marshal(shipKickedFrame{
			Type:     "ship.kicked",
			ServerID: s.serverID,
			Reason:   reason,
		})
		for _, c := range kicked {
			c.enqueue(payload)
		}
		s.maybeBroadcastAboard(count)
	}
}

func (s *ShipManager) removeClientLocked(c *Client) (bool, int) {
	uid, ok := s.connToUser[c]
	if !ok {
		return false, len(s.people)
	}
	delete(s.connToUser, c)
	person := s.people[uid]
	if person == nil {
		return false, len(s.people)
	}
	delete(person.conns, c)
	if len(person.conns) == 0 {
		delete(s.people, uid)
		s.lastVisiblePartners = s.visiblePartnersKeyLocked(s.now())
		s.dirty = true
		return true, len(s.people)
	}
	if person.activeClient == c {
		// Promote the most recently active remaining window (preferring front).
		var best *shipConnState
		for _, cs := range person.conns {
			if best == nil ||
				(cs.front && !best.front) ||
				(cs.front == best.front && cs.lastActivity.After(best.lastActivity)) {
				best = cs
			}
		}
		if best != nil {
			person.activeClient = best.client
		}
		s.dirty = true
	}
	return true, len(s.people)
}

func (s *ShipManager) isPartnerVisibleLocked(partnerID string, now time.Time) bool {
	if s.st != nil && (!s.partnerValidityLoaded || !s.partnerValid[partnerID]) {
		return false
	}
	last, ok := s.partnerLastSeen[partnerID]
	if !ok || last.IsZero() {
		return false
	}
	return now.Sub(last) <= s.partnerGrace
}

func (s *ShipManager) visiblePartnersKeyLocked(now time.Time) string {
	if len(s.people) == 0 || len(s.partnerIDs) == 0 {
		return ""
	}
	var entries []string
	for uid := range s.people {
		for _, partner := range s.partners[uid] {
			if s.isPartnerVisibleLocked(partner.ID, now) {
				entries = append(entries, uid+":"+partner.ID)
			}
		}
	}
	if len(entries) == 0 {
		return ""
	}
	sort.Strings(entries)
	return strings.Join(entries, ",")
}

// RefreshPartners queries store validity (when requested or not yet loaded) and
// Hub.PersonaLiveStatus OUTSIDE s.mu, then updates in-memory last-seen state
// under s.mu and marks dirty only if the visible partner list changed.
func (s *ShipManager) RefreshPartners(ctx context.Context, refreshValidity bool) {
	if s == nil || len(s.partnerIDs) == 0 {
		return
	}
	s.partnerRefreshMu.Lock()
	defer s.partnerRefreshMu.Unlock()

	needDB := refreshValidity
	if !needDB && s.st != nil {
		s.mu.Lock()
		needDB = !s.partnerValidityLoaded
		s.mu.Unlock()
	}

	var (
		validIDs   []string
		dbChecked  bool
		dbQueryErr error
	)
	if needDB && s.st != nil {
		validIDs, dbQueryErr = s.st.FilterActiveServerPersonasWithKeys(ctx, s.serverID, s.partnerIDs)
		dbChecked = dbQueryErr == nil
	}

	var liveIDs []string
	if s.hub != nil {
		for _, pid := range s.partnerIDs {
			if live, _, _ := s.hub.PersonaLiveStatus(pid); live {
				liveIDs = append(liveIDs, pid)
			}
		}
	}

	now := s.now()
	s.mu.Lock()
	if dbChecked {
		nextValid := make(map[string]bool, len(validIDs))
		for _, pid := range validIDs {
			nextValid[pid] = true
		}
		s.partnerValid = nextValid
		s.partnerValidityLoaded = true
		for pid := range s.partnerLastSeen {
			if !nextValid[pid] {
				delete(s.partnerLastSeen, pid)
			}
		}
	}
	for _, pid := range liveIDs {
		if s.st == nil || (s.partnerValidityLoaded && s.partnerValid[pid]) {
			s.partnerLastSeen[pid] = now
		}
	}
	for pid, last := range s.partnerLastSeen {
		if now.Sub(last) > s.partnerGrace {
			delete(s.partnerLastSeen, pid)
		}
	}
	visKey := s.visiblePartnersKeyLocked(now)
	if visKey != s.lastVisiblePartners {
		s.lastVisiblePartners = visKey
		if len(s.people) > 0 {
			s.dirty = true
		}
	}
	s.mu.Unlock()
}

func (s *ShipManager) snapshotLocked() ([]ShipCrewMember, *store.ShipTableState, int) {
	now := s.now()
	people := make([]*shipPersonState, 0, len(s.people))
	for _, p := range s.people {
		people = append(people, p)
	}
	sort.Slice(people, func(i, j int) bool {
		if !people[i].joinedAt.Equal(people[j].joinedAt) {
			return people[i].joinedAt.Before(people[j].joinedAt)
		}
		return people[i].userID < people[j].userID
	})

	crew := make([]ShipCrewMember, 0, len(people))
	for _, p := range people {
		cs := p.conns[p.activeClient]
		if cs == nil {
			for _, anyCS := range p.conns {
				cs = anyCS
				break
			}
		}
		at := "outside"
		var e []float64
		var y, pitch float64
		if cs != nil {
			at = cs.at
			if cs.e != nil {
				e = []float64{cs.e[0], cs.e[1], cs.e[2]}
			}
			y = cs.y
			pitch = cs.p
		}
		var seatCopy *int
		if p.seat != nil {
			v := *p.seat
			seatCopy = &v
		}
		crew = append(crew, ShipCrewMember{
			ID:   p.userID,
			Name: p.name,
			Kind: "person",
			Of:   nil,
			Seat: seatCopy,
			At:   at,
			E:    e,
			Y:    y,
			P:    pitch,
		})
		// Server attaches configured partners only when valid on this server and
		// seen connected within the grace window (in memory only; never touches Hub).
		for _, partner := range s.partners[p.userID] {
			if !s.isPartnerVisibleLocked(partner.ID, now) {
				continue
			}
			ofID := p.userID
			var pSeat *int
			if seatCopy != nil {
				v := *seatCopy
				pSeat = &v
			}
			crew = append(crew, ShipCrewMember{
				ID:   partner.ID,
				Name: partner.Name,
				Kind: "partner",
				Of:   &ofID,
				Look: partner.Look,
				Seat: pSeat,
				At:   "beside",
				E:    nil,
				Y:    0,
				P:    0,
			})
		}
	}

	var tblCopy *store.ShipTableState
	if s.table != nil {
		c := *s.table
		tblCopy = &c
	}
	return crew, tblCopy, len(s.people)
}

func (s *ShipManager) run(ctx context.Context) {
	broadcastTicker := time.NewTicker(s.tickInterval)
	defer broadcastTicker.Stop()

	silenceCheckEvery := 5 * time.Second
	if s.silenceTimeout < silenceCheckEvery {
		silenceCheckEvery = s.silenceTimeout / 2
		if silenceCheckEvery < 5*time.Millisecond {
			silenceCheckEvery = 5 * time.Millisecond
		}
	}
	silenceTicker := time.NewTicker(silenceCheckEvery)
	defer silenceTicker.Stop()

	memberTicker := time.NewTicker(s.membershipInterval)
	defer memberTicker.Stop()

	partnerTicker := time.NewTicker(s.partnerCheckInterval)
	defer partnerTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case <-broadcastTicker.C:
			s.FlushIfDirty()
		case <-silenceTicker.C:
			s.SweepSilent()
		case <-memberTicker.C:
			s.CheckMembership(ctx)
		case <-partnerTicker.C:
			s.RefreshPartners(ctx, false)
		}
	}
}

// FlushIfDirty sends one coalesced ship.state frame to every aboard client
// if and only if state changed since the last flush. Encoding happens outside
// s.mu and without touching Hub.mu.
func (s *ShipManager) FlushIfDirty() {
	if s == nil {
		return
	}
	type recipient struct {
		client *Client
		userID string
	}
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	s.dirty = false
	crew, tbl, _ := s.snapshotLocked()
	recips := make([]recipient, 0, len(s.connToUser))
	for c, uid := range s.connToUser {
		recips = append(recips, recipient{client: c, userID: uid})
	}
	s.mu.Unlock()

	if len(recips) == 0 {
		return
	}
	tail := encodeShipTail(crew, tbl)
	for _, r := range recips {
		r.client.enqueueShipState(encodeShipStateForUser(s.serverID, r.userID, tail))
	}
}

// SweepSilent drops any connection silent for longer than silenceTimeout.
func (s *ShipManager) SweepSilent() {
	if s == nil {
		return
	}
	cutoff := s.now().Add(-s.silenceTimeout)
	var stale []*Client
	s.mu.Lock()
	for _, p := range s.people {
		for c, cs := range p.conns {
			if cs.lastActivity.Before(cutoff) {
				stale = append(stale, c)
			}
		}
	}
	changed := false
	for _, c := range stale {
		if ch, _ := s.removeClientLocked(c); ch {
			changed = true
		}
	}
	count := len(s.people)
	s.mu.Unlock()
	if changed {
		s.maybeBroadcastAboard(count)
	}
}

// CheckMembership verifies all aboard users against server_members in ONE
// query and evicts anyone who lost server membership.
func (s *ShipManager) CheckMembership(ctx context.Context) {
	if s == nil || s.st == nil {
		return
	}
	s.mu.Lock()
	if len(s.people) == 0 {
		s.mu.Unlock()
		return
	}
	userIDs := make([]string, 0, len(s.people))
	for uid := range s.people {
		userIDs = append(userIDs, uid)
	}
	s.mu.Unlock()

	allowed, err := s.st.FilterServerMembers(ctx, s.serverID, userIDs)
	if err != nil {
		// Transient DB error: do not evict falsely; retry next interval.
		return
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, uid := range allowed {
		allowedSet[uid] = true
	}
	for _, uid := range userIDs {
		if !allowedSet[uid] {
			s.EvictUser(s.serverID, uid, "You are no longer a member of this server.")
		}
	}
	if len(s.partnerIDs) > 0 {
		s.RefreshPartners(ctx, true)
	}
}

func (s *ShipManager) maybeBroadcastAboard(_ int) {
	if s.hub == nil || s.st == nil {
		return
	}
	s.aboardMu.Lock()
	defer s.aboardMu.Unlock()
	for {
		s.mu.Lock()
		count := len(s.people)
		if count == s.lastBroadcastCount {
			s.mu.Unlock()
			return
		}
		s.lastBroadcastCount = count
		s.mu.Unlock()

		s.hub.BroadcastShipAboard(context.Background(), s.serverID, count, s.st.FilterServerMembers)
	}
}

func encodeShipTail(crew []ShipCrewMember, tbl *store.ShipTableState) []byte {
	b, err := json.Marshal(shipStateTail{Crew: crew, Table: tbl})
	if err != nil || len(b) < 2 {
		return []byte(`"crew":[],"table":null}`)
	}
	// Strip leading '{' so we can prepend the per-recipient header cleanly.
	return b[1:]
}

func encodeShipStateForUser(serverID, userID string, tail []byte) []byte {
	sidJSON, _ := json.Marshal(serverID)
	uidJSON, _ := json.Marshal(userID)
	out := make([]byte, 0, 64+len(sidJSON)+len(uidJSON)+len(tail))
	out = append(out, `{"type":"ship.state","serverId":`...)
	out = append(out, sidJSON...)
	out = append(out, `,"v":1,"you":`...)
	out = append(out, uidJSON...)
	out = append(out, ',')
	out = append(out, tail...)
	return out
}

func trimShipWin(win string) string {
	win = strings.TrimSpace(win)
	if len(win) > 64 {
		win = win[:64]
	}
	return win
}
