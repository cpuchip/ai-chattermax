package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// DecisionCardNotifBody is the privacy-safe alert text for waiting decision cards.
	// Question text is intentionally never copied into notifications.
	DecisionCardNotifBody = "A decision is waiting for you"
)

var (
	ErrRoomNotifNotFound = errors.New("room not found")
	ErrRoomNotifBadMode  = errors.New("mode must be called or silent")
)

// Notification is a mention alert for a human, resolved for rendering.
type Notification struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"`
	ServerID       string     `json:"serverId,omitempty"`
	RoomID         string     `json:"roomId"`
	RoomName       string     `json:"roomName"`
	RoomVisibility string     `json:"roomVisibility,omitempty"`
	CardID         string     `json:"cardId,omitempty"`
	CardTitle      string     `json:"cardTitle,omitempty"`
	TaskID         string     `json:"taskId,omitempty"`
	MessageID      string     `json:"messageId"`
	ThreadRootID   string     `json:"threadRootId,omitempty"`
	From           string     `json:"from"`
	Snippet        string     `json:"snippet"`
	Quiet          bool       `json:"quiet,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	ReadAt         *time.Time `json:"readAt,omitempty"`
}

// CreatedNotification pairs a persisted notification with its recipient so HTTP
// handlers can push a live frame after transaction commit.
type CreatedNotification struct {
	UserID       string
	Notification Notification
}

// RoomNotificationPref is a user's bell setting for one room.
type RoomNotificationPref struct {
	RoomID   string `json:"roomId"`
	RoomKind string `json:"roomKind"`
	Mode     string `json:"mode"`
	Summary  string `json:"summary"`
}

// TruncateRunes shortens s to at most max Unicode runes without splitting a character.
func TruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// RoomNotifSummary describes in one plain sentence what rings in a room now.
func RoomNotifSummary(roomKind, mode string) string {
	if mode == "silent" {
		return "Nothing rings in this room. Decision cards still appear in Alerts without a number."
	}
	if roomKind == "working" {
		return "Rings when a person calls you or a decision card waits on you. Agents and thread replies stay silent."
	}
	return "Rings when you are called, in threads you joined, and on decision cards or tasks."
}

// isRoomNotifQuietTx computes whether a notification of kind from senderKind
// should be silent on the bell for userID in roomID.
func isRoomNotifQuietTx(ctx context.Context, q cardQueryer, userID, roomID, kind, senderKind string) (bool, error) {
	if kind == "room_resting" {
		return true, nil
	}
	var roomKind, mode string
	var workingPaused bool
	err := q.QueryRow(ctx, `
		SELECT r.room_kind, r.working_paused, COALESCE(p.mode, '')
		FROM rooms r
		LEFT JOIN room_notification_prefs p ON p.room_id = r.id AND p.user_id = $2
		WHERE r.id = $1`, roomID, userID).Scan(&roomKind, &workingPaused, &mode)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if mode == "silent" {
		return true, nil
	}
	if roomKind == "working" {
		if workingPaused && kind == "decision_card" {
			// While a stop stands, new questions stay silent (Alerts line only, no bell/count).
			return true, nil
		}
		switch kind {
		case "decision_card":
			return false, nil
		case "mention", "task_asked":
			isHuman := senderKind == "human" || senderKind == "user"
			return !isHuman, nil
		case "thread":
			return true, nil
		default:
			return false, nil
		}
	}
	return false, nil
}

// IsRoomNotifQuiet reports whether a notification should be silent on the bell.
func (s *Store) IsRoomNotifQuiet(ctx context.Context, userID, roomID, kind, senderKind string) (bool, error) {
	return isRoomNotifQuietTx(ctx, s.pool, userID, roomID, kind, senderKind)
}

// GetRoomNotificationPref returns userID's notification setting for roomID,
// returning ErrRoomNotifNotFound if the user cannot access the room.
func (s *Store) GetRoomNotificationPref(ctx context.Context, userID, roomID string) (RoomNotificationPref, error) {
	if !isValidUUID(userID) || !isValidUUID(roomID) {
		return RoomNotificationPref{}, ErrRoomNotifNotFound
	}
	var roomKind, mode string
	err := s.pool.QueryRow(ctx, `
		SELECT r.room_kind, COALESCE(p.mode, 'called')
		FROM rooms r
		JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
		LEFT JOIN room_notification_prefs p ON p.room_id = r.id AND p.user_id = $2
		WHERE r.id = $1
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))`,
		roomID, userID).Scan(&roomKind, &mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoomNotificationPref{}, ErrRoomNotifNotFound
	}
	if err != nil {
		return RoomNotificationPref{}, err
	}
	if mode != "silent" {
		mode = "called"
	}
	return RoomNotificationPref{
		RoomID:   roomID,
		RoomKind: roomKind,
		Mode:     mode,
		Summary:  RoomNotifSummary(roomKind, mode),
	}, nil
}

// SetRoomNotificationPref updates userID's notification mode ("called" or "silent")
// for roomID after checking room access.
func (s *Store) SetRoomNotificationPref(ctx context.Context, userID, roomID, mode string) (RoomNotificationPref, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "called"
	}
	if mode != "called" && mode != "silent" {
		return RoomNotificationPref{}, ErrRoomNotifBadMode
	}
	if !isValidUUID(userID) || !isValidUUID(roomID) {
		return RoomNotificationPref{}, ErrRoomNotifNotFound
	}
	var roomKind string
	err := s.pool.QueryRow(ctx, `
		SELECT r.room_kind
		FROM rooms r
		JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
		WHERE r.id = $1
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))`,
		roomID, userID).Scan(&roomKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return RoomNotificationPref{}, ErrRoomNotifNotFound
	}
	if err != nil {
		return RoomNotificationPref{}, err
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO room_notification_prefs (user_id, room_id, mode, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (user_id, room_id)
		DO UPDATE SET mode = EXCLUDED.mode, updated_at = EXCLUDED.updated_at`,
		userID, roomID, mode); err != nil {
		return RoomNotificationPref{}, err
	}
	return RoomNotificationPref{
		RoomID:   roomID,
		RoomKind: roomKind,
		Mode:     mode,
		Summary:  RoomNotifSummary(roomKind, mode),
	}, nil
}

// MembersForRoom returns the server members who currently have access to the
// room (for private rooms, only room_members).
func (s *Store) MembersForRoom(ctx context.Context, roomID string) ([]Member, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.display_name, COALESCE(u.avatar_url,''), m.role
		FROM rooms r
		JOIN server_members m ON m.server_id = r.server_id
		JOIN users u          ON u.id = m.user_id
		WHERE r.id = $1
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = u.id))
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 WHEN 'moderator' THEN 2 ELSE 3 END, u.display_name`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.DisplayName, &m.AvatarURL, &m.Role); err != nil {
			return nil, err
		}
		m.AvatarURL = SanitizeAvatarURL(m.AvatarURL)
		out = append(out, m)
	}
	return out, rows.Err()
}

// UserIsRoomAdmin reports whether the user is owner/admin of the room's server
// and has access to the room (including membership for private rooms).
func (s *Store) UserIsRoomAdmin(ctx context.Context, roomID, userID string) (bool, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(userID) {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM rooms r
			JOIN server_members m ON m.server_id = r.server_id
			WHERE r.id = $1 AND m.user_id = $2 AND m.role IN ('owner','admin')
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
		)`, roomID, userID).Scan(&ok)
	return ok, err
}

var mentionToken = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_.-])@([\p{L}\p{N}_.-]+)`)

// resolveMentionTokens extracts @tokens from body, preferring an exact
// untrimmed match in known before stripping trailing '.', '-', or '_'
// punctuation one character at a time (e.g. "Thanks @Quill." -> "quill", while
// a slug ending with '_' still matches untrimmed first).
func resolveMentionTokens(body string, known map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, m := range mentionToken.FindAllStringSubmatch(body, -1) {
		raw := strings.ToLower(m[1])
		for t := raw; len(t) > 0; {
			if known[t] {
				out[t] = true
				break
			}
			last := t[len(t)-1]
			if last != '.' && last != '-' && last != '_' {
				break
			}
			t = t[:len(t)-1]
		}
	}
	return out
}

// MentionedUserIDs resolves the @tokens in a body against a member list. A
// token matches a member when it equals (case-insensitively) the display name,
// the display name with spaces stripped, or — when unique among members — the
// display name's first word. The sender never mentions themselves.
func MentionedUserIDs(body, senderID string, members []Member) []string {
	if !strings.Contains(body, "@") {
		return nil
	}
	// First-word collision counting so "@michael" stays unambiguous.
	firstCount := map[string]int{}
	for _, m := range members {
		fw := strings.ToLower(strings.Fields(m.DisplayName + " ")[0])
		if fw != "" {
			firstCount[fw]++
		}
	}
	known := map[string]bool{}
	for _, m := range members {
		dn := strings.ToLower(m.DisplayName)
		if dn != "" {
			known[dn] = true
			known[strings.ReplaceAll(dn, " ", "")] = true
		}
		first := strings.ToLower(strings.Fields(m.DisplayName + " ")[0])
		if first != "" && firstCount[first] == 1 {
			known[first] = true
		}
	}
	tokens := resolveMentionTokens(body, known)
	if len(tokens) == 0 {
		return nil
	}
	var out []string
	for _, m := range members {
		if m.UserID == senderID {
			continue
		}
		dn := strings.ToLower(m.DisplayName)
		nospace := strings.ReplaceAll(dn, " ", "")
		first := strings.ToLower(strings.Fields(m.DisplayName + " ")[0])
		if tokens[dn] || tokens[nospace] || (first != "" && firstCount[first] == 1 && tokens[first]) {
			out = append(out, m.UserID)
		}
	}
	return out
}

// containsSpacedMention reports whether body contains "@<phrase>" preceded by
// start-of-string or a non-identifier rune, and followed by end-of-string or a
// non-identifier rune (case-insensitive). Allows matching multi-word names such
// as "@DM Assistant".
func containsSpacedMention(lowerBody, lowerPhrase string) bool {
	if lowerPhrase == "" || !strings.Contains(lowerPhrase, " ") {
		return false
	}
	needle := "@" + lowerPhrase
	isWord := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
	}
	for off := 0; off < len(lowerBody); {
		idx := strings.Index(lowerBody[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		end := pos + len(needle)
		beforeOK := pos == 0 || !isWord(lowerBody[pos-1])
		afterOK := end == len(lowerBody) || !isWord(lowerBody[end])
		if beforeOK && afterOK {
			return true
		}
		off = pos + 1
	}
	return false
}

// MentionedPersonaIDs resolves unambiguous @mentions in body against the
// personas granted to a room (and any cast members voiced by them).
func MentionedPersonaIDs(body, senderID string, personas []Persona, cast []SubPersona) []string {
	ids, _ := ResolvePersonaMentions(body, senderID, personas, cast)
	return ids
}

// ResolvePersonaMentions resolves @mentions in body against room personas and
// cast members. Matches by slug (always unique), display name (with or without
// spaces), unique first word, or cast display name. If a @display-name matches
// more than one persona in the room, neither is woken and the ambiguous name is
// returned so the server can inform the sender. The sender never addresses itself.
func ResolvePersonaMentions(body, senderID string, personas []Persona, cast []SubPersona) (addressed []string, ambiguous []string) {
	lowerBody := strings.ToLower(body)
	if !strings.Contains(lowerBody, "@") {
		return nil, nil
	}
	firstCount := map[string]int{}
	nameCount := map[string]int{}
	nospaceCount := map[string]int{}
	for _, p := range personas {
		dn := strings.ToLower(strings.TrimSpace(p.DisplayName))
		if dn != "" {
			nameCount[dn]++
			nospaceCount[strings.ReplaceAll(dn, " ", "")]++
		}
		fw := strings.ToLower(strings.Fields(p.DisplayName + " ")[0])
		if fw != "" {
			firstCount[fw]++
		}
	}
	known := map[string]bool{}
	for _, p := range personas {
		if slug := strings.ToLower(strings.TrimSpace(p.Slug)); slug != "" {
			known[slug] = true
		}
		if dn := strings.ToLower(strings.TrimSpace(p.DisplayName)); dn != "" {
			known[dn] = true
			known[strings.ReplaceAll(dn, " ", "")] = true
		}
		if fw := strings.ToLower(strings.Fields(p.DisplayName + " ")[0]); fw != "" && firstCount[fw] == 1 {
			known[fw] = true
		}
	}
	for _, sp := range cast {
		if dn := strings.ToLower(strings.TrimSpace(sp.DisplayName)); dn != "" {
			known[dn] = true
			known[strings.ReplaceAll(dn, " ", "")] = true
		}
	}
	tokens := resolveMentionTokens(body, known)
	seen := map[string]bool{}
	ambSeen := map[string]bool{}
	add := func(id string) {
		if id == "" || id == senderID || seen[id] {
			return
		}
		seen[id] = true
		addressed = append(addressed, id)
	}
	addAmb := func(name string) {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || ambSeen[key] {
			return
		}
		ambSeen[key] = true
		ambiguous = append(ambiguous, strings.TrimSpace(name))
	}
	for _, p := range personas {
		dn := strings.ToLower(strings.TrimSpace(p.DisplayName))
		nospace := strings.ReplaceAll(dn, " ", "")
		slug := strings.ToLower(strings.TrimSpace(p.Slug))
		first := strings.ToLower(strings.Fields(p.DisplayName + " ")[0])
		if slug != "" && tokens[slug] {
			add(p.ID)
			continue
		}
		matchedName := (dn != "" && tokens[dn]) || (nospace != "" && tokens[nospace]) || containsSpacedMention(lowerBody, dn)
		if matchedName {
			if nameCount[dn] > 1 || nospaceCount[nospace] > 1 {
				addAmb(p.DisplayName)
			} else {
				add(p.ID)
			}
			continue
		}
		if first != "" && firstCount[first] == 1 && tokens[first] {
			add(p.ID)
		}
	}
	for _, sp := range cast {
		dn := strings.ToLower(strings.TrimSpace(sp.DisplayName))
		nospace := strings.ReplaceAll(dn, " ", "")
		if (dn != "" && tokens[dn]) || (nospace != "" && tokens[nospace]) || containsSpacedMention(lowerBody, dn) {
			add(sp.PersonaID)
		}
	}
	return addressed, ambiguous
}

// CreateMentionNotification writes one mention row, returning its id and
// timestamp so the gateway can push a live notification frame.
func (s *Store) CreateMentionNotification(ctx context.Context, userID, messageID, roomID string) (id string, createdAt time.Time, err error) {
	return s.CreateNotification(ctx, userID, "mention", messageID, roomID)
}

// CreateNotification writes one notification row (e.g. "mention" or "thread").
func (s *Store) CreateNotification(ctx context.Context, userID, kind, messageID, roomID string) (id string, createdAt time.Time, err error) {
	return s.CreateNotificationWithQuiet(ctx, userID, kind, messageID, roomID, false)
}

// CreateNotificationWithQuiet writes one notification row with an explicit quiet flag.
func (s *Store) CreateNotificationWithQuiet(ctx context.Context, userID, kind, messageID, roomID string, quiet bool) (id string, createdAt time.Time, err error) {
	if kind == "" {
		kind = "mention"
	}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO notifications (user_id, kind, message_id, room_id, quiet)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, created_at`, userID, kind, messageID, roomID, quiet).Scan(&id, &createdAt)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("create notification: %w", err)
	}
	return id, createdAt, nil
}

// CreateRoomRestingNotification writes a quiet notice on the owner's list
// when a working room rests due to a low-novelty thank-you loop.
func (s *Store) CreateRoomRestingNotification(ctx context.Context, userID, roomID, body string) (id string, createdAt time.Time, err error) {
	err = s.pool.QueryRow(ctx, `
		INSERT INTO notifications (user_id, kind, room_id, body, quiet)
		VALUES ($1, 'room_resting', $2, $3, true)
		RETURNING id, created_at`, userID, roomID, body).Scan(&id, &createdAt)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("create room resting notification: %w", err)
	}
	return id, createdAt, nil
}

// ListNotifications returns a user's latest notifications, newest first, with
// the sender and message snippet resolved.
func (s *Store) ListNotifications(ctx context.Context, userID string, limit int) ([]Notification, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT n.id, n.kind,
		       COALESCE(r.server_id::text,''),
		       COALESCE(n.room_id::text,''), COALESCE(r.name,''), COALESCE(r.visibility,''),
		       COALESCE(n.card_id::text,''), COALESCE(c.title,''),
		       COALESCE(n.task_id::text,''),
		       COALESCE(n.message_id::text,''),
		       COALESCE(m.thread_root_id::text,''),
		       COALESCE(sp.display_name, p.display_name, u.display_name, CASE WHEN n.kind IN ('room_resting', 'task_asked', 'decision_card') THEN 'Chattermax' ELSE '' END),
		       CASE WHEN m.deleted_at IS NOT NULL THEN '' ELSE COALESCE(NULLIF(n.body, ''), left(m.body, 120), '') END,
		       n.quiet,
		       n.created_at, n.read_at
		FROM notifications n
		LEFT JOIN rooms r     ON r.id = n.room_id
		LEFT JOIN cards c     ON c.id = n.card_id
		LEFT JOIN messages m  ON m.id = n.message_id
		LEFT JOIN users u     ON u.id = m.sender_user_id
		LEFT JOIN personas p  ON p.id = m.sender_persona_id
		LEFT JOIN sub_personas sp ON sp.id = m.sub_persona_id
		WHERE n.user_id = $1
		  AND (NOT n.quiet OR n.kind IN ('decision_card', 'room_resting'))
		  AND (n.room_id IS NULL
		       OR (r.id IS NOT NULL
		           AND EXISTS (SELECT 1 FROM server_members sm WHERE sm.server_id = r.server_id AND sm.user_id = $1)
		           AND (r.visibility = 'public'
		                OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $1))))
		ORDER BY n.created_at DESC
		LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Kind, &n.ServerID, &n.RoomID, &n.RoomName, &n.RoomVisibility, &n.CardID, &n.CardTitle, &n.TaskID, &n.MessageID, &n.ThreadRootID, &n.From, &n.Snippet, &n.Quiet, &n.CreatedAt, &n.ReadAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// CountUnreadNotifications returns the exact count of unread ringing
// notifications (excluding quiet notices and room_resting) across rooms the
// user can currently access.
func (s *Store) CountUnreadNotifications(ctx context.Context, userID string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM notifications n
		LEFT JOIN rooms r ON r.id = n.room_id
		WHERE n.user_id = $1
		  AND n.read_at IS NULL
		  AND NOT n.quiet
		  AND n.kind <> 'room_resting'
		  AND (n.room_id IS NULL
		       OR (r.id IS NOT NULL
		           AND EXISTS (SELECT 1 FROM server_members sm WHERE sm.server_id = r.server_id AND sm.user_id = $1)
		           AND (r.visibility = 'public'
		                OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $1))))`,
		userID).Scan(&count)
	return count, err
}

// MarkNotificationsRead marks the given ids read for the user; with no ids it
// marks ALL the user's unread notifications read.
func (s *Store) MarkNotificationsRead(ctx context.Context, userID string, ids []string) error {
	var err error
	if len(ids) == 0 {
		_, err = s.pool.Exec(ctx, `
			UPDATE notifications SET read_at = now()
			WHERE user_id = $1 AND read_at IS NULL`, userID)
	} else {
		_, err = s.pool.Exec(ctx, `
			UPDATE notifications SET read_at = now()
			WHERE user_id = $1 AND read_at IS NULL AND id = ANY($2::uuid[])`, userID, ids)
	}
	return err
}

// MarkCallsMe sets CallsMe=true on every non-deleted room message not sent by
// userID for which a mention notification exists for userID. Reading from the
// notifications table keeps message highlighting in exact agreement with the
// bell without adding a schema migration.
func (s *Store) MarkCallsMe(ctx context.Context, userID string, msgs []Message) error {
	if userID == "" || len(msgs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.ID != "" && m.DeletedAt == nil && m.SenderID != userID {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT message_id::text
		FROM notifications
		WHERE user_id = $1 AND kind = 'mention' AND message_id = ANY($2::uuid[])`,
		userID, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	called := make(map[string]bool, len(ids))
	for rows.Next() {
		var mid string
		if err := rows.Scan(&mid); err != nil {
			return err
		}
		called[mid] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range msgs {
		if msgs[i].DeletedAt == nil && msgs[i].SenderID != userID && called[msgs[i].ID] {
			msgs[i].CallsMe = true
		}
	}
	return nil
}
