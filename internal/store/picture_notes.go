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

func (s *Store) lookupActivePictureAttachment(ctx context.Context, roomID, attachmentID string) (messageID, attName string, err error) {
	var kind, mime string
	var msgID *string
	err = s.pool.QueryRow(ctx, `
		SELECT kind, mime, name, message_id::text
		FROM message_attachments
		WHERE id = $1 AND room_id = $2 AND removed_at IS NULL
	`, attachmentID, roomID).Scan(&kind, &mime, &attName, &msgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrPictureNoteNotFound
	}
	if err != nil {
		return "", "", err
	}
	if kind != "image" || !AllowedPictureNoteMIME(mime) || msgID == nil || *msgID == "" {
		return "", "", ErrPictureNoteNotFound
	}
	return *msgID, attName, nil
}

func (s *Store) attachPictureSpots(ctx context.Context, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	ids := make([]string, len(msgs))
	byID := make(map[string]int, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
		byID[m.ID] = i
	}
	rows, err := s.pool.Query(ctx, `
		WITH numbered AS (
			SELECT id, attachment_id, message_id, x_pct, y_pct,
			       ROW_NUMBER() OVER (PARTITION BY attachment_id ORDER BY created_at ASC, id ASC) AS spot_num
			FROM picture_notes
			WHERE attachment_id IN (
				SELECT DISTINCT attachment_id FROM picture_notes WHERE message_id = ANY($1::uuid[])
			)
		)
		SELECT n.message_id::text, n.id::text, n.attachment_id::text, COALESCE(a.name, ''), n.spot_num, n.x_pct, n.y_pct
		FROM numbered n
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
		if err := rows.Scan(&msgID, &ref.NoteID, &ref.AttachmentID, &ref.AttachmentName, &ref.SpotNum, &ref.XPct, &ref.YPct); err != nil {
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

func (s *Store) listPictureNotes(ctx context.Context, roomID, attachmentID string) ([]PictureNote, error) {
	if _, _, err := s.lookupActivePictureAttachment(ctx, roomID, attachmentID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT pn.id::text, pn.room_id::text, pn.attachment_id::text, pn.message_id::text,
		       COALESCE(m.num, 0), pn.author_id::text, pn.author_name,
		       pn.x_pct, pn.y_pct, pn.body, pn.created_at
		FROM picture_notes pn
		LEFT JOIN messages m ON m.id = pn.message_id
		WHERE pn.room_id = $1 AND pn.attachment_id = $2
		ORDER BY pn.created_at ASC, pn.id ASC
	`, roomID, attachmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PictureNote, 0)
	for rows.Next() {
		var n PictureNote
		if err := rows.Scan(
			&n.ID, &n.RoomID, &n.AttachmentID, &n.MessageID,
			&n.MessageNum, &n.AuthorID, &n.AuthorName,
			&n.XPct, &n.YPct, &n.Body, &n.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ListPictureNotesForUser returns spot notes for an active channel picture if
// the user is a member of roomID.
func (s *Store) ListPictureNotesForUser(ctx context.Context, userID, roomID, attachmentID string) ([]PictureNote, error) {
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrPictureNoteNotFound
	}
	return s.listPictureNotes(ctx, roomID, attachmentID)
}

// ListPictureNotesForPersona returns spot notes for an active channel picture
// if the persona is granted access to roomID.
func (s *Store) ListPictureNotesForPersona(ctx context.Context, personaID, roomID, attachmentID string) ([]PictureNote, error) {
	ok, err := s.PersonaCanAccessRoom(ctx, personaID, roomID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrPictureNoteNotFound
	}
	return s.listPictureNotes(ctx, roomID, attachmentID)
}

// CreatePictureNoteForUser atomically creates an ordinary reply message authored
// by userID replying to the picture's message and records its spot coordinates on
// attachmentID inside a single DB transaction.
func (s *Store) CreatePictureNoteForUser(
	ctx context.Context,
	userID, authorName, roomID, attachmentID string,
	xPct, yPct float64,
	body string,
) (PictureNote, Message, error) {
	if err := ValidatePictureNoteInput(xPct, yPct, body); err != nil {
		return PictureNote{}, Message{}, err
	}
	ok, err := s.UserCanAccessRoom(ctx, roomID, userID)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	if !ok {
		return PictureNote{}, Message{}, ErrPictureNoteNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var kind, mime, attName string
	var attMsgID *string
	err = tx.QueryRow(ctx, `
		SELECT kind, mime, name, message_id::text
		FROM message_attachments
		WHERE id = $1 AND room_id = $2 AND removed_at IS NULL
		FOR SHARE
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

	trimmed := strings.TrimSpace(body)
	msgQ := `
		WITH ins AS (
			INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, body)
			VALUES ($1, $2, NULL, NULL, $3, $4)
			RETURNING id, num, room_id, dm_id, sender_user_id, sender_persona_id, sub_persona_id, reply_to_id, body, created_at, sender_system, system_target_persona_id
		)
		SELECT ` + resolvedCols + `
		FROM ins m ` + resolvedJoins
	msg, err := scanMessage(tx.QueryRow(ctx, msgQ, roomID, userID, *attMsgID, trimmed))
	if err != nil {
		return PictureNote{}, Message{}, fmt.Errorf("insert picture note reply: %w", err)
	}

	name := strings.TrimSpace(authorName)
	if name == "" {
		name = msg.SenderName
	}
	var note PictureNote
	err = tx.QueryRow(ctx, `
		INSERT INTO picture_notes (room_id, attachment_id, message_id, author_id, author_name, x_pct, y_pct, body)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id::text, room_id::text, attachment_id::text, message_id::text, author_id::text, author_name, x_pct, y_pct, body, created_at
	`, roomID, attachmentID, msg.ID, userID, name, xPct, yPct, trimmed).Scan(
		&note.ID, &note.RoomID, &note.AttachmentID, &note.MessageID,
		&note.AuthorID, &note.AuthorName, &note.XPct, &note.YPct, &note.Body, &note.CreatedAt,
	)
	if err != nil {
		return PictureNote{}, Message{}, err
	}

	var spotNum int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM picture_notes WHERE attachment_id = $1
	`, attachmentID).Scan(&spotNum); err != nil {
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
		SpotNum:        spotNum,
		XPct:           note.XPct,
		YPct:           note.YPct,
		Region:         SpotRegionLabel(note.XPct, note.YPct),
	}
	return note, msg, nil
}
