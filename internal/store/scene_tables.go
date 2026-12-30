package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	SceneStickyMaxRunes            = 500
	SceneTableMaxPerPersonaPerHour = 30
	SceneTableMaxFaintPerPersona   = 20
	SceneStickyMaxAgentEdits       = 10
)

var (
	ErrSceneTableNotFound    = errors.New("table not found")
	ErrSceneTableClosed      = errors.New("this table is not in use yet")
	ErrSceneTableInvalid     = errors.New("invalid table input")
	ErrSceneTableForbidden   = errors.New("not allowed on this table")
	ErrSceneTableConflict    = errors.New("table entry changed since you saw it")
	ErrSceneTableDuplicate   = errors.New("already on this table")
	ErrSceneTableAgentPaused = errors.New("this agent is paused")
	ErrSceneTableRoomStopped = errors.New("agents are stopped in this channel")
	ErrSceneTableRoomResting = errors.New("agents are resting in this channel")
	ErrSceneTableRateLimited = errors.New("agent table limit reached")
)

// SceneTableActor identifies the signed-in person or authenticated persona
// performing an action on a room scene table.
type SceneTableActor struct {
	Kind string // "human" | "persona"
	ID   string
	Name string
}

// SceneTableSummary describes one table place in a channel's room scene.
type SceneTableSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Open       bool   `json:"open"`
	ItemCount  int    `json:"itemCount"`
	NoteCount  int    `json:"noteCount"`
	FaintCount int    `json:"faintCount"`
}

// SceneTableDataCounts reports room-wide counts of table notes and items
// including taken-off history rows, so "Remove scene" can warn accurately.
type SceneTableDataCounts struct {
	TotalNotes int `json:"totalNotes"`
	TotalItems int `json:"totalItems"`
}

// SceneTableItem is one referenced picture, question, or task laid on a table.
type SceneTableItem struct {
	ID               string     `json:"id"`
	Table            string     `json:"table"`
	RefKind          string     `json:"refKind"` // "picture" | "question" | "task"
	RefID            string     `json:"refId"`
	AddedByKind      string     `json:"addedByKind"`
	AddedByID        string     `json:"addedById"`
	AddedByName      string     `json:"addedByName"`
	AddedAt          time.Time  `json:"addedAt"`
	RemovedAt        *time.Time `json:"removedAt,omitempty"`
	RemovedByKind    string     `json:"removedByKind,omitempty"`
	RemovedByID      string     `json:"removedById,omitempty"`
	RemovedByName    string     `json:"removedByName,omitempty"`
	Missing          bool       `json:"missing,omitempty"`
	MissingText      string     `json:"missingText,omitempty"`
	Title            string     `json:"title,omitempty"`
	FileURL          string     `json:"fileUrl,omitempty"`
	PictureNoteCount int        `json:"pictureNoteCount,omitempty"`
	CardState        string     `json:"cardState,omitempty"`
	TaskState        string     `json:"taskState,omitempty"`
	StuckReason      string     `json:"stuckReason,omitempty"`
}

// SceneStickyNote is one sticky note on a table.
type SceneStickyNote struct {
	ID              string     `json:"id"`
	Table           string     `json:"table"`
	Text            string     `json:"text"`
	SaidByKind      string     `json:"saidByKind"`
	SaidByID        string     `json:"saidById"`
	SaidByName      string     `json:"saidByName"`
	WrittenByKind   string     `json:"writtenByKind"`
	WrittenByID     string     `json:"writtenById"`
	WrittenByName   string     `json:"writtenByName"`
	SourceMessageID string     `json:"sourceMessage,omitempty"`
	SourceStatus    string     `json:"sourceStatus,omitempty"` // "" | "ok" | "edited" | "deleted"
	SourceExcerpt   string     `json:"sourceExcerpt,omitempty"`
	State           string     `json:"state"` // "firm" | "faint"
	Version         int        `json:"version"`
	TappedByID      string     `json:"tappedById,omitempty"`
	TappedByName    string     `json:"tappedBy,omitempty"`
	TappedAt        *time.Time `json:"tappedAt,omitempty"`
	EditedAt        *time.Time `json:"editedAt,omitempty"`
	EditedByKind    string     `json:"editedByKind,omitempty"`
	EditedByID      string     `json:"editedById,omitempty"`
	EditedByName    string     `json:"editedByName,omitempty"`
	At              time.Time  `json:"at"`
	RemovedAt       *time.Time `json:"removedAt,omitempty"`
	RemovedByKind   string     `json:"removedByKind,omitempty"`
	RemovedByID     string     `json:"removedById,omitempty"`
	RemovedByName   string     `json:"removedByName,omitempty"`
}

// SceneTableHistory holds taken-off items and notes so the table's history stays readable.
type SceneTableHistory struct {
	Items []SceneTableItem  `json:"items"`
	Notes []SceneStickyNote `json:"notes"`
}

// SceneTableDetail is the full live state of one table in a channel scene.
type SceneTableDetail struct {
	Table   SceneTableSummary `json:"table"`
	Items   []SceneTableItem  `json:"items"`
	Notes   []SceneStickyNote `json:"notes"`
	History SceneTableHistory `json:"history"`
}

// CreateSceneStickyInput specifies fields for creating a sticky note on a table.
type CreateSceneStickyInput struct {
	Text            string
	SaidByKind      string // optional; defaults to writer
	SaidByID        string // optional; defaults to writer
	SourceMessageID string // required whenever said_by differs from writer
}

// TablePlaces returns the declared tables in a SceneDefinition in place order.
func (s SceneDefinition) TablePlaces() []SceneTableSummary {
	out := make([]SceneTableSummary, 0)
	for _, p := range s.Places {
		if p.Kind != "table" {
			continue
		}
		open := true
		if p.Open != nil {
			open = *p.Open
		}
		label := strings.TrimSpace(p.Label)
		if label == "" {
			label = p.Name
		}
		out = append(out, SceneTableSummary{
			ID:   p.Name,
			Name: label,
			Open: open,
		})
	}
	return out
}

func (s SceneDefinition) findTable(tableName string) (SceneTableSummary, bool) {
	want := strings.TrimSpace(tableName)
	for _, t := range s.TablePlaces() {
		if t.ID == want {
			return t, true
		}
	}
	return SceneTableSummary{}, false
}

func loadSceneDefTx(ctx context.Context, q cardQueryer, roomID string) (SceneDefinition, bool, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT scene_json FROM room_scenes WHERE room_id = $1::uuid`, roomID).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SceneDefinition{}, false, nil
		}
		return SceneDefinition{}, false, err
	}
	var def SceneDefinition
	if err := json.Unmarshal(raw, &def); err != nil {
		return SceneDefinition{}, false, fmt.Errorf("decode scene: %w", err)
	}
	return def, true, nil
}

// checkPersonaCanWriteTableTx enforces the same write checks as posting a new
// message: not paused, room allows persona writes, room is not stopped, room is
// not resting, and (when checkRate / checkFaintCap are true) within per-persona
// table limits.
func checkPersonaCanWriteTableTx(ctx context.Context, tx pgx.Tx, roomID, personaID string, checkRate, checkFaintCap bool) error {
	var paused bool
	if err := tx.QueryRow(ctx, `SELECT paused FROM personas WHERE id = $1::uuid`, personaID).Scan(&paused); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSceneTableNotFound
		}
		return err
	}
	if paused {
		return ErrSceneTableAgentPaused
	}
	if err := CheckPersonaCanWriteRoomTx(ctx, tx, roomID, personaID); err != nil {
		return err
	}
	var (
		workingPaused bool
		restingAt     *time.Time
	)
	if err := tx.QueryRow(ctx, `
		SELECT working_paused, working_resting_at
		FROM rooms
		WHERE id = $1::uuid`, roomID,
	).Scan(&workingPaused, &restingAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSceneTableNotFound
		}
		return err
	}
	if workingPaused {
		return ErrSceneTableRoomStopped
	}
	if restingAt != nil {
		return ErrSceneTableRoomResting
	}
	if checkRate || checkFaintCap {
		// Serialize concurrent table mutations per (room, persona) so hourly rate
		// and active faint-note limits hold under parallel requests.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || ':' || $2, 0))`, roomID, personaID); err != nil {
			return err
		}
	}
	if checkRate {
		var recentItemAdds, recentItemRemovals, recentNoteCreates, recentNoteEdits, recentNoteRemovals int
		if err := tx.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE added_by_kind = 'persona' AND added_by_id = $2::uuid AND added_at > now() - interval '1 hour'),
				COUNT(*) FILTER (WHERE removed_by_kind = 'persona' AND removed_by_id = $2::uuid AND removed_at > now() - interval '1 hour')
			FROM scene_table_items
			WHERE room_id = $1::uuid`,
			roomID, personaID,
		).Scan(&recentItemAdds, &recentItemRemovals); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE written_by_kind = 'persona' AND written_by_id = $2::uuid AND created_at > now() - interval '1 hour'),
				COUNT(*) FILTER (WHERE edited_by_kind = 'persona' AND edited_by_id = $2::uuid AND edited_at > now() - interval '1 hour'),
				COUNT(*) FILTER (WHERE removed_by_kind = 'persona' AND removed_by_id = $2::uuid AND removed_at > now() - interval '1 hour')
			FROM scene_sticky_notes
			WHERE room_id = $1::uuid`,
			roomID, personaID,
		).Scan(&recentNoteCreates, &recentNoteEdits, &recentNoteRemovals); err != nil {
			return err
		}
		if recentItemAdds+recentItemRemovals+recentNoteCreates+recentNoteEdits+recentNoteRemovals >= SceneTableMaxPerPersonaPerHour {
			return fmt.Errorf("%w: at most %d table actions per hour", ErrSceneTableRateLimited, SceneTableMaxPerPersonaPerHour)
		}
	}
	if checkFaintCap {
		var activeFaint int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM scene_sticky_notes
			WHERE room_id = $1::uuid AND written_by_kind = 'persona' AND written_by_id = $2::uuid
			  AND state = 'faint' AND removed_at IS NULL`,
			roomID, personaID,
		).Scan(&activeFaint); err != nil {
			return err
		}
		if activeFaint >= SceneTableMaxFaintPerPersona {
			return fmt.Errorf("%w: at most %d unconfirmed notes at once", ErrSceneTableRateLimited, SceneTableMaxFaintPerPersona)
		}
	}
	return nil
}

// ListSceneTables returns live summaries (active item/note/faint counts) for
// every table place defined in roomID's scene.
func (s *Store) ListSceneTables(ctx context.Context, roomID string) ([]SceneTableSummary, bool, error) {
	if !isValidUUID(roomID) {
		return nil, false, nil
	}
	def, exists, err := loadSceneDefTx(ctx, s.pool, roomID)
	if err != nil || !exists {
		return nil, exists, err
	}
	return s.attachSceneTableCounts(ctx, roomID, def.TablePlaces())
}

func (s *Store) attachSceneTableCounts(ctx context.Context, roomID string, tables []SceneTableSummary) ([]SceneTableSummary, bool, error) {
	if len(tables) == 0 {
		return tables, true, nil
	}
	byID := make(map[string]int, len(tables))
	for i, t := range tables {
		byID[t.ID] = i
	}
	rows, err := s.pool.Query(ctx, `
		SELECT table_name, COUNT(*)
		FROM scene_table_items
		WHERE room_id = $1::uuid AND removed_at IS NULL
		GROUP BY table_name`, roomID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var tname string
		var cnt int
		if err := rows.Scan(&tname, &cnt); err != nil {
			return nil, false, err
		}
		if idx, ok := byID[tname]; ok {
			tables[idx].ItemCount = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	nrows, err := s.pool.Query(ctx, `
		SELECT table_name,
		       COUNT(*),
		       COUNT(*) FILTER (WHERE state = 'faint')
		FROM scene_sticky_notes
		WHERE room_id = $1::uuid AND removed_at IS NULL
		GROUP BY table_name`, roomID)
	if err != nil {
		return nil, false, err
	}
	defer nrows.Close()
	for nrows.Next() {
		var tname string
		var total, faint int
		if err := nrows.Scan(&tname, &total, &faint); err != nil {
			return nil, false, err
		}
		if idx, ok := byID[tname]; ok {
			tables[idx].NoteCount = total
			tables[idx].FaintCount = faint
		}
	}
	if err := nrows.Err(); err != nil {
		return nil, false, err
	}
	return tables, true, nil
}

// SceneTableTotals returns room-wide counts of all sticky notes and table
// items (active + taken-off history) so the remove-scene dialog can report
// everything deleted with the scene.
func (s *Store) SceneTableTotals(ctx context.Context, roomID string) (SceneTableDataCounts, error) {
	if !isValidUUID(roomID) {
		return SceneTableDataCounts{}, nil
	}
	var out SceneTableDataCounts
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM scene_sticky_notes WHERE room_id = $1::uuid`, roomID).Scan(&out.TotalNotes); err != nil {
		return SceneTableDataCounts{}, err
	}
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM scene_table_items WHERE room_id = $1::uuid`, roomID).Scan(&out.TotalItems); err != nil {
		return SceneTableDataCounts{}, err
	}
	return out, nil
}

// GetSceneTable returns the live items, sticky notes, and taken-off history for
// one table in roomID's scene. When forPersona is true, question cards still
// inside their 60-second undo window appear as "open" rather than "answered".
func (s *Store) GetSceneTable(ctx context.Context, roomID, tableName string, forPersona bool) (SceneTableDetail, error) {
	if !isValidUUID(roomID) {
		return SceneTableDetail{}, ErrSceneTableNotFound
	}
	def, exists, err := loadSceneDefTx(ctx, s.pool, roomID)
	if err != nil {
		return SceneTableDetail{}, err
	}
	if !exists {
		return SceneTableDetail{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneTableDetail{}, ErrSceneTableNotFound
	}

	activeItems, removedItems, err := s.listSceneTableItems(ctx, s.pool, roomID, tbl.ID, forPersona)
	if err != nil {
		return SceneTableDetail{}, err
	}
	activeNotes, removedNotes, err := s.listSceneStickyNotes(ctx, s.pool, roomID, tbl.ID)
	if err != nil {
		return SceneTableDetail{}, err
	}

	tbl.ItemCount = len(activeItems)
	tbl.NoteCount = len(activeNotes)
	for _, n := range activeNotes {
		if n.State == "faint" {
			tbl.FaintCount++
		}
	}
	return SceneTableDetail{
		Table: tbl,
		Items: activeItems,
		Notes: activeNotes,
		History: SceneTableHistory{
			Items: removedItems,
			Notes: removedNotes,
		},
	}, nil
}

func (s *Store) listSceneTableItems(ctx context.Context, q sceneQueryer, roomID, tableName string, forPersona bool) (active []SceneTableItem, removed []SceneTableItem, err error) {
	rows, err := q.Query(ctx, `
		SELECT
			i.id::text, i.table_name, i.ref_kind, i.ref_id::text,
			i.added_by_kind, i.added_by_id::text, i.added_by_name, i.added_at,
			i.removed_at, COALESCE(i.removed_by_kind, ''), COALESCE(i.removed_by_id::text, ''), i.removed_by_name,
			a.id::text, a.kind, a.name, a.removed_at, a.message_id::text, am.deleted_at,
			COALESCE((SELECT COUNT(*) FROM picture_notes pn JOIN messages pnm ON pnm.id = pn.message_id WHERE pn.attachment_id = a.id AND pnm.deleted_at IS NULL), 0),
			c.id::text, COALESCE(c.title, ''),
			CASE
				WHEN $3::bool AND c.state = 'answered' AND (c.pending_until IS NULL OR c.pending_until > now())
				THEN 'open'
				ELSE COALESCE(c.state, '')
			END,
			t.id::text, COALESCE(t.title, ''), COALESCE(t.state, ''), COALESCE(t.stuck_reason, ''), t.deleted_at
		FROM scene_table_items i
		LEFT JOIN message_attachments a ON i.ref_kind = 'picture' AND a.id = i.ref_id AND a.room_id = i.room_id
		LEFT JOIN messages am ON am.id = a.message_id
		LEFT JOIN cards c ON i.ref_kind = 'question' AND c.id = i.ref_id AND c.room_id = i.room_id
		LEFT JOIN tasks t ON i.ref_kind = 'task' AND t.id = i.ref_id AND t.room_id = i.room_id
		WHERE i.room_id = $1::uuid AND i.table_name = $2
		ORDER BY i.added_at DESC, i.id DESC`,
		roomID, tableName, forPersona,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	active = make([]SceneTableItem, 0)
	removed = make([]SceneTableItem, 0)
	for rows.Next() {
		var (
			it          SceneTableItem
			attID       *string
			attKind     *string
			attName     *string
			attRemoved  *time.Time
			attMsgID    *string
			attMsgDel   *time.Time
			picNotes    int
			cardID      *string
			cardTitle   string
			cardState   string
			taskID      *string
			taskTitle   string
			taskState   string
			stuckReason string
			taskDeleted *time.Time
		)
		if err := rows.Scan(
			&it.ID, &it.Table, &it.RefKind, &it.RefID,
			&it.AddedByKind, &it.AddedByID, &it.AddedByName, &it.AddedAt,
			&it.RemovedAt, &it.RemovedByKind, &it.RemovedByID, &it.RemovedByName,
			&attID, &attKind, &attName, &attRemoved, &attMsgID, &attMsgDel, &picNotes,
			&cardID, &cardTitle, &cardState,
			&taskID, &taskTitle, &taskState, &stuckReason, &taskDeleted,
		); err != nil {
			return nil, nil, err
		}
		switch it.RefKind {
		case "picture":
			if attID == nil || attKind == nil || *attKind != "image" || attRemoved != nil || attMsgID == nil || attMsgDel != nil {
				it.Missing = true
				it.MissingText = "No longer there"
			} else {
				it.FileURL = "/api/files/" + *attID
				if attName != nil && strings.TrimSpace(*attName) != "" {
					it.Title = strings.TrimSpace(*attName)
				} else {
					it.Title = "Picture"
				}
				it.PictureNoteCount = picNotes
			}
		case "question":
			if cardID == nil {
				it.Missing = true
				it.MissingText = "No longer there"
			} else {
				it.Title = cardTitle
				it.CardState = cardState
			}
		case "task":
			if taskID == nil || taskDeleted != nil {
				it.Missing = true
				it.MissingText = "No longer there"
			} else {
				it.Title = taskTitle
				it.TaskState = taskState
				it.StuckReason = stuckReason
			}
		}
		if it.RemovedAt != nil {
			removed = append(removed, it)
		} else {
			active = append(active, it)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return active, removed, nil
}

func truncateStickyExcerpt(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "..."
}

func scanSceneStickyNote(row pgx.Row) (SceneStickyNote, error) {
	var (
		n            SceneStickyNote
		hadSource    bool
		srcID        *string
		srcSnapEdit  *time.Time
		tappedByID   *string
		editedByKind *string
		editedByID   *string
		msgID        *string
		msgBody      *string
		msgDeletedAt *time.Time
		msgEditedAt  *time.Time
	)
	err := row.Scan(
		&n.ID, &n.Table, &n.Text,
		&n.SaidByKind, &n.SaidByID, &n.SaidByName,
		&n.WrittenByKind, &n.WrittenByID, &n.WrittenByName,
		&hadSource, &srcID, &srcSnapEdit,
		&n.State, &n.Version,
		&tappedByID, &n.TappedByName, &n.TappedAt,
		&n.EditedAt, &editedByKind, &editedByID, &n.EditedByName,
		&n.At,
		&n.RemovedAt, &n.RemovedByKind, &n.RemovedByID, &n.RemovedByName,
		&msgID, &msgBody, &msgDeletedAt, &msgEditedAt,
	)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if tappedByID != nil {
		n.TappedByID = *tappedByID
	}
	if editedByKind != nil {
		n.EditedByKind = *editedByKind
	}
	if editedByID != nil {
		n.EditedByID = *editedByID
	}
	if srcID != nil {
		n.SourceMessageID = *srcID
	}
	if hadSource {
		if srcID == nil || msgID == nil || msgDeletedAt != nil {
			n.SourceStatus = "deleted"
		} else {
			if msgBody != nil {
				n.SourceExcerpt = truncateStickyExcerpt(*msgBody, 120)
			}
			editedLater := false
			if msgEditedAt != nil {
				if srcSnapEdit == nil || !msgEditedAt.Equal(*srcSnapEdit) {
					editedLater = true
				}
			}
			if editedLater {
				n.SourceStatus = "edited"
			} else {
				n.SourceStatus = "ok"
			}
		}
	}
	return n, nil
}

const selectStickyNoteColumns = `
	n.id::text, n.table_name, n.text,
	n.said_by_kind, n.said_by_id::text, n.said_by_name,
	n.written_by_kind, n.written_by_id::text, n.written_by_name,
	n.had_source_message, n.source_message_id::text, n.source_message_edited_at,
	n.state, n.version,
	n.tapped_by_user_id::text, n.tapped_by_name, n.tapped_at,
	n.edited_at, n.edited_by_kind, n.edited_by_id::text, n.edited_by_name,
	n.created_at,
	n.removed_at, COALESCE(n.removed_by_kind, ''), COALESCE(n.removed_by_id::text, ''), n.removed_by_name,
	m.id::text, m.body, m.deleted_at, m.edited_at
FROM scene_sticky_notes n
LEFT JOIN messages m ON m.id = n.source_message_id`

func (s *Store) listSceneStickyNotes(ctx context.Context, q sceneQueryer, roomID, tableName string) (active []SceneStickyNote, removed []SceneStickyNote, err error) {
	rows, err := q.Query(ctx, `SELECT `+selectStickyNoteColumns+`
		WHERE n.room_id = $1::uuid AND n.table_name = $2
		ORDER BY n.created_at DESC, n.id DESC`,
		roomID, tableName,
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	active = make([]SceneStickyNote, 0)
	removed = make([]SceneStickyNote, 0)
	for rows.Next() {
		n, err := scanSceneStickyNote(rows)
		if err != nil {
			return nil, nil, err
		}
		if n.RemovedAt != nil {
			removed = append(removed, n)
		} else {
			active = append(active, n)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return active, removed, nil
}

func (s *Store) GetSceneStickyNote(ctx context.Context, roomID, tableName, noteID string) (SceneStickyNote, error) {
	if !isValidUUID(roomID) || !isValidUUID(noteID) {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	return getSceneStickyNoteTx(ctx, s.pool, roomID, strings.TrimSpace(tableName), noteID)
}

func getSceneStickyNoteTx(ctx context.Context, q cardQueryer, roomID, tableName, noteID string) (SceneStickyNote, error) {
	n, err := scanSceneStickyNote(q.QueryRow(ctx, `SELECT `+selectStickyNoteColumns+`
		WHERE n.id = $1::uuid AND n.room_id = $2::uuid AND n.table_name = $3`,
		noteID, roomID, tableName,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SceneStickyNote{}, ErrSceneTableNotFound
		}
		return SceneStickyNote{}, err
	}
	return n, nil
}

// AddSceneTableItem lays a reference to an existing picture, question, or task
// in roomID onto an open table.
func (s *Store) AddSceneTableItem(ctx context.Context, roomID, tableName string, actor SceneTableActor, refKind, refID string) (SceneTableItem, error) {
	if !isValidUUID(roomID) || !isValidUUID(actor.ID) {
		return SceneTableItem{}, ErrSceneTableNotFound
	}
	refKind = strings.TrimSpace(strings.ToLower(refKind))
	refID = strings.TrimSpace(refID)
	if (refKind != "picture" && refKind != "question" && refKind != "task") || !isValidUUID(refID) {
		return SceneTableItem{}, fmt.Errorf("%w: reference must be a picture, question, or task id in this channel", ErrSceneTableInvalid)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SceneTableItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	def, exists, err := loadSceneDefTx(ctx, tx, roomID)
	if err != nil {
		return SceneTableItem{}, err
	}
	if !exists {
		return SceneTableItem{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneTableItem{}, ErrSceneTableNotFound
	}
	if !tbl.Open {
		return SceneTableItem{}, ErrSceneTableClosed
	}

	if actor.Kind == "persona" {
		if err := checkPersonaCanWriteTableTx(ctx, tx, roomID, actor.ID, true, false); err != nil {
			return SceneTableItem{}, err
		}
	}

	switch refKind {
	case "picture":
		if err := validateSceneLayerFileTx(ctx, tx, roomID, refID); err != nil {
			return SceneTableItem{}, fmt.Errorf("%w: picture must be an active image sent in this channel", ErrSceneTableInvalid)
		}
	case "question":
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM cards WHERE id = $1::uuid AND room_id = $2::uuid)`, refID, roomID).Scan(&ok); err != nil {
			return SceneTableItem{}, err
		}
		if !ok {
			return SceneTableItem{}, fmt.Errorf("%w: question not found in this channel", ErrSceneTableInvalid)
		}
	case "task":
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1::uuid AND room_id = $2::uuid AND deleted_at IS NULL)`, refID, roomID).Scan(&ok); err != nil {
			return SceneTableItem{}, err
		}
		if !ok {
			return SceneTableItem{}, fmt.Errorf("%w: task not found in this channel", ErrSceneTableInvalid)
		}
	}

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO scene_table_items (room_id, table_name, ref_kind, ref_id, added_by_kind, added_by_id, added_by_name)
		VALUES ($1::uuid, $2, $3, $4::uuid, $5, $6::uuid, $7)
		RETURNING id::text`,
		roomID, tbl.ID, refKind, refID, actor.Kind, actor.ID, actor.Name,
	).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return SceneTableItem{}, ErrSceneTableDuplicate
		}
		return SceneTableItem{}, err
	}

	active, _, err := s.listSceneTableItems(ctx, tx, roomID, tbl.ID, actor.Kind == "persona")
	if err != nil {
		return SceneTableItem{}, err
	}
	var created SceneTableItem
	for _, it := range active {
		if it.ID == id {
			created = it
			break
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return SceneTableItem{}, err
	}
	return created, nil
}

// RemoveSceneTableItem takes an item off a table, keeping it in history.
// A person may take off anything; an agent may take off only what it laid down itself.
func (s *Store) RemoveSceneTableItem(ctx context.Context, roomID, tableName, itemID string, actor SceneTableActor) (SceneTableItem, error) {
	if !isValidUUID(roomID) || !isValidUUID(itemID) || !isValidUUID(actor.ID) {
		return SceneTableItem{}, ErrSceneTableNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SceneTableItem{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	def, exists, err := loadSceneDefTx(ctx, tx, roomID)
	if err != nil {
		return SceneTableItem{}, err
	}
	if !exists {
		return SceneTableItem{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneTableItem{}, ErrSceneTableNotFound
	}

	if actor.Kind == "persona" {
		if err := checkPersonaCanWriteTableTx(ctx, tx, roomID, actor.ID, true, false); err != nil {
			return SceneTableItem{}, err
		}
	}

	var (
		addedByKind string
		addedByID   string
		removedAt   *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT added_by_kind, added_by_id::text, removed_at
		FROM scene_table_items
		WHERE id = $1::uuid AND room_id = $2::uuid AND table_name = $3
		FOR UPDATE`,
		itemID, roomID, tbl.ID,
	).Scan(&addedByKind, &addedByID, &removedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SceneTableItem{}, ErrSceneTableNotFound
		}
		return SceneTableItem{}, err
	}
	if removedAt != nil {
		return SceneTableItem{}, ErrSceneTableNotFound
	}
	if actor.Kind == "persona" && (addedByKind != "persona" || addedByID != actor.ID) {
		return SceneTableItem{}, fmt.Errorf("%w: an agent can only take off items it laid down itself", ErrSceneTableForbidden)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE scene_table_items
		SET removed_at = now(), removed_by_kind = $2, removed_by_id = $3::uuid, removed_by_name = $4
		WHERE id = $1::uuid`,
		itemID, actor.Kind, actor.ID, actor.Name,
	); err != nil {
		return SceneTableItem{}, err
	}

	_, removed, err := s.listSceneTableItems(ctx, tx, roomID, tbl.ID, actor.Kind == "persona")
	if err != nil {
		return SceneTableItem{}, err
	}
	var out SceneTableItem
	for _, it := range removed {
		if it.ID == itemID {
			out = it
			break
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return SceneTableItem{}, err
	}
	return out, nil
}

// CreateSceneStickyNote writes a sticky note on an open table.
// A person's note is firm at once; an agent's note is always faint.
// Attributing said_by to someone else requires a live source_message in this
// channel authored by that person or persona (from both people and agents).
func (s *Store) CreateSceneStickyNote(ctx context.Context, roomID, tableName string, actor SceneTableActor, in CreateSceneStickyInput) (SceneStickyNote, error) {
	if !isValidUUID(roomID) || !isValidUUID(actor.ID) {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	text := strings.TrimSpace(in.Text)
	if text == "" || utf8.RuneCountInString(text) > SceneStickyMaxRunes {
		return SceneStickyNote{}, fmt.Errorf("%w: sticky note text must be 1..%d characters", ErrSceneTableInvalid, SceneStickyMaxRunes)
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return SceneStickyNote{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	def, exists, err := loadSceneDefTx(ctx, tx, roomID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if !exists {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	if !tbl.Open {
		return SceneStickyNote{}, ErrSceneTableClosed
	}

	if actor.Kind == "persona" {
		if err := checkPersonaCanWriteTableTx(ctx, tx, roomID, actor.ID, true, true); err != nil {
			return SceneStickyNote{}, err
		}
	}

	saidKind := strings.TrimSpace(strings.ToLower(in.SaidByKind))
	saidID := strings.TrimSpace(in.SaidByID)
	saidName := actor.Name
	srcMsgID := strings.TrimSpace(in.SourceMessageID)
	var (
		hadSource  bool
		srcSnapEd  *time.Time
		srcIDParam *string
	)

	isOther := saidID != "" && !(saidKind == actor.Kind && saidID == actor.ID)
	if saidID == "" {
		saidKind = actor.Kind
		saidID = actor.ID
		saidName = actor.Name
	} else if !isOther {
		saidKind = actor.Kind
		saidID = actor.ID
		saidName = actor.Name
	}

	if isOther {
		if (saidKind != "human" && saidKind != "persona") || !isValidUUID(saidID) {
			return SceneStickyNote{}, fmt.Errorf("%w: saidBy must name a valid person or agent", ErrSceneTableInvalid)
		}
		if srcMsgID == "" || !isValidUUID(srcMsgID) {
			return SceneStickyNote{}, fmt.Errorf("%w: attributing a note to someone else requires a source message in this channel", ErrSceneTableInvalid)
		}
		var (
			senderUserID    *string
			senderPersonaID *string
			deletedAt       *time.Time
			editedAt        *time.Time
			authorName      string
		)
		err := tx.QueryRow(ctx, `
			SELECT m.sender_user_id::text, m.sender_persona_id::text, m.deleted_at, m.edited_at,
			       COALESCE(u.display_name, p.display_name, '')
			FROM messages m
			LEFT JOIN users u ON u.id = m.sender_user_id
			LEFT JOIN personas p ON p.id = m.sender_persona_id
			WHERE m.id = $1::uuid AND m.room_id = $2::uuid`,
			srcMsgID, roomID,
		).Scan(&senderUserID, &senderPersonaID, &deletedAt, &editedAt, &authorName)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return SceneStickyNote{}, fmt.Errorf("%w: source message must be in this channel", ErrSceneTableInvalid)
			}
			return SceneStickyNote{}, err
		}
		if deletedAt != nil {
			return SceneStickyNote{}, fmt.Errorf("%w: source message was deleted", ErrSceneTableInvalid)
		}
		if saidKind == "human" {
			if senderUserID == nil || *senderUserID != saidID {
				return SceneStickyNote{}, fmt.Errorf("%w: source message was not written by that person", ErrSceneTableInvalid)
			}
		} else {
			if senderPersonaID == nil || *senderPersonaID != saidID {
				return SceneStickyNote{}, fmt.Errorf("%w: source message was not written by that agent", ErrSceneTableInvalid)
			}
		}
		if strings.TrimSpace(authorName) == "" {
			return SceneStickyNote{}, fmt.Errorf("%w: could not resolve author of source message", ErrSceneTableInvalid)
		}
		saidName = authorName
		hadSource = true
		srcIDParam = &srcMsgID
		srcSnapEd = editedAt
	} else if srcMsgID != "" {
		if !isValidUUID(srcMsgID) {
			return SceneStickyNote{}, fmt.Errorf("%w: source message must be a valid message id", ErrSceneTableInvalid)
		}
		var (
			senderUserID    *string
			senderPersonaID *string
			deletedAt       *time.Time
			editedAt        *time.Time
		)
		err := tx.QueryRow(ctx, `
			SELECT sender_user_id::text, sender_persona_id::text, deleted_at, edited_at FROM messages
			WHERE id = $1::uuid AND room_id = $2::uuid`,
			srcMsgID, roomID,
		).Scan(&senderUserID, &senderPersonaID, &deletedAt, &editedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return SceneStickyNote{}, fmt.Errorf("%w: source message must be in this channel", ErrSceneTableInvalid)
			}
			return SceneStickyNote{}, err
		}
		if deletedAt != nil {
			return SceneStickyNote{}, fmt.Errorf("%w: source message was deleted", ErrSceneTableInvalid)
		}
		if actor.Kind == "human" {
			if senderUserID == nil || *senderUserID != actor.ID {
				return SceneStickyNote{}, fmt.Errorf("%w: source message was not written by you", ErrSceneTableInvalid)
			}
		} else {
			if senderPersonaID == nil || *senderPersonaID != actor.ID {
				return SceneStickyNote{}, fmt.Errorf("%w: source message was not written by you", ErrSceneTableInvalid)
			}
		}
		hadSource = true
		srcIDParam = &srcMsgID
		srcSnapEd = editedAt
	}

	noteState := "faint"
	var (
		tappedByID   *string
		tappedByName string
		tappedAt     *time.Time
	)
	if actor.Kind == "human" {
		noteState = "firm"
		idCopy := actor.ID
		now := time.Now().UTC()
		tappedByID = &idCopy
		tappedByName = actor.Name
		tappedAt = &now
	}

	var noteID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO scene_sticky_notes (
			room_id, table_name, text,
			said_by_kind, said_by_id, said_by_name,
			written_by_kind, written_by_id, written_by_name,
			had_source_message, source_message_id, source_message_edited_at,
			state, version, tapped_by_user_id, tapped_by_name, tapped_at
		) VALUES (
			$1::uuid, $2, $3,
			$4, $5::uuid, $6,
			$7, $8::uuid, $9,
			$10, $11::uuid, $12,
			$13, 1, $14::uuid, $15, $16
		) RETURNING id::text`,
		roomID, tbl.ID, text,
		saidKind, saidID, saidName,
		actor.Kind, actor.ID, actor.Name,
		hadSource, srcIDParam, srcSnapEd,
		noteState, tappedByID, tappedByName, tappedAt,
	).Scan(&noteID); err != nil {
		return SceneStickyNote{}, err
	}

	note, err := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SceneStickyNote{}, err
	}
	return note, nil
}

// ConfirmSceneStickyNote lets a person make a faint sticky note firm.
// Carries the expected version the person saw; if changed meanwhile, returns
// the current note along with ErrSceneTableConflict (HTTP 409).
func (s *Store) ConfirmSceneStickyNote(ctx context.Context, roomID, tableName, noteID string, actor SceneTableActor, expectedVersion int) (SceneStickyNote, error) {
	if actor.Kind != "human" || !isValidUUID(actor.ID) {
		return SceneStickyNote{}, fmt.Errorf("%w: only a person can confirm a sticky note", ErrSceneTableForbidden)
	}
	if expectedVersion < 1 {
		return SceneStickyNote{}, fmt.Errorf("%w: version is required", ErrSceneTableInvalid)
	}
	if !isValidUUID(roomID) || !isValidUUID(noteID) {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SceneStickyNote{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	def, exists, err := loadSceneDefTx(ctx, tx, roomID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if !exists {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}

	var (
		curState  string
		curVer    int
		removedAt *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT state, version, removed_at
		FROM scene_sticky_notes
		WHERE id = $1::uuid AND room_id = $2::uuid AND table_name = $3
		FOR UPDATE`,
		noteID, roomID, tbl.ID,
	).Scan(&curState, &curVer, &removedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SceneStickyNote{}, ErrSceneTableNotFound
		}
		return SceneStickyNote{}, err
	}
	if removedAt != nil {
		current, _ := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
		return current, ErrSceneTableConflict
	}
	if curVer != expectedVersion {
		current, _ := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
		return current, ErrSceneTableConflict
	}
	if curState == "firm" {
		current, err := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
		if err != nil {
			return SceneStickyNote{}, err
		}
		_ = tx.Commit(ctx)
		return current, nil
	}

	if _, err := tx.Exec(ctx, `
		UPDATE scene_sticky_notes
		SET state = 'firm', version = version + 1,
		    tapped_by_user_id = $2::uuid, tapped_by_name = $3, tapped_at = now()
		WHERE id = $1::uuid`,
		noteID, actor.ID, actor.Name,
	); err != nil {
		return SceneStickyNote{}, err
	}
	updated, err := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SceneStickyNote{}, err
	}
	return updated, nil
}

// UpdateSceneStickyNote edits a sticky note's text, incrementing version and
// marking it as changed. Firm notes can only be edited by a person; faint notes
// can be edited by a person or their writing agent. A positive version is
// required so stale writes cannot silently overwrite a note. When a person
// edits a firm note, confirmed-by moves to whoever changed it.
func (s *Store) UpdateSceneStickyNote(ctx context.Context, roomID, tableName, noteID string, actor SceneTableActor, text string, expectedVersion int) (SceneStickyNote, error) {
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > SceneStickyMaxRunes {
		return SceneStickyNote{}, fmt.Errorf("%w: sticky note text must be 1..%d characters", ErrSceneTableInvalid, SceneStickyMaxRunes)
	}
	if !isValidUUID(roomID) || !isValidUUID(noteID) || !isValidUUID(actor.ID) {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SceneStickyNote{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	def, exists, err := loadSceneDefTx(ctx, tx, roomID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if !exists {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}

	if actor.Kind == "persona" {
		if err := checkPersonaCanWriteTableTx(ctx, tx, roomID, actor.ID, true, false); err != nil {
			return SceneStickyNote{}, err
		}
	}

	var (
		curState    string
		curVer      int
		writtenKind string
		writtenID   string
		removedAt   *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT state, version, written_by_kind, written_by_id::text, removed_at
		FROM scene_sticky_notes
		WHERE id = $1::uuid AND room_id = $2::uuid AND table_name = $3
		FOR UPDATE`,
		noteID, roomID, tbl.ID,
	).Scan(&curState, &curVer, &writtenKind, &writtenID, &removedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SceneStickyNote{}, ErrSceneTableNotFound
		}
		return SceneStickyNote{}, err
	}
	if removedAt != nil {
		current, _ := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
		return current, ErrSceneTableConflict
	}
	if actor.Kind == "persona" {
		if curState == "firm" {
			return SceneStickyNote{}, fmt.Errorf("%w: only a person can change a firm note", ErrSceneTableForbidden)
		}
		if writtenKind != "persona" || writtenID != actor.ID {
			return SceneStickyNote{}, fmt.Errorf("%w: an agent can only change its own faint note", ErrSceneTableForbidden)
		}
		if curVer > SceneStickyMaxAgentEdits {
			return SceneStickyNote{}, fmt.Errorf("%w: an agent can edit a faint note at most %d times", ErrSceneTableRateLimited, SceneStickyMaxAgentEdits)
		}
	}
	if expectedVersion < 1 {
		return SceneStickyNote{}, fmt.Errorf("%w: version is required", ErrSceneTableInvalid)
	}
	if curVer != expectedVersion {
		current, _ := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
		return current, ErrSceneTableConflict
	}

	if actor.Kind == "human" && curState == "firm" {
		if _, err := tx.Exec(ctx, `
			UPDATE scene_sticky_notes
			SET text = $2, version = version + 1,
			    edited_at = now(), edited_by_kind = $3, edited_by_id = $4::uuid, edited_by_name = $5,
			    tapped_by_user_id = $4::uuid, tapped_by_name = $5, tapped_at = now()
			WHERE id = $1::uuid`,
			noteID, text, actor.Kind, actor.ID, actor.Name,
		); err != nil {
			return SceneStickyNote{}, err
		}
	} else {
		if _, err := tx.Exec(ctx, `
			UPDATE scene_sticky_notes
			SET text = $2, version = version + 1,
			    edited_at = now(), edited_by_kind = $3, edited_by_id = $4::uuid, edited_by_name = $5
			WHERE id = $1::uuid`,
			noteID, text, actor.Kind, actor.ID, actor.Name,
		); err != nil {
			return SceneStickyNote{}, err
		}
	}
	updated, err := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SceneStickyNote{}, err
	}
	return updated, nil
}

// RemoveSceneStickyNote takes a sticky note off a table, keeping it in history.
// A person may take off any note; an agent may take off only its own faint note.
func (s *Store) RemoveSceneStickyNote(ctx context.Context, roomID, tableName, noteID string, actor SceneTableActor) (SceneStickyNote, error) {
	if !isValidUUID(roomID) || !isValidUUID(noteID) || !isValidUUID(actor.ID) {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SceneStickyNote{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	def, exists, err := loadSceneDefTx(ctx, tx, roomID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if !exists {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	tbl, ok := def.findTable(tableName)
	if !ok {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}

	if actor.Kind == "persona" {
		if err := checkPersonaCanWriteTableTx(ctx, tx, roomID, actor.ID, true, false); err != nil {
			return SceneStickyNote{}, err
		}
	}

	var (
		curState    string
		writtenKind string
		writtenID   string
		removedAt   *time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT state, written_by_kind, written_by_id::text, removed_at
		FROM scene_sticky_notes
		WHERE id = $1::uuid AND room_id = $2::uuid AND table_name = $3
		FOR UPDATE`,
		noteID, roomID, tbl.ID,
	).Scan(&curState, &writtenKind, &writtenID, &removedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SceneStickyNote{}, ErrSceneTableNotFound
		}
		return SceneStickyNote{}, err
	}
	if removedAt != nil {
		return SceneStickyNote{}, ErrSceneTableNotFound
	}
	if actor.Kind == "persona" {
		if curState != "faint" || writtenKind != "persona" || writtenID != actor.ID {
			return SceneStickyNote{}, fmt.Errorf("%w: an agent can only take off its own faint note", ErrSceneTableForbidden)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE scene_sticky_notes
		SET removed_at = now(), removed_by_kind = $2, removed_by_id = $3::uuid, removed_by_name = $4
		WHERE id = $1::uuid`,
		noteID, actor.Kind, actor.ID, actor.Name,
	); err != nil {
		return SceneStickyNote{}, err
	}
	removed, err := getSceneStickyNoteTx(ctx, tx, roomID, tbl.ID, noteID)
	if err != nil {
		return SceneStickyNote{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SceneStickyNote{}, err
	}
	return removed, nil
}
