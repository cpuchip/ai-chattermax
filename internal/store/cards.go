package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	// CardUndoWindow is how long people may take back a settling tap before the
	// server wakes the owning agent and reveals answers to personas.
	CardUndoWindow = 60 * time.Second

	// CardMaxOpenPerPersona caps open question cards per owning persona.
	CardMaxOpenPerPersona = 20
	// CardMaxPerPersonaPerHour caps newly created cards per persona per hour.
	CardMaxPerPersonaPerHour = 30

	CardMaxTitleRunes  = 160
	CardMaxBodyRunes    = 2000
	CardMaxAgainstRunes = 160
	CardMaxChoiceRunes = 64
	CardMaxNoteRunes   = 2000
	CardMaxChoices     = 3

	CardDisclaimer = "A tap decides about the work. It approves no money, delete, publishing, or permission."
)

var (
	ErrCardNotFound    = errors.New("card not found")
	ErrCardForbidden   = errors.New("card forbidden")
	ErrCardBadInput    = errors.New("invalid card input")
	ErrCardAnswering   = errors.New("somebody is answering right now, try again in a minute")
	ErrCardLocked      = errors.New("this card has already been answered and cannot be changed")
	ErrCardStaleRev           = errors.New("this card changed since you opened it")
	ErrCardAnswerChanged      = errors.New("You already answered this on another device")
	ErrCardUndoReloadRequired = errors.New("Reload the page to take this back")
	ErrCardUndoExpired   = errors.New("the minute to take back your answer has passed")
	ErrCardNoAnswer     = errors.New("you have not answered this card")
	ErrCardRateLimited  = errors.New("card limit reached")
	ErrCardRoomPaused   = errors.New("this room is paused")
	ErrCardRoomReadOnly = errors.New("agents cannot answer in this room")
)

// CardWaiter describes one person listed in waiting_on_ids.
type CardWaiter struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CardChoicePiece binds one choice label to a specific piece version.
type CardChoicePiece struct {
	PieceID string `json:"piece_id"`
	Version int    `json:"version"`
}

// CardAnswer is one signed-in person's tap on a card.
type CardAnswer struct {
	By           string    `json:"by"`
	ByID         string    `json:"byId"`
	Choice       string    `json:"choice"`
	PieceID      string    `json:"piece_id,omitempty"`
	PieceVersion int       `json:"piece_version,omitempty"`
	Note         string    `json:"note,omitempty"`
	AnsweredAt   time.Time `json:"at"`
}

// CardPieceRef is reserved for piece-linked cards; only empty values are currently accepted.
type CardPieceRef struct {
	ID      string `json:"id,omitempty"`
	Version int    `json:"version,omitempty"`
	Title   string `json:"title,omitempty"`
	Latest  int    `json:"latest,omitempty"`
}

// CardView is the wire representation of a decision card. Human and persona
// views intentionally differ while answers are pending inside the 60 s window.
type CardView struct {
	ID             string       `json:"id"`
	ServerID       string       `json:"serverId"`
	RoomID         string       `json:"roomId"`
	Rev            int          `json:"rev"`
	Kind           string       `json:"kind"`
	Title          string       `json:"title"`
	Text           string       `json:"text"`
	Choices        []string                   `json:"choices"`
	ChoicePieces   map[string]CardChoicePiece `json:"choicePieces,omitempty"`
	Suggest        string                     `json:"suggest,omitempty"`
	Against        string                     `json:"against,omitempty"`
	Owner          string       `json:"owner"`
	OwnerPersonaID string       `json:"ownerPersonaId,omitempty"`
	WaitingOnIDs   []string     `json:"waitingOnIds"`
	WaitingOn      []CardWaiter `json:"waitingOn"`
	WaitingGone    []CardWaiter `json:"waitingGone,omitempty"`
	WaitingStatus  string       `json:"waitingStatus,omitempty"` // "" | "member_left"
	Level          string       `json:"level"`
	Stopped        string       `json:"stopped,omitempty"`
	State          string       `json:"state"` // open | answered | withdrawn
	Answers        []CardAnswer `json:"answers"`
	Piece          *CardPieceRef `json:"piece,omitempty"`
	Sample         bool         `json:"sample"`
	PendingUntil   *time.Time   `json:"pendingUntil,omitempty"`
	NotifiedAt     *time.Time   `json:"notifiedAt,omitempty"`
	WakeStatus     string       `json:"wakeStatus,omitempty"` // "" | sent | persona_removed | key_revoked | persona_deleted
	WakeMessageID  string       `json:"wakeMessageId,omitempty"`
	Disclaimer     string       `json:"disclaimer"`
	CreatedAt      time.Time    `json:"createdAt"`
	UpdatedAt      time.Time    `json:"updatedAt"`
}

// CreateCardInput holds fields from POST /api/persona/cards.
type CreateCardInput struct {
	RoomID       string
	Kind         string
	Title        string
	Text         string
	Choices      []string
	ChoicePieces map[string]CardChoicePiece
	Suggest      string
	Against      string
	WaitingOn    []string // display names looked up among room readers
	WaitingOnIDs []string
	Level        string
	Stopped      string
	Piece        *CardPieceRef
}

// UpdateCardInput holds optional edits from PATCH /api/persona/cards/{id}.
type UpdateCardInput struct {
	Title    *string
	Text     *string
	Choices  []string // nil leaves unchanged
	Suggest  *string
	Against  *string
	Level    *string
	Stopped  *string
	Withdraw bool
	Piece    *CardPieceRef
}

// CardWakeResult describes one finalized card wake committed by RunCardWakePass.
type CardWakeResult struct {
	RoomID      string
	PersonaID   string
	WakeMessage *Message
	HumanCard   CardView
	PersonaCard CardView
}

type rawCard struct {
	id               string
	serverID         string
	roomID           string
	rev              int
	kind             string
	title            string
	body             string
	choices          []string
	choicePieces     map[string]CardChoicePiece
	suggest          string
	against          string
	ownerPersonaID   *string
	ownerPersonaName string
	waitingOnIDs     []string
	level            string
	stopped          string
	state            string
	pieceID          *string
	pieceVersion     *int
	pieceTitle       *string
	pendingUntil     *time.Time
	notifiedAt       *time.Time
	wakeStatus       string
	wakeMessageID    *string
	createdByKind    string
	createdByID      string
	createdAt        time.Time
	updatedAt        time.Time
	personaUpdatedAt time.Time
}

func errBadInput(msg string) error {
	return fmt.Errorf("%w: %s", ErrCardBadInput, msg)
}

func validateCardPiece(p *CardPieceRef) error {
	if p == nil {
		return nil
	}
	if strings.TrimSpace(p.ID) != "" || p.Version != 0 || strings.TrimSpace(p.Title) != "" || p.Latest != 0 {
		return errBadInput("linked pieces are not available yet")
	}
	return nil
}

func validateCardTitleAndBody(title, body string) (string, string, error) {
	title = strings.TrimSpace(strings.ReplaceAll(title, "\r\n", " "))
	title = strings.ReplaceAll(title, "\n", " ")
	if title == "" {
		return "", "", errBadInput("title is required")
	}
	if utf8.RuneCountInString(title) > CardMaxTitleRunes {
		return "", "", errBadInput(fmt.Sprintf("title must be %d characters or fewer", CardMaxTitleRunes))
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.TrimSpace(body)
	if utf8.RuneCountInString(body) > CardMaxBodyRunes {
		return "", "", errBadInput(fmt.Sprintf("text must be %d characters or fewer", CardMaxBodyRunes))
	}
	return title, body, nil
}

func validateCardChoices(raw []string) ([]string, error) {
	if len(raw) < 1 || len(raw) > CardMaxChoices {
		return nil, errBadInput(fmt.Sprintf("a question card needs 1 to %d choices", CardMaxChoices))
	}
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, c := range raw {
		c = strings.TrimSpace(c)
		if c == "" {
			return nil, errBadInput("choice labels cannot be blank")
		}
		if strings.HasSuffix(c, "...") || strings.HasSuffix(c, "…") {
			return nil, errBadInput(`choice labels cannot end in "..."`)
		}
		if utf8.RuneCountInString(c) > CardMaxChoiceRunes {
			return nil, errBadInput(fmt.Sprintf("choice label must be %d characters or fewer", CardMaxChoiceRunes))
		}
		low := strings.ToLower(c)
		if low == "later" {
			return nil, errBadInput(`"Later" is always added by the chat and cannot be used as a choice label`)
		}
		if seen[low] {
			return nil, errBadInput("choice labels must be distinct")
		}
		seen[low] = true
		out = append(out, c)
	}
	return out, nil
}

func validateCardLevelAndStopped(level, stopped string) (string, string, error) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		level = "needs_answer"
	}
	if level != "roadblock" && level != "needs_answer" && level != "none" {
		return "", "", errBadInput("level must be roadblock, needs_answer, or none")
	}
	stopped = strings.TrimSpace(stopped)
	if utf8.RuneCountInString(stopped) > CardMaxTitleRunes {
		return "", "", errBadInput(fmt.Sprintf("stopped must be %d characters or fewer", CardMaxTitleRunes))
	}
	return level, stopped, nil
}

func validateCardSuggestAndAgainst(suggest, against string, choices []string) (string, string, error) {
	suggest = strings.TrimSpace(suggest)
	against = strings.TrimSpace(against)
	if against != "" {
		if strings.ContainsAny(against, "\r\n\u0085\u2028\u2029") {
			return "", "", errBadInput("against must be a single line of at most 160 characters; put longer reasons in the question text")
		}
		if utf8.RuneCountInString(against) > CardMaxAgainstRunes {
			return "", "", errBadInput("against must be at most 160 characters; put longer reasons in the question text")
		}
	}
	if suggest != "" {
		found := false
		for _, ch := range choices {
			if ch == suggest {
				found = true
				break
			}
		}
		if !found {
			return "", "", errBadInput("suggest must name one of the card's choices")
		}
		if against == "" {
			return "", "", errBadInput("a suggestion needs a short reason against it (set against)")
		}
	}
	return suggest, against, nil
}

func dedupeIDs(raw []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, errBadInput("at least one person must be asked")
	}
	return out, nil
}

func (s *Store) recordCardEventTx(ctx context.Context, tx pgx.Tx, cardID, actorKind string, actorID *string, event string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		raw = []byte("{}")
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO card_events (card_id, actor_kind, actor_id, event, detail)
		VALUES ($1, $2, $3, $4, $5)`,
		cardID, actorKind, actorID, event, raw)
	return err
}

func validateCardChoicePieces(choices []string, cardPiece *CardPieceRef, cp map[string]CardChoicePiece) ([]byte, error) {
	if len(cp) == 0 {
		return []byte("{}"), nil
	}
	if cardPiece == nil || strings.TrimSpace(cardPiece.ID) == "" {
		return nil, errBadInput("choice piece versions require a linked piece on the card")
	}
	validChoice := map[string]bool{}
	for _, ch := range choices {
		validChoice[ch] = true
	}
	clean := make(map[string]CardChoicePiece, len(cp))
	for label, ref := range cp {
		if !validChoice[label] {
			return nil, errBadInput("choice piece version references an unknown button label")
		}
		pid := strings.TrimSpace(ref.PieceID)
		if pid == "" || ref.Version <= 0 {
			return nil, errBadInput("choice piece version needs piece_id and a positive version")
		}
		if pid != strings.TrimSpace(cardPiece.ID) {
			return nil, errBadInput("choice piece version must belong to this card's piece")
		}
		clean[label] = CardChoicePiece{PieceID: pid, Version: ref.Version}
	}
	return json.Marshal(clean)
}

func scanRawCard(row interface{ Scan(...any) error }) (rawCard, error) {
	var c rawCard
	var choicePiecesRaw []byte
	err := row.Scan(
		&c.id, &c.serverID, &c.roomID, &c.rev, &c.kind,
		&c.title, &c.body, &c.choices, &choicePiecesRaw, &c.suggest, &c.against,
		&c.ownerPersonaID, &c.ownerPersonaName,
		&c.waitingOnIDs, &c.level, &c.stopped, &c.state,
		&c.pieceID, &c.pieceVersion, &c.pieceTitle,
		&c.pendingUntil, &c.notifiedAt, &c.wakeStatus, &c.wakeMessageID,
		&c.createdByKind, &c.createdByID, &c.createdAt, &c.updatedAt, &c.personaUpdatedAt,
	)
	if err == nil && len(choicePiecesRaw) > 0 {
		var m map[string]CardChoicePiece
		if jerr := json.Unmarshal(choicePiecesRaw, &m); jerr == nil && len(m) > 0 {
			c.choicePieces = m
		}
	}
	return c, err
}

const cardSelectCols = `
	id, server_id, room_id, rev, kind,
	title, body, choices, choice_pieces, suggest, against,
	owner_persona_id, owner_persona_name,
	waiting_on_ids::text[], level, stopped, state,
	piece_id, piece_version, piece_title,
	pending_until, notified_at, wake_status, wake_message_id::text,
	created_by_kind, created_by_id, created_at, updated_at, persona_updated_at`

type cardQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadCardAnswers(ctx context.Context, q cardQueryer, cardID string) ([]CardAnswer, error) {
	rows, err := q.Query(ctx, `
		SELECT a.user_id, u.display_name, a.choice, COALESCE(a.piece_id,''), COALESCE(a.piece_version,0), a.note, a.answered_at
		FROM card_answers a
		JOIN users u ON u.id = a.user_id
		WHERE a.card_id = $1
		ORDER BY a.answered_at, u.display_name`, cardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CardAnswer{}
	for rows.Next() {
		var a CardAnswer
		if err := rows.Scan(&a.ByID, &a.By, &a.Choice, &a.PieceID, &a.PieceVersion, &a.Note, &a.AnsweredAt); err != nil {
			return nil, err
		}
		a.AnsweredAt = a.AnsweredAt.UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// CardBroadcastUserIDs returns the subset of user IDs named in card.WaitingOn
// or card.Answers who currently have access to roomID. Fails closed (returns
// nil) on error so removed private-room or server members never receive
// out-of-room card.changed frames.
func (s *Store) CardBroadcastUserIDs(ctx context.Context, roomID string, card CardView) []string {
	if roomID == "" {
		return nil
	}
	seen := make(map[string]struct{}, len(card.WaitingOn)+len(card.Answers))
	candidates := make([]string, 0, len(card.WaitingOn)+len(card.Answers))
	for _, w := range card.WaitingOn {
		if w.ID != "" {
			if _, ok := seen[w.ID]; !ok {
				seen[w.ID] = struct{}{}
				candidates = append(candidates, w.ID)
			}
		}
	}
	for _, a := range card.Answers {
		if a.ByID != "" {
			if _, ok := seen[a.ByID]; !ok {
				seen[a.ByID] = struct{}{}
				candidates = append(candidates, a.ByID)
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sm.user_id
		FROM rooms r
		JOIN server_members sm ON sm.server_id = r.server_id
		WHERE r.id = $1
		  AND sm.user_id = ANY($2)
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = sm.user_id))`,
		roomID, candidates,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]string, 0, len(candidates))
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil
		}
		out = append(out, uid)
	}
	if err := rows.Err(); err != nil {
		return nil
	}
	return out
}

func matchesSeenAnswerAt(seen string, existing *CardAnswer) bool {
	s := strings.TrimSpace(seen)
	if existing == nil {
		return s == ""
	}
	if s == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return false
	}
	return t.Equal(existing.AnsweredAt)
}

func resolveWaiters(ctx context.Context, q cardQueryer, roomID string, ids []string) (waiters []CardWaiter, gone []CardWaiter, err error) {
	waiters = make([]CardWaiter, 0, len(ids))
	for _, uid := range ids {
		var name string
		var canRead bool
		qerr := q.QueryRow(ctx, `
			SELECT u.display_name,
				EXISTS (
					SELECT 1 FROM rooms r
					JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = u.id
					WHERE r.id = $1
					  AND (r.visibility = 'public'
					       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = u.id))
				)
			FROM users u WHERE u.id = $2`, roomID, uid).Scan(&name, &canRead)
		if errors.Is(qerr, pgx.ErrNoRows) {
			w := CardWaiter{ID: uid, Name: "removed member"}
			waiters = append(waiters, w)
			gone = append(gone, w)
			continue
		}
		if qerr != nil {
			return nil, nil, qerr
		}
		w := CardWaiter{ID: uid, Name: name}
		waiters = append(waiters, w)
		if !canRead {
			gone = append(gone, w)
		}
	}
	return waiters, gone, nil
}

func newCardView(c rawCard, waiters, gone []CardWaiter, answers []CardAnswer, forPersona bool, now time.Time) CardView {
	ownerID := ""
	if c.ownerPersonaID != nil {
		ownerID = *c.ownerPersonaID
	}
	wakeMsgID := ""
	if c.wakeMessageID != nil {
		wakeMsgID = *c.wakeMessageID
	}
	if answers == nil {
		answers = []CardAnswer{}
	}
	v := CardView{
		ID:             c.id,
		ServerID:       c.serverID,
		RoomID:         c.roomID,
		Rev:            c.rev,
		Kind:           c.kind,
		Title:          c.title,
		Text:           c.body,
		Choices:        append([]string{}, c.choices...),
		ChoicePieces:   c.choicePieces,
		Suggest:        c.suggest,
		Against:        c.against,
		Owner:          c.ownerPersonaName,
		OwnerPersonaID: ownerID,
		WaitingOnIDs:   append([]string{}, c.waitingOnIDs...),
		WaitingOn:      waiters,
		WaitingGone:    gone,
		Level:          c.level,
		Stopped:        c.stopped,
		State:          c.state,
		Answers:        []CardAnswer{},
		Sample:         false,
		WakeStatus:     c.wakeStatus,
		WakeMessageID:  wakeMsgID,
		Disclaimer:     CardDisclaimer,
		CreatedAt:      c.createdAt,
		UpdatedAt:      c.updatedAt,
	}
	if len(gone) > 0 {
		v.WaitingStatus = "member_left"
	}
	if c.pieceID != nil && *c.pieceID != "" {
		ver := 0
		if c.pieceVersion != nil {
			ver = *c.pieceVersion
		}
		title := ""
		if c.pieceTitle != nil {
			title = *c.pieceTitle
		}
		v.Piece = &CardPieceRef{ID: *c.pieceID, Version: ver, Title: title}
	}

	if forPersona {
		// Agents never see partial or pending answers
		// (nor updatedAt movement!) before the 60 s undo window has elapsed.
		settledAndReady := c.state == "answered" && c.pendingUntil != nil && !now.Before(*c.pendingUntil)
		if settledAndReady {
			v.Answers = answers
			v.NotifiedAt = c.notifiedAt
		} else {
			v.UpdatedAt = c.personaUpdatedAt
			if c.state == "answered" {
				v.State = "open"
			}
		}
		return v
	}

	v.Answers = answers
	v.PendingUntil = c.pendingUntil
	v.NotifiedAt = c.notifiedAt
	return v
}

func buildCardView(ctx context.Context, q cardQueryer, c rawCard, answers []CardAnswer, forPersona bool, now time.Time) (CardView, error) {
	waiters, gone, err := resolveWaiters(ctx, q, c.roomID, c.waitingOnIDs)
	if err != nil {
		return CardView{}, err
	}
	return newCardView(c, waiters, gone, answers, forPersona, now), nil
}

// CreateCard creates a new question card in roomID authored by persona p.
func (s *Store) CreateCard(ctx context.Context, p Persona, in CreateCardInput) (CardView, CardView, error) {
	hv, pv, _, err := s.CreateCardWithNotifications(ctx, p, in)
	return hv, pv, err
}

// CreateCardWithNotifications creates a new question card and returns the
// privacy-safe decision_card notifications persisted for asked people.
func (s *Store) CreateCardWithNotifications(ctx context.Context, p Persona, in CreateCardInput) (CardView, CardView, []CreatedNotification, error) {
	var notifs []CreatedNotification
	hv, pv, err := s.createCard(ctx, p, in, &notifs)
	if err != nil {
		return CardView{}, CardView{}, nil, err
	}
	return hv, pv, notifs, nil
}

func (s *Store) createCard(ctx context.Context, p Persona, in CreateCardInput, outNotifs *[]CreatedNotification) (CardView, CardView, error) {
	if err := validateCardPiece(in.Piece); err != nil {
		return CardView{}, CardView{}, err
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = "question"
	}
	if kind != "question" {
		return CardView{}, CardView{}, errBadInput("only question cards are supported yet")
	}
	title, body, err := validateCardTitleAndBody(in.Title, in.Text)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	choices, err := validateCardChoices(in.Choices)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	suggest, against, err := validateCardSuggestAndAgainst(in.Suggest, in.Against, choices)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	choicePiecesJSON, err := validateCardChoicePieces(choices, in.Piece, in.ChoicePieces)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	_ = choicePiecesJSON
	level, stopped, err := validateCardLevelAndStopped(in.Level, in.Stopped)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	if len(in.WaitingOnIDs) == 0 && len(in.WaitingOn) == 0 {
		return CardView{}, CardView{}, errBadInput("at least one person must be asked")
	}
	roomID := strings.TrimSpace(in.RoomID)
	if !isValidUUID(roomID) {
		return CardView{}, CardView{}, ErrCardForbidden
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	defer tx.Rollback(ctx)

	// Serialize card creation per persona so concurrent calls cannot bypass caps.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('card_create:' || $1))`, p.ID); err != nil {
		return CardView{}, CardView{}, err
	}

	// Verify persona has room access and learn server_id, room name, and visibility.
	if err := CheckPersonaCanWriteRoomTx(ctx, tx, roomID, p.ID); err != nil {
		return CardView{}, CardView{}, err
	}
	var serverID, roomName, roomVisibility string
	var allowed bool
	err = tx.QueryRow(ctx, `
		SELECT r.server_id, r.name, r.visibility,
			EXISTS (
				SELECT 1 FROM persona_room_grants g
				WHERE g.persona_id = $2 AND g.room_id = r.id
			)
		FROM rooms r WHERE r.id = $1`, roomID, p.ID).Scan(&serverID, &roomName, &roomVisibility, &allowed)
	if errors.Is(err, pgx.ErrNoRows) || !allowed {
		return CardView{}, CardView{}, ErrCardForbidden
	}
	if err != nil {
		return CardView{}, CardView{}, err
	}

	// Resolve waitingOn display names against room readers.
	var waiters []string
	seenWaiter := map[string]bool{}
	addWaiter := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seenWaiter[id] {
			seenWaiter[id] = true
			waiters = append(waiters, id)
		}
	}
	for _, id := range in.WaitingOnIDs {
		addWaiter(id)
	}
	if len(in.WaitingOn) > 0 {
		rRows, rErr := tx.Query(ctx, `
			SELECT u.id::text, u.display_name
			FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id
			JOIN users u ON u.id = sm.user_id
			WHERE r.id = $1
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = u.id))
			ORDER BY u.display_name`, roomID)
		if rErr != nil {
			return CardView{}, CardView{}, rErr
		}
		type reader struct{ id, name string }
		var readers []reader
		var readerNames []string
		for rRows.Next() {
			var rd reader
			if scanErr := rRows.Scan(&rd.id, &rd.name); scanErr != nil {
				rRows.Close()
				return CardView{}, CardView{}, scanErr
			}
			readers = append(readers, rd)
			readerNames = append(readerNames, rd.name)
		}
		rRows.Close()
		if err := rRows.Err(); err != nil {
			return CardView{}, CardView{}, err
		}
		avail := strings.Join(readerNames, ", ")
		for _, rawName := range in.WaitingOn {
			target := strings.ToLower(strings.TrimSpace(rawName))
			if target == "" {
				continue
			}
			var hits []string
			for _, rd := range readers {
				if strings.ToLower(strings.TrimSpace(rd.name)) == target {
					hits = append(hits, rd.id)
				}
			}
			if len(hits) == 0 {
				return CardView{}, CardView{}, errBadInput(fmt.Sprintf("no person named %q can read this room (choose from: %s)", strings.TrimSpace(rawName), avail))
			}
			if len(hits) > 1 {
				return CardView{}, CardView{}, errBadInput(fmt.Sprintf("more than one person named %q can read this room (choose by id; people here: %s)", strings.TrimSpace(rawName), avail))
			}
			addWaiter(hits[0])
		}
	}
	if len(waiters) == 0 {
		return CardView{}, CardView{}, errBadInput("at least one person must be asked")
	}

	// Verify every asked user can read this room right now.
	for _, uid := range waiters {
		if !isValidUUID(uid) {
			return CardView{}, CardView{}, errBadInput("invalid user id in waitingOnIds")
		}
		var canRead bool
		qerr := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM rooms r
				JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
				WHERE r.id = $1
				  AND (r.visibility = 'public'
				       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
			)`, roomID, uid).Scan(&canRead)
		if qerr != nil {
			return CardView{}, CardView{}, errBadInput("invalid user id in waitingOnIds")
		}
		if !canRead {
			return CardView{}, CardView{}, errBadInput("every asked person must be able to read this room")
		}
	}

	// Per-persona open and hourly caps.
	var openCount, hourCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM cards
		WHERE owner_persona_id = $1 AND state = 'open'`, p.ID).Scan(&openCount); err != nil {
		return CardView{}, CardView{}, err
	}
	if openCount >= CardMaxOpenPerPersona {
		return CardView{}, CardView{}, fmt.Errorf("%w: you already have %d open cards (limit %d)", ErrCardRateLimited, openCount, CardMaxOpenPerPersona)
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM cards
		WHERE owner_persona_id = $1 AND created_at > now() - interval '1 hour'`, p.ID).Scan(&hourCount); err != nil {
		return CardView{}, CardView{}, err
	}
	if hourCount >= CardMaxPerPersonaPerHour {
		return CardView{}, CardView{}, fmt.Errorf("%w: you have created %d cards in the last hour (limit %d)", ErrCardRateLimited, hourCount, CardMaxPerPersonaPerHour)
	}

	c, err := scanRawCard(tx.QueryRow(ctx, `
		INSERT INTO cards (
			server_id, room_id, kind, title, body, choices, choice_pieces,
			suggest, against,
			owner_persona_id, owner_persona_name, waiting_on_ids,
			level, stopped, state, created_by_kind, created_by_id
		) VALUES ($1,$2,'question',$3,$4,$5,$6,$7,$8,$9,$10,$11::uuid[],$12,$13,'open','persona',$9)
		RETURNING `+cardSelectCols,
		serverID, roomID, title, body, choices, choicePiecesJSON,
		suggest, against,
		p.ID, p.DisplayName, waiters, level, stopped,
	))
	if err != nil {
		return CardView{}, CardView{}, err
	}
	pid := p.ID
	if err := s.recordCardEventTx(ctx, tx, c.id, "persona", &pid, "created", map[string]any{"rev": c.rev}); err != nil {
		return CardView{}, CardView{}, err
	}
	// Persist one privacy-safe notification row per asked person (never copy question text).
	for _, uid := range waiters {
		quiet, qerr := isRoomNotifQuietTx(ctx, tx, uid, roomID, "decision_card", "persona")
		if qerr != nil {
			return CardView{}, CardView{}, qerr
		}
		var nid string
		var createdAt time.Time
		if nerr := tx.QueryRow(ctx, `
			INSERT INTO notifications (user_id, kind, room_id, card_id, body, quiet)
			VALUES ($1, 'decision_card', $2, $3, $4, $5)
			RETURNING id, created_at`,
			uid, roomID, c.id, DecisionCardNotifBody, quiet).Scan(&nid, &createdAt); nerr != nil {
			return CardView{}, CardView{}, nerr
		}
		if outNotifs != nil {
			*outNotifs = append(*outNotifs, CreatedNotification{
				UserID: uid,
				Notification: Notification{
					ID:             nid,
					Kind:           "decision_card",
					ServerID:       serverID,
					RoomID:         roomID,
					RoomName:       roomName,
					RoomVisibility: roomVisibility,
					CardID:         c.id,
					From:           "Chattermax",
					Snippet:        DecisionCardNotifBody,
					Quiet:          quiet,
					CreatedAt:      createdAt,
				},
			})
		}
	}
	now := time.Now()
	hv, err := buildCardView(ctx, tx, c, []CardAnswer{}, false, now)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	pv, err := buildCardView(ctx, tx, c, []CardAnswer{}, true, now)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardView{}, CardView{}, err
	}
	return hv, pv, nil
}

// UpdateCard edits or withdraws a card owned by personaID. Refuses with
// ErrCardAnswering during a running minute (and for edits whenever any answer
// exists) without revealing the answer. Withdrawing a half-answered open card
// is allowed so a card waiting on a second person can never get stuck forever.
func (s *Store) UpdateCard(ctx context.Context, personaID, cardID string, in UpdateCardInput) (CardView, CardView, error) {
	if !isValidUUID(cardID) {
		return CardView{}, CardView{}, ErrCardNotFound
	}
	if err := validateCardPiece(in.Piece); err != nil {
		return CardView{}, CardView{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	defer tx.Rollback(ctx)

	c, err := scanRawCard(tx.QueryRow(ctx, `SELECT `+cardSelectCols+` FROM cards WHERE id = $1 FOR UPDATE`, cardID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardView{}, CardView{}, ErrCardNotFound
	}
	if err != nil {
		return CardView{}, CardView{}, err
	}
	// An agent may change or withdraw only its own cards.
	if c.ownerPersonaID == nil || *c.ownerPersonaID != personaID || c.createdByKind != "persona" || c.createdByID != personaID {
		return CardView{}, CardView{}, ErrCardNotFound
	}
	if err := CheckPersonaCanWriteRoomTx(ctx, tx, c.roomID, personaID); err != nil {
		return CardView{}, CardView{}, err
	}
	if c.notifiedAt != nil || c.state == "withdrawn" {
		return CardView{}, CardView{}, ErrCardLocked
	}
	now := time.Now()
	ansCount := 0
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM card_answers WHERE card_id = $1`, cardID).Scan(&ansCount); err != nil {
		return CardView{}, CardView{}, err
	}
	runningMinute := c.state == "answered" && c.pendingUntil != nil && now.Before(*c.pendingUntil)
	if in.Withdraw {
		if runningMinute {
			return CardView{}, CardView{}, ErrCardAnswering
		}
	} else if ansCount > 0 {
		// Refuse edits while anyone is answering, without leaking
		// who answered or what they chose.
		return CardView{}, CardView{}, ErrCardAnswering
	}

	title := c.title
	body := c.body
	choices := c.choices
	suggest := c.suggest
	against := c.against
	level := c.level
	stopped := c.stopped
	state := c.state
	event := "edited"
	if in.Withdraw {
		state = "withdrawn"
		event = "withdrawn"
	} else {
		if in.Title != nil {
			title = *in.Title
		}
		if in.Text != nil {
			body = *in.Text
		}
		title, body, err = validateCardTitleAndBody(title, body)
		if err != nil {
			return CardView{}, CardView{}, err
		}
		if in.Choices != nil {
			choices, err = validateCardChoices(in.Choices)
			if err != nil {
				return CardView{}, CardView{}, err
			}
		}
		if in.Suggest != nil {
			suggest = *in.Suggest
		}
		if in.Against != nil {
			against = *in.Against
		}
		suggest, against, err = validateCardSuggestAndAgainst(suggest, against, choices)
		if err != nil {
			return CardView{}, CardView{}, err
		}
		if in.Level != nil {
			level = *in.Level
		}
		if in.Stopped != nil {
			stopped = *in.Stopped
		}
		level, stopped, err = validateCardLevelAndStopped(level, stopped)
		if err != nil {
			return CardView{}, CardView{}, err
		}
	}

	c, err = scanRawCard(tx.QueryRow(ctx, `
		UPDATE cards
		SET title = $2, body = $3, choices = $4, suggest = $5, against = $6,
		    level = $7, stopped = $8,
		    state = $9, rev = rev + 1, updated_at = $10, persona_updated_at = $10
		WHERE id = $1
		RETURNING `+cardSelectCols,
		cardID, title, body, choices, suggest, against, level, stopped, state, now,
	))
	if err != nil {
		return CardView{}, CardView{}, err
	}
	pid := personaID
	if err := s.recordCardEventTx(ctx, tx, c.id, "persona", &pid, event, map[string]any{"rev": c.rev}); err != nil {
		return CardView{}, CardView{}, err
	}
	if in.Withdraw {
		// Withdrawn question stops ringing for everyone.
		if _, merr := tx.Exec(ctx, `
			UPDATE notifications
			SET read_at = now()
			WHERE card_id = $1 AND read_at IS NULL`, c.id); merr != nil {
			return CardView{}, CardView{}, merr
		}
	}
	humanAnswers := []CardAnswer{}
	if in.Withdraw && ansCount > 0 {
		humanAnswers, err = loadCardAnswers(ctx, tx, cardID)
		if err != nil {
			return CardView{}, CardView{}, err
		}
	}
	hv, err := buildCardView(ctx, tx, c, humanAnswers, false, now)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	pv, err := buildCardView(ctx, tx, c, []CardAnswer{}, true, now)
	if err != nil {
		return CardView{}, CardView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardView{}, CardView{}, err
	}
	return hv, pv, nil
}

// AnswerCard records a signed-in human's tap on cardID. Enforces room access,
// waiting_on membership, exact rev match, and starts the 60 s undo window when
// the last required person taps.
func (s *Store) AnswerCard(ctx context.Context, userID, cardID string, rev int, choice, note string) (CardView, error) {
	return s.AnswerCardWithSeen(ctx, userID, cardID, rev, choice, note, nil)
}

// AnswerCardWithSeen records a person's tap on a card while refusing to
// silently overwrite an answer made on another device.
//   - seenAnswerAt == nil (legacy client without the field): allowed for a
//     first answer, refused with ErrCardAnswerChanged if the user already has one.
//   - seenAnswerAt != nil: must match "" when no answer exists yet, or the exact
//     UTC RFC3339Nano timestamp of the user's current answer when changing it.
func (s *Store) AnswerCardWithSeen(ctx context.Context, userID, cardID string, rev int, choice, note string, seenAnswerAt *string) (CardView, error) {
	if !isValidUUID(cardID) {
		return CardView{}, ErrCardNotFound
	}
	choice = strings.TrimSpace(choice)
	note = strings.TrimSpace(strings.ReplaceAll(note, "\r\n", "\n"))
	if utf8.RuneCountInString(note) > CardMaxNoteRunes {
		return CardView{}, errBadInput(fmt.Sprintf("note must be %d characters or fewer", CardMaxNoteRunes))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardView{}, err
	}
	defer tx.Rollback(ctx)

	c, err := scanRawCard(tx.QueryRow(ctx, `SELECT `+cardSelectCols+` FROM cards WHERE id = $1 FOR UPDATE`, cardID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardView{}, ErrCardNotFound
	}
	if err != nil {
		return CardView{}, err
	}

	var canRead bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
			WHERE r.id = $1
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
		)`, c.roomID, userID).Scan(&canRead); err != nil {
		return CardView{}, err
	}
	if !canRead {
		return CardView{}, ErrCardNotFound
	}

	isWaiter := false
	for _, wid := range c.waitingOnIDs {
		if wid == userID {
			isWaiter = true
			break
		}
	}
	if !isWaiter {
		return CardView{}, ErrCardForbidden
	}

	answers, err := loadCardAnswers(ctx, tx, cardID)
	if err != nil {
		return CardView{}, err
	}
	now := time.Now()
	if c.state == "withdrawn" || c.notifiedAt != nil {
		hv, berr := buildCardView(ctx, tx, c, answers, false, now)
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardLocked
	}
	if c.pendingUntil != nil && !now.Before(*c.pendingUntil) {
		hv, berr := buildCardView(ctx, tx, c, answers, false, now)
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardLocked
	}
	if rev != c.rev {
		hv, berr := buildCardView(ctx, tx, c, answers, false, now)
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardStaleRev
	}
	var existingAns *CardAnswer
	for i := range answers {
		if answers[i].ByID == userID {
			existingAns = &answers[i]
			break
		}
	}
	if seenAnswerAt == nil {
		if existingAns != nil {
			hv, berr := buildCardView(ctx, tx, c, answers, false, now)
			if berr != nil {
				return CardView{}, berr
			}
			return hv, ErrCardAnswerChanged
		}
	} else if !matchesSeenAnswerAt(*seenAnswerAt, existingAns) {
		hv, berr := buildCardView(ctx, tx, c, answers, false, now)
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardAnswerChanged
	}
	if existingAns != nil && !now.After(existingAns.AnsweredAt) {
		now = existingAns.AnsweredAt.Add(time.Microsecond)
	}

	if strings.EqualFold(choice, "later") {
		return CardView{}, errBadInput(`"Later" is not an answer; leave the card open instead`)
	}
	var ansPieceID *string
	var ansPieceVersion *int
	if choice == "" {
		// Own words without a button choice count as an answer.
		if note == "" {
			return CardView{}, errBadInput("choose a button or write an answer")
		}
	} else {
		validChoice := false
		for _, ch := range c.choices {
			if ch == choice {
				validChoice = true
				break
			}
		}
		if !validChoice {
			return CardView{}, errBadInput("choice must match one of the card's buttons")
		}
		if cp, ok := c.choicePieces[choice]; ok && cp.PieceID != "" && cp.Version > 0 {
			// Verify the choice's piece_id still matches the card's piece.
			if c.pieceID == nil || *c.pieceID != cp.PieceID {
				return CardView{}, errBadInput("choice piece version does not belong to this card's piece")
			}
			pid := cp.PieceID
			ver := cp.Version
			ansPieceID = &pid
			ansPieceVersion = &ver
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO card_answers (card_id, user_id, choice, piece_id, piece_version, note, answered_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (card_id, user_id) DO UPDATE
		SET choice = EXCLUDED.choice, piece_id = EXCLUDED.piece_id, piece_version = EXCLUDED.piece_version,
		    note = EXCLUDED.note, answered_at = EXCLUDED.answered_at`,
		cardID, userID, choice, ansPieceID, ansPieceVersion, note, now); err != nil {
		return CardView{}, err
	}

	answers, err = loadCardAnswers(ctx, tx, cardID)
	if err != nil {
		return CardView{}, err
	}
	answeredBy := map[string]bool{}
	for _, a := range answers {
		answeredBy[a.ByID] = true
	}
	// Waiters who left the room no longer count toward
	// "everybody has answered" so cards cannot get stuck forever.
	_, gone, werr := resolveWaiters(ctx, tx, c.roomID, c.waitingOnIDs)
	if werr != nil {
		return CardView{}, werr
	}
	goneSet := map[string]bool{}
	for _, g := range gone {
		goneSet[g.ID] = true
	}
	presentCount := 0
	allAnswered := true
	for _, wid := range c.waitingOnIDs {
		if goneSet[wid] {
			continue
		}
		presentCount++
		if !answeredBy[wid] {
			allAnswered = false
			break
		}
	}
	if presentCount == 0 {
		// Nobody left + >=1 answer settles normally.
		allAnswered = len(answers) > 0
	}

	newState := "open"
	var pendingUntil *time.Time
	if allAnswered {
		newState = "answered"
		pu := now.Add(CardUndoWindow)
		pendingUntil = &pu
	}

	c, err = scanRawCard(tx.QueryRow(ctx, `
		UPDATE cards
		SET state = $2, pending_until = $3, updated_at = $4
		WHERE id = $1
		RETURNING `+cardSelectCols,
		cardID, newState, pendingUntil, now,
	))
	if err != nil {
		return CardView{}, err
	}
	uid := userID
	if err := s.recordCardEventTx(ctx, tx, c.id, "user", &uid, "answered", map[string]any{"choice": choice, "rev": c.rev}); err != nil {
		return CardView{}, err
	}
	// Answered question stops ringing for this person (other open questions keep ringing).
	if _, merr := tx.Exec(ctx, `
		UPDATE notifications
		SET read_at = now()
		WHERE card_id = $1 AND user_id = $2 AND read_at IS NULL`, c.id, userID); merr != nil {
		return CardView{}, merr
	}
	hv, err := buildCardView(ctx, tx, c, answers, false, now)
	if err != nil {
		return CardView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardView{}, err
	}
	return hv, nil
}

// UndoCardAnswer removes the caller's tap while inside the 60 s undo window.
func (s *Store) UndoCardAnswer(ctx context.Context, userID, cardID string) (CardView, error) {
	return s.UndoCardAnswerWithRev(ctx, userID, cardID, 0, false)
}

// UndoCardAnswerWithRev removes the caller's tap while inside the 60 s undo
// window. When checkRev is true, rev must match the card's current rev. Every
// 409 conflict error returns the current human CardView alongside the error.
func (s *Store) UndoCardAnswerWithRev(ctx context.Context, userID, cardID string, rev int, checkRev bool) (CardView, error) {
	return s.undoCardAnswer(ctx, userID, cardID, rev, checkRev, nil, false)
}

// UndoCardAnswerWithCheck removes the caller's tap while verifying rev and that
// the caller supplied and matched the current answer timestamp. An omitted
// seenAnswerAt when an answer exists is refused with ErrCardUndoReloadRequired
// so an old tab cannot silently wipe another device's answer.
func (s *Store) UndoCardAnswerWithCheck(ctx context.Context, userID, cardID string, rev int, checkRev bool, seenAnswerAt *string) (CardView, error) {
	return s.undoCardAnswer(ctx, userID, cardID, rev, checkRev, seenAnswerAt, true)
}

func (s *Store) undoCardAnswer(ctx context.Context, userID, cardID string, rev int, checkRev bool, seenAnswerAt *string, requireSeen bool) (CardView, error) {
	if !isValidUUID(cardID) {
		return CardView{}, ErrCardNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardView{}, err
	}
	defer tx.Rollback(ctx)

	c, err := scanRawCard(tx.QueryRow(ctx, `SELECT `+cardSelectCols+` FROM cards WHERE id = $1 FOR UPDATE`, cardID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardView{}, ErrCardNotFound
	}
	if err != nil {
		return CardView{}, err
	}

	var canRead bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
			WHERE r.id = $1
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
		)`, c.roomID, userID).Scan(&canRead); err != nil {
		return CardView{}, err
	}
	if !canRead {
		return CardView{}, ErrCardNotFound
	}

	isWaiter := false
	for _, wid := range c.waitingOnIDs {
		if wid == userID {
			isWaiter = true
			break
		}
	}
	if !isWaiter {
		return CardView{}, ErrCardForbidden
	}

	answers, err := loadCardAnswers(ctx, tx, cardID)
	if err != nil {
		return CardView{}, err
	}
	now := time.Now()
	currentView := func() (CardView, error) {
		return buildCardView(ctx, tx, c, answers, false, now)
	}
	if checkRev && rev != c.rev {
		hv, berr := currentView()
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardStaleRev
	}
	if c.state == "withdrawn" {
		hv, berr := currentView()
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardLocked
	}
	if c.notifiedAt != nil || (c.pendingUntil != nil && !now.Before(*c.pendingUntil)) {
		hv, berr := currentView()
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardUndoExpired
	}
	if requireSeen || seenAnswerAt != nil {
		var existingAns *CardAnswer
		for i := range answers {
			if answers[i].ByID == userID {
				existingAns = &answers[i]
				break
			}
		}
		if existingAns == nil {
			hv, berr := currentView()
			if berr != nil {
				return CardView{}, berr
			}
			return hv, ErrCardNoAnswer
		}
		if seenAnswerAt == nil {
			hv, berr := currentView()
			if berr != nil {
				return CardView{}, berr
			}
			return hv, ErrCardUndoReloadRequired
		}
		if !matchesSeenAnswerAt(*seenAnswerAt, existingAns) {
			hv, berr := currentView()
			if berr != nil {
				return CardView{}, berr
			}
			return hv, ErrCardAnswerChanged
		}
	}

	tag, err := tx.Exec(ctx, `DELETE FROM card_answers WHERE card_id = $1 AND user_id = $2`, cardID, userID)
	if err != nil {
		return CardView{}, err
	}
	if tag.RowsAffected() == 0 {
		hv, berr := currentView()
		if berr != nil {
			return CardView{}, berr
		}
		return hv, ErrCardNoAnswer
	}

	c, err = scanRawCard(tx.QueryRow(ctx, `
		UPDATE cards
		SET state = 'open', pending_until = NULL, updated_at = $2
		WHERE id = $1
		RETURNING `+cardSelectCols,
		cardID, now,
	))
	if err != nil {
		return CardView{}, err
	}
	// Taking back an answer makes this person's alert unread again.
	if _, merr := tx.Exec(ctx, `
		UPDATE notifications
		SET read_at = NULL
		WHERE card_id = $1 AND user_id = $2`, c.id, userID); merr != nil {
		return CardView{}, merr
	}
	uid := userID
	if err := s.recordCardEventTx(ctx, tx, c.id, "user", &uid, "undone", map[string]any{"rev": c.rev}); err != nil {
		return CardView{}, err
	}
	answers, err = loadCardAnswers(ctx, tx, cardID)
	if err != nil {
		return CardView{}, err
	}
	hv, err := buildCardView(ctx, tx, c, answers, false, now)
	if err != nil {
		return CardView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardView{}, err
	}
	return hv, nil
}

// ResolveCardForRoomMessage validates that cardID can be linked to a message in
// targetRoomID by either userID or personaID:
//   - card must exist, be on the same chat server, and live in targetRoomID
//     (so a card from a private room never reaches another room, and cross-server
//     cards are always rejected with the exact same error as a missing card).
//   - sender must have access to targetRoomID (and card's room).
//   - targetRoomID must not be paused or read-only/people-only for card talk
//     (checked only AFTER verifying the sender can access the room and card, so
//     unauthorized callers never learn whether a card exists).
func (s *Store) ResolveCardForRoomMessage(ctx context.Context, targetRoomID, cardID, userID, personaID string) (AboutCardRef, error) {
	if !isValidUUID(targetRoomID) || !isValidUUID(cardID) {
		return AboutCardRef{}, ErrCardNotFound
	}
	room, err := s.GetRoom(ctx, targetRoomID)
	if err != nil {
		return AboutCardRef{}, ErrCardNotFound
	}
	if userID != "" {
		ok, aerr := s.UserCanAccessRoom(ctx, room.ID, userID)
		if aerr != nil || !ok {
			return AboutCardRef{}, ErrCardNotFound
		}
	} else if personaID != "" {
		ok, aerr := s.PersonaCanAccessRoom(ctx, personaID, room.ID)
		if aerr != nil || !ok {
			return AboutCardRef{}, ErrCardNotFound
		}
	} else {
		return AboutCardRef{}, ErrCardNotFound
	}
	var (
		ref      AboutCardRef
		serverID string
		roomID   string
	)
	err = s.pool.QueryRow(ctx, `
		SELECT id::text, server_id::text, room_id::text, title,
		       COALESCE(owner_persona_id::text, ''), COALESCE(owner_persona_name, '')
		FROM cards
		WHERE id = $1::uuid`, cardID,
	).Scan(&ref.ID, &serverID, &roomID, &ref.Title, &ref.OwnerPersonaID, &ref.OwnerName)
	if errors.Is(err, pgx.ErrNoRows) {
		return AboutCardRef{}, ErrCardNotFound
	}
	if err != nil {
		return AboutCardRef{}, err
	}
	if serverID != room.ServerID || roomID != room.ID {
		return AboutCardRef{}, ErrCardNotFound
	}
	if room.WorkingPaused {
		return AboutCardRef{}, ErrCardRoomPaused
	}
	if room.PeopleOnly {
		return AboutCardRef{}, ErrCardRoomReadOnly
	}
	if personaID != "" {
		if err := s.CheckPersonaCanWriteRoom(ctx, room.ID, personaID); err != nil {
			return AboutCardRef{}, ErrCardRoomReadOnly
		}
	}
	return ref, nil
}

// GetCardForUser returns a card visible to userID, or ErrCardNotFound.
func (s *Store) GetCardForUser(ctx context.Context, userID, cardID string) (CardView, error) {
	if !isValidUUID(cardID) {
		return CardView{}, ErrCardNotFound
	}
	c, err := scanRawCard(s.pool.QueryRow(ctx, `SELECT `+cardSelectCols+` FROM cards WHERE id = $1`, cardID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardView{}, ErrCardNotFound
	}
	if err != nil {
		return CardView{}, err
	}
	ok, err := s.UserCanAccessRoom(ctx, c.roomID, userID)
	if err != nil || !ok {
		return CardView{}, ErrCardNotFound
	}
	answers, err := loadCardAnswers(ctx, s.pool, cardID)
	if err != nil {
		return CardView{}, err
	}
	return buildCardView(ctx, s.pool, c, answers, false, time.Now())
}

// ListCardsForUser returns cards in roomID visible to userID.
func (s *Store) ListCardsForUser(ctx context.Context, userID, roomID string, limit int) ([]CardView, error) {
	if !isValidUUID(roomID) {
		return nil, ErrCardNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCardNotFound
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT `+cardSelectCols+` FROM cards WHERE room_id = $1 ORDER BY created_at DESC LIMIT $2`, roomID, limit)
	if err != nil {
		return nil, err
	}
	var raw []rawCard
	for rows.Next() {
		c, err := scanRawCard(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]CardView, 0, len(raw))
	for _, c := range raw {
		answers, err := loadCardAnswers(ctx, s.pool, c.id)
		if err != nil {
			return nil, err
		}
		v, err := buildCardView(ctx, s.pool, c, answers, false, now)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// GetCardForPersona returns a card in a room granted to personaID. Pending or
// partial answers are hidden until the 60 s undo window passes.
func (s *Store) GetCardForPersona(ctx context.Context, personaID, cardID string) (CardView, error) {
	if !isValidUUID(cardID) {
		return CardView{}, ErrCardNotFound
	}
	c, err := scanRawCard(s.pool.QueryRow(ctx, `SELECT `+cardSelectCols+` FROM cards WHERE id = $1`, cardID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardView{}, ErrCardNotFound
	}
	if err != nil {
		return CardView{}, err
	}
	ok, err := s.PersonaCanAccessRoom(ctx, personaID, c.roomID)
	if err != nil || !ok {
		return CardView{}, ErrCardNotFound
	}
	answers, err := loadCardAnswers(ctx, s.pool, cardID)
	if err != nil {
		return CardView{}, err
	}
	return buildCardView(ctx, s.pool, c, answers, true, time.Now())
}

// ListCardsForPersona returns cards in rooms granted to personaID (optionally
// filtered to roomID). Pending or partial answers are hidden.
func (s *Store) ListCardsForPersona(ctx context.Context, personaID, roomID string, limit int) ([]CardView, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var rows pgx.Rows
	var err error
	if roomID != "" {
		if !isValidUUID(roomID) {
			return nil, ErrCardNotFound
		}
		ok, aerr := s.PersonaCanAccessRoom(ctx, personaID, roomID)
		if aerr != nil {
			return nil, aerr
		}
		if !ok {
			return nil, ErrCardNotFound
		}
		rows, err = s.pool.Query(ctx, `
			SELECT `+cardSelectCols+` FROM cards
			WHERE room_id = $1
			ORDER BY created_at DESC LIMIT $2`, roomID, limit)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT `+cardSelectCols+` FROM cards c
			WHERE EXISTS (SELECT 1 FROM persona_room_grants g WHERE g.persona_id = $1 AND g.room_id = c.room_id)
			ORDER BY c.created_at DESC LIMIT $2`, personaID, limit)
	}
	if err != nil {
		return nil, err
	}
	var raw []rawCard
	for rows.Next() {
		c, err := scanRawCard(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]CardView, 0, len(raw))
	for _, c := range raw {
		answers, err := loadCardAnswers(ctx, s.pool, c.id)
		if err != nil {
			return nil, err
		}
		v, err := buildCardView(ctx, s.pool, c, answers, true, now)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// RunCardWakePass atomically wakes settled cards whose 60 s undo window has
// elapsed. Each card runs in its own transaction with FOR UPDATE SKIP LOCKED so
// concurrent loops or restarts never wake twice or drop a wake.
func (s *Store) RunCardWakePass(ctx context.Context, now time.Time) ([]CardWakeResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	// Step A1: auto-withdraw open cards with NO answers when nobody asked is left.
	results := s.autoWithdrawMissingAllWaiters(ctx, now)

	// Step A2: settle open cards with >=1 answer when
	// all remaining present waiters have answered (or nobody is left).
	s.settleCardsMissingWaiters(ctx, now)

	// Step B: wake settled cards whose 60 s undo window has elapsed.
	// Pick up quiet rooms too (people_only, read/react grants, passive) so
	// wakeOneCard settles them quietly without firing a delayed wake later.
	rows, err := s.pool.Query(ctx, `
		SELECT c.id FROM cards c
		WHERE c.state = 'answered' AND c.pending_until <= $1 AND c.notified_at IS NULL
		ORDER BY c.pending_until ASC
		LIMIT 25`, now)
	if err != nil {
		return results, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return results, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return results, err
	}

	for _, id := range ids {
		res, ok, werr := s.wakeOneCard(ctx, id, now)
		if werr != nil {
			// Log and keep going so one bad card never stalls every card behind it.
			log.Printf("card wake %s: %v", id, werr)
			continue
		}
		if ok {
			results = append(results, res)
		}
	}
	return results, nil
}

func (s *Store) autoWithdrawMissingAllWaiters(ctx context.Context, now time.Time) []CardWakeResult {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id FROM cards c
		WHERE c.state = 'open'
		  AND c.notified_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM card_answers a WHERE a.card_id = c.id)
		  AND NOT EXISTS (
		    SELECT 1 FROM unnest(c.waiting_on_ids) AS wid
		    WHERE EXISTS (
		      SELECT 1 FROM rooms r
		      JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = wid
		      WHERE r.id = c.room_id
		        AND (r.visibility = 'public'
		             OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = wid))
		    )
		  )
		ORDER BY c.updated_at ASC
		LIMIT 25`)
	if err != nil {
		log.Printf("card auto-withdraw scan: %v", err)
		return nil
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	var results []CardWakeResult
	for _, id := range ids {
		res, ok, werr := s.withdrawOneOrphanCard(ctx, id, now)
		if werr != nil {
			log.Printf("card auto-withdraw %s: %v", id, werr)
			continue
		}
		if ok {
			results = append(results, res)
		}
	}
	return results
}

func (s *Store) withdrawOneOrphanCard(ctx context.Context, cardID string, now time.Time) (CardWakeResult, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	defer tx.Rollback(ctx)

	c, err := scanRawCard(tx.QueryRow(ctx, `
		SELECT `+cardSelectCols+` FROM cards
		WHERE id = $1 AND state = 'open' AND notified_at IS NULL
		FOR UPDATE SKIP LOCKED`, cardID))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardWakeResult{}, false, nil
	}
	if err != nil {
		return CardWakeResult{}, false, err
	}
	var ansCount int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM card_answers WHERE card_id = $1`, c.id).Scan(&ansCount); err != nil {
		return CardWakeResult{}, false, err
	}
	if ansCount > 0 {
		return CardWakeResult{}, false, nil
	}
	waiters, gone, werr := resolveWaiters(ctx, tx, c.roomID, c.waitingOnIDs)
	if werr != nil || len(gone) < len(waiters) {
		return CardWakeResult{}, false, werr
	}

	wakeStatus := "sent"
	var targetPersonaID string
	var personaPaused bool
	if c.ownerPersonaID == nil {
		wakeStatus = "persona_deleted"
	} else {
		targetPersonaID = *c.ownerPersonaID
		var personaExists, inRoom, hasActiveKey bool
		if qerr := tx.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active'),
				EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active' AND paused = true),
				EXISTS (SELECT 1 FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2),
				EXISTS (SELECT 1 FROM persona_keys WHERE persona_id = $1 AND revoked_at IS NULL)`,
			targetPersonaID, c.roomID).Scan(&personaExists, &personaPaused, &inRoom, &hasActiveKey); qerr != nil {
			return CardWakeResult{}, false, qerr
		}
		switch {
		case !personaExists:
			wakeStatus = "persona_deleted"
		case !inRoom:
			wakeStatus = "persona_removed"
		case !hasActiveKey:
			wakeStatus = "key_revoked"
		}
	}

	var wakeMsg *Message
	var wakeMsgID *string
	if wakeStatus == "sent" {
		body := fmt.Sprintf("Card withdrawn: %q (card %s). nobody who was asked is here any more.", c.title, c.id)
		q := `
			WITH ins AS (
				INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sender_system, system_target_persona_id, suppressed_addressing, body)
				VALUES ($1, NULL, $2, true, $2, $3, $4)
				RETURNING ` + messageReturningCols + `
			)
			SELECT ` + resolvedCols + `
			FROM ins m ` + resolvedJoins
		m, merr := scanMessage(tx.QueryRow(ctx, q, c.roomID, targetPersonaID, personaPaused, body))
		if merr != nil {
			return CardWakeResult{}, false, fmt.Errorf("insert card withdraw wake message: %w", merr)
		}
		if !personaPaused {
			m.Addressed = []string{targetPersonaID}
		}
		wakeMsg = &m
		mid := m.ID
		wakeMsgID = &mid
	}

	c, err = scanRawCard(tx.QueryRow(ctx, `
		UPDATE cards
		SET state = 'withdrawn', rev = rev + 1, notified_at = $2,
		    wake_status = $3, wake_message_id = $4,
		    updated_at = $2, persona_updated_at = $2
		WHERE id = $1
		RETURNING `+cardSelectCols,
		c.id, now, wakeStatus, wakeMsgID,
	))
	if err != nil {
		return CardWakeResult{}, false, err
	}
	if err := s.recordCardEventTx(ctx, tx, c.id, "system", nil, "withdrawn", map[string]any{"reason": "nobody_left", "rev": c.rev}); err != nil {
		return CardWakeResult{}, false, err
	}
	if _, merr := tx.Exec(ctx, `
		UPDATE notifications
		SET read_at = now()
		WHERE card_id = $1 AND read_at IS NULL`, c.id); merr != nil {
		return CardWakeResult{}, false, merr
	}
	ev := "wake_sent"
	if wakeStatus != "sent" {
		ev = "wake_failed"
	}
	if err := s.recordCardEventTx(ctx, tx, c.id, "system", nil, ev, map[string]any{"status": wakeStatus}); err != nil {
		return CardWakeResult{}, false, err
	}
	hv, err := buildCardView(ctx, tx, c, []CardAnswer{}, false, now)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	pv, err := buildCardView(ctx, tx, c, []CardAnswer{}, true, now)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardWakeResult{}, false, err
	}
	return CardWakeResult{
		RoomID:      c.roomID,
		PersonaID:   targetPersonaID,
		WakeMessage: wakeMsg,
		HumanCard:   hv,
		PersonaCard: pv,
	}, true, nil
}

func (s *Store) settleCardsMissingWaiters(ctx context.Context, now time.Time) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id FROM cards c
		WHERE c.state = 'open'
		  AND c.notified_at IS NULL
		  AND EXISTS (SELECT 1 FROM card_answers a WHERE a.card_id = c.id)
		  AND NOT EXISTS (
		    SELECT 1 FROM unnest(c.waiting_on_ids) AS wid
		    WHERE EXISTS (
		      SELECT 1 FROM rooms r
		      JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = wid
		      WHERE r.id = c.room_id
		        AND (r.visibility = 'public'
		             OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = wid))
		    )
		    AND NOT EXISTS (
		      SELECT 1 FROM card_answers a WHERE a.card_id = c.id AND a.user_id = wid
		    )
		  )
		ORDER BY c.updated_at ASC
		LIMIT 25`)
	if err != nil {
		log.Printf("card settle scan: %v", err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		tx, berr := s.pool.Begin(ctx)
		if berr != nil {
			continue
		}
		c, serr := scanRawCard(tx.QueryRow(ctx, `
			SELECT `+cardSelectCols+` FROM cards
			WHERE id = $1 AND state = 'open' AND notified_at IS NULL
			FOR UPDATE SKIP LOCKED`, id))
		if serr != nil {
			_ = tx.Rollback(ctx)
			continue
		}
		answers, aerr := loadCardAnswers(ctx, tx, c.id)
		if aerr != nil || len(answers) == 0 {
			_ = tx.Rollback(ctx)
			continue
		}
		_, gone, werr := resolveWaiters(ctx, tx, c.roomID, c.waitingOnIDs)
		if werr != nil || len(gone) == 0 {
			_ = tx.Rollback(ctx)
			continue
		}
		goneSet := map[string]bool{}
		for _, g := range gone {
			goneSet[g.ID] = true
		}
		answeredBy := map[string]bool{}
		for _, a := range answers {
			answeredBy[a.ByID] = true
		}
		presentCount := 0
		allAnswered := true
		for _, wid := range c.waitingOnIDs {
			if goneSet[wid] {
				continue
			}
			presentCount++
			if !answeredBy[wid] {
				allAnswered = false
				break
			}
		}
		if (presentCount == 0 && len(answers) > 0) || (presentCount > 0 && allAnswered) {
			pu := now.Add(CardUndoWindow)
			if _, uerr := tx.Exec(ctx, `
				UPDATE cards SET state = 'answered', pending_until = $2, updated_at = $3
				WHERE id = $1`, c.id, pu, now); uerr == nil {
				_ = tx.Commit(ctx)
				continue
			}
		}
		_ = tx.Rollback(ctx)
	}
}

func (s *Store) wakeOneCard(ctx context.Context, cardID string, now time.Time) (CardWakeResult, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	defer tx.Rollback(ctx)

	c, err := scanRawCard(tx.QueryRow(ctx, `
		SELECT `+cardSelectCols+`
		FROM cards
		WHERE id = $1 AND state = 'answered' AND pending_until <= $2 AND notified_at IS NULL
		FOR UPDATE SKIP LOCKED`, cardID, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return CardWakeResult{}, false, nil
	}
	if err != nil {
		return CardWakeResult{}, false, err
	}

	wakeStatus := "sent"
	var targetPersonaID string
	var personaPaused bool
	if c.ownerPersonaID == nil {
		wakeStatus = "persona_deleted"
	} else {
		targetPersonaID = *c.ownerPersonaID
		var personaExists, inRoom, hasActiveKey, peopleOnly bool
		var personaPolicy, writeMode string
		var grantPolicy *string
		err = tx.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active'),
				EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active' AND paused = true),
				EXISTS (SELECT 1 FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2),
				EXISTS (SELECT 1 FROM persona_keys WHERE persona_id = $1 AND revoked_at IS NULL),
				COALESCE((SELECT people_only FROM rooms WHERE id = $2), false),
				COALESCE((SELECT write_mode FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2), 'write'),
				COALESCE((SELECT respond_policy FROM personas WHERE id = $1 AND status = 'active'), 'mentioned'),
				(SELECT respond_policy FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2)`,
			targetPersonaID, c.roomID).Scan(&personaExists, &personaPaused, &inRoom, &hasActiveKey, &peopleOnly, &writeMode, &personaPolicy, &grantPolicy)
		if err != nil {
			return CardWakeResult{}, false, err
		}
		switch {
		case !personaExists:
			wakeStatus = "persona_deleted"
		case !inRoom:
			wakeStatus = "persona_removed"
		case !hasActiveKey:
			wakeStatus = "key_revoked"
		case EffectiveWriteMode(peopleOnly, writeMode) != "write" || EffectiveRespondPolicy(personaPolicy, grantPolicy) == "passive":
			wakeStatus = "quiet_passive"
		}
	}

	var wakeMsg *Message
	var wakeMsgID *string
	if wakeStatus == "sent" {
		// Server-authored wake notice: carries only card id + title;
		// the agent must call chattermax_card_read to read the authoritative answers.
		// A paused persona skips addressed here (quiet line on next real wake),
		// while a stopped/paused room still wakes a non-paused persona.
		body := fmt.Sprintf("Card answered: %q (card %s). Use chattermax_card_read to read the answers.", c.title, c.id)
		// Keep sender_persona_id non-null alongside sender_system=true so older
		// binaries (Release 8+) still load channels holding answered cards cleanly.
		q := `
			WITH ins AS (
				INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sender_system, system_target_persona_id, suppressed_addressing, body)
				VALUES ($1, NULL, $2, true, $2, $3, $4)
				RETURNING ` + messageReturningCols + `
			)
			SELECT ` + resolvedCols + `
			FROM ins m ` + resolvedJoins
		m, merr := scanMessage(tx.QueryRow(ctx, q, c.roomID, targetPersonaID, personaPaused, body))
		if merr != nil {
			return CardWakeResult{}, false, fmt.Errorf("insert card wake message: %w", merr)
		}
		if !personaPaused {
			m.Addressed = []string{targetPersonaID}
		}
		if nameRows, nerr := tx.Query(ctx, `
			SELECT u.display_name
			FROM card_answers a
			JOIN users u ON u.id = a.user_id
			WHERE a.card_id = $1
			ORDER BY a.answered_at ASC`, c.id); nerr == nil {
			var names []string
			for nameRows.Next() {
				var nm string
				if nameRows.Scan(&nm) == nil && strings.TrimSpace(nm) != "" {
					names = append(names, strings.TrimSpace(nm))
				}
			}
			nameRows.Close()
			m.HumanBody = formatCardAnsweredHumanBody(names, c.title)
		} else {
			m.HumanBody = formatCardAnsweredHumanBody(nil, c.title)
		}
		wakeMsg = &m
		mid := m.ID
		wakeMsgID = &mid
	}

	c, err = scanRawCard(tx.QueryRow(ctx, `
		UPDATE cards
		SET notified_at = $2, wake_status = $3, wake_message_id = $4, updated_at = $2, persona_updated_at = $2
		WHERE id = $1
		RETURNING `+cardSelectCols,
		c.id, now, wakeStatus, wakeMsgID,
	))
	if err != nil {
		return CardWakeResult{}, false, err
	}

	ev := "wake_sent"
	if wakeStatus != "sent" && wakeStatus != "quiet_passive" {
		ev = "wake_failed"
	}
	if err := s.recordCardEventTx(ctx, tx, c.id, "system", nil, ev, map[string]any{"status": wakeStatus}); err != nil {
		return CardWakeResult{}, false, err
	}
	answers, err := loadCardAnswers(ctx, tx, c.id)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	hv, err := buildCardView(ctx, tx, c, answers, false, now)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	pv, err := buildCardView(ctx, tx, c, answers, true, now)
	if err != nil {
		return CardWakeResult{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CardWakeResult{}, false, err
	}
	return CardWakeResult{
		RoomID:      c.roomID,
		PersonaID:   targetPersonaID,
		WakeMessage: wakeMsg,
		HumanCard:   hv,
		PersonaCard: pv,
	}, true, nil
}

var cardAnsweredBodyRe = regexp.MustCompile(`^Card answered: ("(?:\\.|[^"\\])*") \(card ([0-9a-fA-F-]{36})\)\. Use chattermax_card_read to read the answers\.$`)

func parseCardAnsweredNotice(body string) (title, cardID string, ok bool) {
	m := cardAnsweredBodyRe.FindStringSubmatch(strings.TrimSpace(body))
	if len(m) != 3 {
		return "", "", false
	}
	unq, err := strconv.Unquote(m[1])
	if err != nil {
		return "", "", false
	}
	return unq, m[2], true
}

func formatCardAnsweredHumanBody(names []string, title string) string {
	switch len(names) {
	case 0:
		return "Answered: " + title
	case 1:
		return names[0] + " answered: " + title
	case 2:
		return names[0] + " and " + names[1] + " answered: " + title
	default:
		return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1] + " answered: " + title
	}
}

// attachCardAnsweredHumanBody fills HumanBody on server-authored card-answered
// system notices (including older stored rows) while leaving Body untouched
// for agents on the wire.
func (s *Store) attachCardAnsweredHumanBody(ctx context.Context, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	type parsed struct {
		idx   int
		title string
		cid   string
	}
	var hits []parsed
	var cardIDs []string
	seen := map[string]bool{}
	for i := range msgs {
		if !msgs[i].SystemNotice && msgs[i].SenderKind != "system" {
			continue
		}
		title, cid, ok := parseCardAnsweredNotice(msgs[i].Body)
		if !ok {
			continue
		}
		hits = append(hits, parsed{idx: i, title: title, cid: cid})
		if !seen[cid] {
			seen[cid] = true
			cardIDs = append(cardIDs, cid)
		}
	}
	if len(hits) == 0 {
		return nil
	}
	namesByCard := map[string][]string{}
	rows, err := s.pool.Query(ctx, `
		SELECT a.card_id::text, u.display_name
		FROM card_answers a
		JOIN users u ON u.id = a.user_id
		WHERE a.card_id = ANY($1::uuid[])
		ORDER BY a.answered_at ASC`, cardIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, nm string
		if err := rows.Scan(&cid, &nm); err != nil {
			return err
		}
		if nm = strings.TrimSpace(nm); nm != "" {
			namesByCard[cid] = append(namesByCard[cid], nm)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, h := range hits {
		msgs[h.idx].HumanBody = formatCardAnsweredHumanBody(namesByCard[h.cid], h.title)
	}
	return nil
}
