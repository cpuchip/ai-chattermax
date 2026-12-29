package store

import (
	"context"
	"strings"
	"time"
)

// SearchHit is a search result message annotated with its room name and visibility.
type SearchHit struct {
	Message
	RoomName       string `json:"roomName"`
	RoomVisibility string `json:"roomVisibility"`
}

// SearchOptions filters cross-room message searches.
type SearchOptions struct {
	Query  string
	RoomID string
	Sender string
	After  *time.Time
	Before *time.Time
	Limit  int
}

func escapeILIKE(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// SearchServerMessagesForUser runs full-text search across every room in
// serverID that userID can currently access (public rooms plus locked rooms
// they belong to). Thread replies are included (carrying threadRootId); deleted
// messages are always excluded.
func (s *Store) SearchServerMessagesForUser(ctx context.Context, serverID, userID string, opts SearchOptions) ([]SearchHit, error) {
	if !IsValidUUID(serverID) || !IsValidUUID(userID) {
		return []SearchHit{}, nil
	}
	qText := strings.TrimSpace(opts.Query)
	if qText == "" {
		return []SearchHit{}, nil
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	roomFilter := strings.TrimSpace(opts.RoomID)
	if roomFilter != "" && !IsValidUUID(roomFilter) {
		return []SearchHit{}, nil
	}
	senderPattern := ""
	if sClean := strings.TrimSpace(opts.Sender); sClean != "" {
		senderPattern = "%" + escapeILIKE(sClean) + "%"
	}

	q := `
		SELECT ` + resolvedCols + `,
		       r.name,
		       r.visibility
		FROM messages m ` + resolvedJoins + `
		JOIN rooms r ON r.id = m.room_id
		JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2::uuid
		WHERE r.server_id = $1::uuid
		  AND m.deleted_at IS NULL
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2::uuid))
		  AND ($4::uuid IS NULL OR r.id = $4::uuid)
		  AND ($5 = '' OR COALESCE(sp.display_name, p.display_name, u.display_name, '') ILIKE $5 ESCAPE '\')
		  AND ($6::timestamptz IS NULL OR m.created_at >= $6)
		  AND ($7::timestamptz IS NULL OR m.created_at <= $7)
		  AND m.tsv @@ websearch_to_tsquery('english', $3)
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT $8`
	rows, err := s.pool.Query(ctx, q, serverID, userID, qText, nullIfEmpty(roomFilter), senderPattern, opts.After, opts.Before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSearchHits(rows)
}

// SearchMessagesForPersona runs full-text search strictly across rooms that
// personaID is currently granted into. Thread replies are included; deleted
// messages are always excluded.
func (s *Store) SearchMessagesForPersona(ctx context.Context, personaID string, opts SearchOptions) ([]SearchHit, error) {
	if !IsValidUUID(personaID) {
		return []SearchHit{}, nil
	}
	qText := strings.TrimSpace(opts.Query)
	if qText == "" {
		return []SearchHit{}, nil
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	roomFilter := strings.TrimSpace(opts.RoomID)
	if roomFilter != "" && !IsValidUUID(roomFilter) {
		return []SearchHit{}, nil
	}
	senderPattern := ""
	if sClean := strings.TrimSpace(opts.Sender); sClean != "" {
		senderPattern = "%" + escapeILIKE(sClean) + "%"
	}

	q := `
		SELECT ` + resolvedCols + `,
		       r.name,
		       r.visibility
		FROM messages m ` + resolvedJoins + `
		JOIN rooms r ON r.id = m.room_id
		JOIN persona_room_grants g ON g.room_id = r.id AND g.persona_id = $1::uuid
		WHERE m.deleted_at IS NULL
		  AND ($3::uuid IS NULL OR r.id = $3::uuid)
		  AND ($4 = '' OR COALESCE(sp.display_name, p.display_name, u.display_name, '') ILIKE $4 ESCAPE '\')
		  AND ($5::timestamptz IS NULL OR m.created_at >= $5)
		  AND ($6::timestamptz IS NULL OR m.created_at <= $6)
		  AND m.tsv @@ websearch_to_tsquery('english', $2)
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT $7`
	rows, err := s.pool.Query(ctx, q, personaID, qText, nullIfEmpty(roomFilter), senderPattern, opts.After, opts.Before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSearchHits(rows)
}

func scanSearchHits(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]SearchHit, error) {
	out := make([]SearchHit, 0)
	for rows.Next() {
		var h SearchHit
		var repID, repSenderID, repSenderName, repSenderKind, repBody string
		var repNum int64
		var repDeleted bool
		var aboutCardID, aboutCardTitle, aboutCardOwnerPersonaID, aboutCardOwnerName string
		err := rows.Scan(
			&h.ID, &h.Num, &h.RoomID, &h.DMID,
			&h.SenderID, &h.SenderName, &h.SenderKind, &h.SenderAvatar,
			&h.Body, &h.CreatedAt, &h.EditedAt, &h.DeletedAt, &h.ChangeSeq,
			&h.SystemNotice, &h.SuppressedAddressing, &h.SuppressedPersonaIDs,
			&repID, &repNum, &repSenderID, &repSenderName, &repSenderKind, &repBody, &repDeleted,
			&h.SystemTargetPersonaID,
			&h.ThreadRootID,
			&h.Spoken,
			&aboutCardID, &aboutCardTitle, &aboutCardOwnerPersonaID, &aboutCardOwnerName,
			&h.RoomName, &h.RoomVisibility,
		)
		if err != nil {
			return nil, err
		}
		h.SenderAvatar = SanitizeAvatarURL(h.SenderAvatar)
		if h.DeletedAt != nil {
			continue
		}
		if aboutCardID != "" {
			h.AboutCard = &AboutCardRef{
				ID:             aboutCardID,
				Title:          aboutCardTitle,
				OwnerPersonaID: aboutCardOwnerPersonaID,
				OwnerName:      aboutCardOwnerName,
			}
		}
		if repID != "" {
			qt := shortQuote(repBody)
			if repDeleted {
				qt = ""
			}
			h.ReplyTo = &ReplyQuote{
				ID:         repID,
				Num:        repNum,
				SenderID:   repSenderID,
				SenderName: repSenderName,
				SenderKind: repSenderKind,
				Quote:      qt,
				Deleted:    repDeleted,
			}
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
