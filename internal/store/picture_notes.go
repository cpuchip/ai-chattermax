package store

import (
	"context"
	"errors"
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

func (s *Store) lookupActivePictureAttachment(ctx context.Context, roomID, attachmentID string) (messageID string, err error) {
	var kind, mime string
	var msgID *string
	err = s.pool.QueryRow(ctx, `
		SELECT kind, mime, message_id::text
		FROM message_attachments
		WHERE id = $1 AND room_id = $2 AND removed_at IS NULL
	`, attachmentID, roomID).Scan(&kind, &mime, &msgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrPictureNoteNotFound
	}
	if err != nil {
		return "", err
	}
	if kind != "image" || !AllowedPictureNoteMIME(mime) || msgID == nil || *msgID == "" {
		return "", ErrPictureNoteNotFound
	}
	return *msgID, nil
}

func (s *Store) listPictureNotes(ctx context.Context, roomID, attachmentID string) ([]PictureNote, error) {
	if _, err := s.lookupActivePictureAttachment(ctx, roomID, attachmentID); err != nil {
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

// CreatePictureNoteForUser creates an ordinary reply message authored by userID
// replying to the picture's message and records its spot coordinates on attachmentID.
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
	attMsgID, err := s.lookupActivePictureAttachment(ctx, roomID, attachmentID)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	trimmed := strings.TrimSpace(body)
	msg, err := s.InsertRoomUserMessageReply(ctx, roomID, userID, trimmed, &attMsgID)
	if err != nil {
		return PictureNote{}, Message{}, err
	}
	name := strings.TrimSpace(authorName)
	if name == "" {
		name = msg.SenderName
	}
	var note PictureNote
	err = s.pool.QueryRow(ctx, `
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
	note.MessageNum = msg.Num
	return note, msg, nil
}
