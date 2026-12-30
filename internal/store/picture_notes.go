package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrPictureNoteNotFound = errors.New("picture not found")
	ErrPictureNoteInvalid  = errors.New("invalid picture note")
)

const maxPictureNoteRunes = 1000

// IsValidUUID reports whether s is a canonical hyphenated UUID.
func IsValidUUID(s string) bool {
	return uuidRe.MatchString(s)
}

// PictureInfo is the minimal metadata returned with GET .../notes so a client
// opening an older picture (outside the loaded 50 messages) or a removed
// picture still shows its name/maker or a clean "File removed" state.
type PictureInfo struct {
	ID        string     `json:"id"`
	Name      string     `json:"name,omitempty"`
	Sender    string     `json:"sender,omitempty"`
	URL       string     `json:"url,omitempty"`
	RemovedAt *time.Time `json:"removedAt,omitempty"`
}

// PictureSpotRef is attached to a reply message that was created from a
// spot-pin note on a channel picture so browsers render a clickable spot tag
// and agents learn which picture and where "here" refers to.
type PictureSpotRef struct {
	NoteID         string  `json:"noteId"`
	AttachmentID   string  `json:"attachmentId"`
	AttachmentName string  `json:"attachmentName,omitempty"`
	SpotNum        int     `json:"spotNum"`
	XPct           float64 `json:"xPct"`
	YPct           float64 `json:"yPct"`
	Region         string  `json:"region"`
	Removed        bool    `json:"removed,omitempty"`
}

// PictureNote is a spot-pinned note attached to a channel image attachment and
// backed by an ordinary reply message from that person in the same channel.
type PictureNote struct {
	ID           string    `json:"id"`
	RoomID       string    `json:"roomId"`
	AttachmentID string    `json:"attachmentId"`
	MessageID    string    `json:"messageId"`
	MessageNum   int64     `json:"messageNum,omitempty"`
	AuthorID     string    `json:"authorId"`
	AuthorName   string    `json:"authorName"`
	SpotNum      int       `json:"spotNum"`
	XPct         float64   `json:"xPct"`
	YPct         float64   `json:"yPct"`
	Body         string    `json:"body"`
	CreatedAt    time.Time `json:"createdAt"`
}

// SpotRegionLabel maps (xPct, yPct) in [0, 100] to plain human-readable
// location words (e.g. "left middle", "top right", "center").
func SpotRegionLabel(xPct, yPct float64) string {
	var horiz, vert string
	switch {
	case xPct < 33.34:
		horiz = "left"
	case xPct > 66.66:
		horiz = "right"
	default:
		horiz = "center"
	}
	switch {
	case yPct < 33.34:
		vert = "top"
	case yPct > 66.66:
		vert = "bottom"
	default:
		vert = "middle"
	}
	if vert == "middle" && horiz == "center" {
		return "center"
	}
	if vert == "middle" {
		return horiz + " middle"
	}
	return vert + " " + horiz
}

// AllowedPictureNoteMIME allows only raster images (JPEG, PNG, GIF) — never SVG.
func AllowedPictureNoteMIME(mime string) bool {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg", "image/png", "image/gif":
		return true
	default:
		return false
	}
}

// ValidatePictureNoteInput checks coordinate bounds [0, 100] and note body length.
func ValidatePictureNoteInput(xPct, yPct float64, body string) error {
	if math.IsNaN(xPct) || math.IsInf(xPct, 0) || xPct < 0 || xPct > 100 {
		return ErrPictureNoteInvalid
	}
	if math.IsNaN(yPct) || math.IsInf(yPct, 0) || yPct < 0 || yPct > 100 {
		return ErrPictureNoteInvalid
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || len([]rune(trimmed)) > maxPictureNoteRunes {
		return ErrPictureNoteInvalid
	}
	return nil
}

func (s *Store) lookupPictureInfo(ctx context.Context, roomID, attachmentID string) (PictureInfo, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(attachmentID) {
		return PictureInfo{}, ErrPictureNoteNotFound
	}
	var kind, mime, name, sender string
	var msgID *string
	var removedAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT a.kind, a.mime, COALESCE(a.name, ''), a.message_id::text, a.removed_at,
		       COALESCE(sp.display_name, p.display_name, u.display_name, up.display_name, uu.display_name, '')
		FROM message_attachments a
		LEFT JOIN messages m      ON m.id  = a.message_id
		LEFT JOIN users u         ON u.id  = m.sender_user_id
		LEFT JOIN personas p      ON p.id  = m.sender_persona_id
		LEFT JOIN sub_personas sp ON sp.id = m.sub_persona_id
		LEFT JOIN users uu        ON uu.id = a.uploader_user_id
		LEFT JOIN personas up     ON up.id = a.uploader_persona_id
		WHERE a.id = $1 AND a.room_id = $2
	`, attachmentID, roomID).Scan(&kind, &mime, &name, &msgID, &removedAt, &sender)
	if errors.Is(err, pgx.ErrNoRows) {
		return PictureInfo{}, ErrPictureNoteNotFound
	}
	if err != nil {
		return PictureInfo{}, err
	}
	if kind != "image" || !AllowedPictureNoteMIME(mime) || msgID == nil || *msgID == "" {
		return PictureInfo{}, ErrPictureNoteNotFound
	}
	if removedAt != nil {
		// Never leak a deleted file's name or URL.
		return PictureInfo{ID: attachmentID, RemovedAt: removedAt}, nil
	}
	return PictureInfo{
		ID:     attachmentID,
		Name:   name,
		Sender: sender,
		URL:    "/api/files/" + attachmentID,
	}, nil
}

func (s *Store) attachPictureSpots(ctx context.Context, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(msgs))
	byID := make(map[string]int, len(msgs))
	for i, m := range msgs {
		if m.DeletedAt != nil {
			continue
		}
		ids = append(ids, m.ID)
		byID[m.ID] = i
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT n.message_id::text, n.id::text, n.attachment_id::text,
		       CASE WHEN a.removed_at IS NULL THEN COALESCE(a.name, '') ELSE '' END,
		       (a.removed_at IS NOT NULL),
		       n.spot_num, n.x_pct, n.y_pct
		FROM picture_notes n
		JOIN message_attachments a ON a.id = n.attachment_id
		WHERE n.message_id = ANY($1::uuid[])
	`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var msgID string
		var ref PictureSpotRef
		if err := rows.Scan(&msgID, &ref.NoteID, &ref.AttachmentID, &ref.AttachmentName, &ref.Removed, &ref.SpotNum, &ref.XPct, &ref.YPct); err != nil {
			return err
		}
		ref.Region = SpotRegionLabel(ref.XPct, ref.YPct)
		if idx, ok := byID[msgID]; ok {
			cp := ref
			msgs[idx].PictureSpot = &cp
		}
	}
	return rows.Err()
}

func (s *Store) listPictureNotes(ctx context.Context, roomID, attachmentID string) (PictureInfo, []PictureNote, error) {
	info, err := s.lookupPictureInfo(ctx, roomID, attachmentID)
	if err != nil {
		return PictureInfo{}, nil, err
	}
	if info.RemovedAt != nil {
		return info, make([]PictureNote, 0), nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT pn.id::text, pn.room_id::text, pn.attachment_id::text, pn.message_id::text,
		       COALESCE(m.num, 0), pn.author_id::text, pn.author_name, pn.spot_num,
		       pn.x_pct, pn.y_pct, pn.body, pn.created_at
		FROM picture_notes pn
		LEFT JOIN messages m ON m.id = pn.message_id
		WHERE pn.room_id = $1 AND pn.attachment_id = $2
		ORDER BY pn.spot_num ASC
	`, roomID, attachmentID)
	if err != nil {
		return PictureInfo{}, nil, err
	}
	defer rows.Close()
	out := make([]PictureNote, 0)
	for rows.Next() {
		var n PictureNote
		if err := rows.Scan(
			&n.ID, &n.RoomID, &n.AttachmentID, &n.MessageID,
			&n.MessageNum, &n.AuthorID, &n.AuthorName, &n.SpotNum,
			&n.XPct, &n.YPct, &n.Body, &n.CreatedAt,
		); err != nil {
			return PictureInfo{}, nil, err
		}
		out = append(out, n)
	}
	return info, out, rows.Err()
}

// ListPictureNotesForUser returns picture metadata and spot notes for a channel
// picture if the user is a member of roomID.
func (s *Store) ListPictureNotesForUser(ctx context.Context, userID, roomID, attachmentID string) (PictureInfo, []PictureNote, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(attachmentID) {
		return PictureInfo{}, nil, ErrPictureNoteNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return PictureInfo{}, nil, err
	}
	if !ok {
		return PictureInfo{}, nil, ErrPictureNoteNotFound
	}
	return s.listPictureNotes(ctx, roomID, attachmentID)
}

// ListPictureNotesForPersona returns picture metadata and spot notes for a
// channel picture if the persona is granted access to roomID.
func (s *Store) ListPictureNotesForPersona(ctx context.Context, personaID, roomID, attachmentID string) (PictureInfo, []PictureNote, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(attachmentID) {
		return PictureInfo{}, nil, ErrPictureNoteNotFound
	}
	ok, err := s.PersonaCanAccessRoom(ctx, personaID, roomID)
	if err != nil {
		return PictureInfo{}, nil, err
	}
	if !ok {
		return PictureInfo{}, nil, ErrPictureNoteNotFound
	}
	return s.listPictureNotes(ctx, roomID, attachmentID)
}

// CreatePictureNoteForUser atomically locks the picture row (FOR UPDATE),
// assigns the next fixed spot_num, inserts an ordinary reply message authored
// by userID, and records the spot note inside a single DB transaction.
func (s *Store) CreatePictureNoteForUser(
	ctx context.Context,
	userID, authorName, roomID, attachmentID string,
	xPct, yPct float64,
	body string,
) (PictureNote, Message, error) {
	if err := ValidatePictureNoteInput(xPct, yPct, body); err != nil {
		return PictureNote{}, Message{}, err
	}
	if !IsValidUUID(roomID) || !IsValidUUID(attachmentID) {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	if !ok {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var kind, mime, attName string
	var attMsgID *string
	err = tx.QueryRow(ctx, `
		SELECT kind, mime, COALESCE(name, ''), message_id::text
		FROM message_attachments
		WHERE id = $1 AND room_id = $2 AND removed_at IS NULL
		FOR UPDATE
	`, attachmentID, roomID).Scan(&kind, &mime, &attName, &attMsgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	if kind != "image" || !AllowedPictureNoteMIME(mime) || attMsgID == nil || *attMsgID == "" {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}

	var spotNum int
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(MAX(spot_num), 0) + 1 FROM picture_notes WHERE attachment_id = $1
	`, attachmentID).Scan(&spotNum); err != nil {
		return PictureNote{}, Message{}, err
	}

	var parentThreadRoot string
	_ = tx.QueryRow(ctx, `SELECT COALESCE(thread_root_id::text, '') FROM messages WHERE id = $1::uuid`, *attMsgID).Scan(&parentThreadRoot)
	var threadRootPtr *string
	if parentThreadRoot != "" {
		threadRootPtr = &parentThreadRoot
	}

	trimmed := strings.TrimSpace(body)
	msgQ := `
		WITH ins AS (
			INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, thread_root_id, body)
			VALUES ($1, $2, NULL, NULL, $3, $4, $5)
			RETURNING ` + messageReturningCols + `
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	msg, err := scanMessage(tx.QueryRow(ctx, msgQ, roomID, userID, *attMsgID, threadRootPtr, trimmed))
	if err != nil {
		return PictureNote{}, Message{}, fmt.Errorf("insert picture note reply: %w", err)
	}

	name := strings.TrimSpace(authorName)
	if name == "" {
		name = msg.SenderName
	}
	var note PictureNote
	err = tx.QueryRow(ctx, `
		INSERT INTO picture_notes (room_id, attachment_id, message_id, author_id, author_name, spot_num, x_pct, y_pct, body)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id::text, room_id::text, attachment_id::text, message_id::text, author_id::text, author_name, spot_num, x_pct, y_pct, body, created_at
	`, roomID, attachmentID, msg.ID, userID, name, spotNum, xPct, yPct, trimmed).Scan(
		&note.ID, &note.RoomID, &note.AttachmentID, &note.MessageID,
		&note.AuthorID, &note.AuthorName, &note.SpotNum, &note.XPct, &note.YPct, &note.Body, &note.CreatedAt,
	)
	if err != nil {
		return PictureNote{}, Message{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return PictureNote{}, Message{}, err
	}

	note.MessageNum = msg.Num
	msg.PictureSpot = &PictureSpotRef{
		NoteID:         note.ID,
		AttachmentID:   note.AttachmentID,
		AttachmentName: attName,
		SpotNum:        note.SpotNum,
		XPct:           note.XPct,
		YPct:           note.YPct,
		Region:         SpotRegionLabel(note.XPct, note.YPct),
	}
	return note, msg, nil
}

// GetPictureNoteWithMessageForUser loads a live picture note and its paired
// chat message if userID still has access to roomID, the attachment has not
// been removed, and the message has not been deleted. Used for idempotent
// replays so deleted words or revoked rooms are never returned.
func (s *Store) GetPictureNoteWithMessageForUser(
	ctx context.Context,
	userID, roomID, attachmentID, noteID string,
) (PictureNote, Message, error) {
	if !IsValidUUID(roomID) || !IsValidUUID(attachmentID) || !IsValidUUID(noteID) {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	if !ok {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}

	var note PictureNote
	var attName string
	err = s.pool.QueryRow(ctx, `
		SELECT pn.id::text, pn.room_id::text, pn.attachment_id::text, pn.message_id::text,
		       pn.author_id::text, pn.author_name, pn.spot_num, pn.x_pct, pn.y_pct, pn.body, pn.created_at,
		       COALESCE(a.name, '')
		FROM picture_notes pn
		JOIN message_attachments a ON a.id = pn.attachment_id
		JOIN messages m ON m.id = pn.message_id
		WHERE pn.id = $1 AND pn.room_id = $2 AND pn.attachment_id = $3
		  AND a.removed_at IS NULL AND m.deleted_at IS NULL
	`, noteID, roomID, attachmentID).Scan(
		&note.ID, &note.RoomID, &note.AttachmentID, &note.MessageID,
		&note.AuthorID, &note.AuthorName, &note.SpotNum, &note.XPct, &note.YPct, &note.Body, &note.CreatedAt,
		&attName,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}
	if err != nil {
		return PictureNote{}, Message{}, err
	}

	msgQ := `
		SELECT ` + resolvedCols + `
		FROM messages m ` + resolvedJoins + `
		WHERE m.id = $1 AND m.deleted_at IS NULL`
	msg, err := scanMessage(s.pool.QueryRow(ctx, msgQ, note.MessageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	note.MessageNum = msg.Num
	msg.PictureSpot = &PictureSpotRef{
		NoteID:         note.ID,
		AttachmentID:   note.AttachmentID,
		AttachmentName: attName,
		SpotNum:        note.SpotNum,
		XPct:           note.XPct,
		YPct:           note.YPct,
		Region:         SpotRegionLabel(note.XPct, note.YPct),
	}
	return note, msg, nil
}
