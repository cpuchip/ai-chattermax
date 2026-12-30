package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	SceneMaxLayers    = 32
	SceneMaxPlaces    = 64
	SceneMaxNameRunes = 64
	SceneMaxLabel     = 80
	SceneMinDim       = 100
	SceneMaxDim       = 8192
	SceneMaxZ         = 10000
	SceneMinVersion   = 1
	SceneMaxVersion   = 100
)

var (
	ErrSceneNotFound = errors.New("scene not found")
	ErrSceneInvalid  = errors.New("invalid scene")
)

var validPlaceKinds = map[string]bool{
	"door":    true,
	"chair":   true,
	"table":   true,
	"window":  true,
	"console": true,
	"figure":  true,
	"floor":   true,
	"line":    true,
}

var validLayerWhen = map[string]bool{
	"":       true,
	"always": true,
	"aboard": true,
	"empty":  true,
	"work":   true,
}

// SceneLayer is one painted image layer (or empty gray-box placeholder) in a room scene.
// File is the attachment UUID of a picture already sent in a message in the same channel.
// Optional X, Y, W, H, When, and Outline support cropped or conditional layers.
type SceneLayer struct {
	Name    string      `json:"name"`
	File    string      `json:"file"`
	Z       float64     `json:"z"`
	X       *float64    `json:"x,omitempty"`
	Y       *float64    `json:"y,omitempty"`
	W       *float64    `json:"w,omitempty"`
	H       *float64    `json:"h,omitempty"`
	When    string      `json:"when,omitempty"`
	Outline [][]float64 `json:"outline,omitempty"`
}

// SceneOutside is an optional exterior picture definition sharing the same layer rules.
type SceneOutside struct {
	Width  float64      `json:"width"`
	Height float64      `json:"height"`
	Layers []SceneLayer `json:"layers"`
}

// ScenePlace is one interactive or structural region in a room scene.
// Figure places may bind to a personaId and an optional dedicated layer name.
type ScenePlace struct {
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	Z         float64 `json:"z"`
	Label     string  `json:"label"`
	PersonaID string  `json:"personaId,omitempty"`
	Layer     string  `json:"layer,omitempty"`
	Open      *bool   `json:"open,omitempty"`
}

// SceneDefinition is the persisted JSON shape for a channel's room scene.
type SceneDefinition struct {
	Version int           `json:"version"`
	Width   float64       `json:"width"`
	Height  float64       `json:"height"`
	Layers  []SceneLayer  `json:"layers"`
	Places  []ScenePlace  `json:"places"`
	Outside *SceneOutside `json:"outside,omitempty"`
}

// SceneLayerStatus reports live availability for one layer. MissingReason is only
// populated when returning the view to a server owner or admin.
type SceneLayerStatus struct {
	Name          string `json:"name"`
	File          string `json:"file,omitempty"`
	URL           string `json:"url,omitempty"`
	Missing       bool   `json:"missing"`
	MissingReason string `json:"missingReason,omitempty"`
}

// RoomSceneRecord is a channel's saved scene along with live layer health.
type RoomSceneRecord struct {
	RoomID        string             `json:"roomId"`
	Scene         SceneDefinition    `json:"scene"`
	LayerStatuses []SceneLayerStatus `json:"layerStatuses"`
	UpdatedBy     string             `json:"updatedBy,omitempty"`
	UpdatedAt     time.Time          `json:"updatedAt"`
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validateSceneLayers(in []SceneLayer, maxW, maxH float64) ([]SceneLayer, map[string]bool, error) {
	if len(in) > SceneMaxLayers {
		return nil, nil, fmt.Errorf("%w: at most %d layers allowed", ErrSceneInvalid, SceneMaxLayers)
	}
	out := make([]SceneLayer, 0, len(in))
	layerNames := make(map[string]bool, len(in))
	for i, l := range in {
		name := strings.TrimSpace(l.Name)
		if name == "" || utf8.RuneCountInString(name) > SceneMaxNameRunes {
			return nil, nil, fmt.Errorf("%w: layer %d name must be 1..%d characters", ErrSceneInvalid, i, SceneMaxNameRunes)
		}
		key := strings.ToLower(name)
		if layerNames[key] {
			return nil, nil, fmt.Errorf("%w: duplicate layer name %q", ErrSceneInvalid, name)
		}
		layerNames[key] = true
		if !isFinite(l.Z) || l.Z < -SceneMaxZ || l.Z > SceneMaxZ {
			return nil, nil, fmt.Errorf("%w: layer %q z must be a finite number", ErrSceneInvalid, name)
		}
		fileID := strings.TrimSpace(l.File)
		if fileID != "" && !isValidUUID(fileID) {
			return nil, nil, fmt.Errorf("%w: layer %q file must be a valid attachment id", ErrSceneInvalid, name)
		}
		when := strings.TrimSpace(strings.ToLower(l.When))
		if !validLayerWhen[when] {
			return nil, nil, fmt.Errorf("%w: layer %q has unsupported when %q", ErrSceneInvalid, name, l.When)
		}
		hasRect := l.X != nil || l.Y != nil || l.W != nil || l.H != nil
		if hasRect {
			if l.X == nil || l.Y == nil || l.W == nil || l.H == nil {
				return nil, nil, fmt.Errorf("%w: layer %q must provide all of x, y, w, h together", ErrSceneInvalid, name)
			}
			if !isFinite(*l.X) || !isFinite(*l.Y) || !isFinite(*l.W) || !isFinite(*l.H) {
				return nil, nil, fmt.Errorf("%w: layer %q rect coordinates must be finite", ErrSceneInvalid, name)
			}
			if *l.W <= 0 || *l.H <= 0 || *l.W > maxW*2 || *l.H > maxH*2 {
				return nil, nil, fmt.Errorf("%w: layer %q width and height out of bounds", ErrSceneInvalid, name)
			}
			if *l.X < -maxW || *l.X > maxW*2 || *l.Y < -maxH || *l.Y > maxH*2 {
				return nil, nil, fmt.Errorf("%w: layer %q position out of bounds", ErrSceneInvalid, name)
			}
		}
		var cleanOutline [][]float64
		if len(l.Outline) > 0 {
			if len(l.Outline) > 64 {
				return nil, nil, fmt.Errorf("%w: layer %q outline has too many points", ErrSceneInvalid, name)
			}
			cleanOutline = make([][]float64, 0, len(l.Outline))
			for _, pt := range l.Outline {
				if len(pt) != 2 || !isFinite(pt[0]) || !isFinite(pt[1]) || pt[0] < -maxW || pt[0] > maxW*2 || pt[1] < -maxH || pt[1] > maxH*2 {
					return nil, nil, fmt.Errorf("%w: layer %q outline point out of bounds", ErrSceneInvalid, name)
				}
				cleanOutline = append(cleanOutline, []float64{pt[0], pt[1]})
			}
		}
		out = append(out, SceneLayer{
			Name:    name,
			File:    fileID,
			Z:       l.Z,
			X:       l.X,
			Y:       l.Y,
			W:       l.W,
			H:       l.H,
			When:    when,
			Outline: cleanOutline,
		})
	}
	return out, layerNames, nil
}

// ValidateScene normalizes and strictly validates a SceneDefinition against server limits.
func ValidateScene(in SceneDefinition) (SceneDefinition, error) {
	if in.Version < SceneMinVersion || in.Version > SceneMaxVersion {
		return SceneDefinition{}, fmt.Errorf("%w: version must be between %d and %d", ErrSceneInvalid, SceneMinVersion, SceneMaxVersion)
	}
	if !isFinite(in.Width) || !isFinite(in.Height) || in.Width < SceneMinDim || in.Width > SceneMaxDim || in.Height < SceneMinDim || in.Height > SceneMaxDim {
		return SceneDefinition{}, fmt.Errorf("%w: width and height must be finite numbers between %d and %d", ErrSceneInvalid, SceneMinDim, SceneMaxDim)
	}
	if len(in.Places) > SceneMaxPlaces {
		return SceneDefinition{}, fmt.Errorf("%w: at most %d places allowed", ErrSceneInvalid, SceneMaxPlaces)
	}

	layers, layerNames, err := validateSceneLayers(in.Layers, in.Width, in.Height)
	if err != nil {
		return SceneDefinition{}, err
	}

	var outside *SceneOutside
	if in.Outside != nil {
		if !isFinite(in.Outside.Width) || !isFinite(in.Outside.Height) || in.Outside.Width < SceneMinDim || in.Outside.Width > SceneMaxDim || in.Outside.Height < SceneMinDim || in.Outside.Height > SceneMaxDim {
			return SceneDefinition{}, fmt.Errorf("%w: outside width and height must be finite numbers between %d and %d", ErrSceneInvalid, SceneMinDim, SceneMaxDim)
		}
		outLayers, _, err := validateSceneLayers(in.Outside.Layers, in.Outside.Width, in.Outside.Height)
		if err != nil {
			return SceneDefinition{}, err
		}
		outside = &SceneOutside{
			Width:  in.Outside.Width,
			Height: in.Outside.Height,
			Layers: outLayers,
		}
	}

	out := SceneDefinition{
		Version: in.Version,
		Width:   in.Width,
		Height:  in.Height,
		Layers:  layers,
		Places:  make([]ScenePlace, 0, len(in.Places)),
		Outside: outside,
	}

	placeNames := make(map[string]bool, len(in.Places))
	for i, p := range in.Places {
		name := strings.TrimSpace(p.Name)
		if name == "" || utf8.RuneCountInString(name) > SceneMaxNameRunes {
			return SceneDefinition{}, fmt.Errorf("%w: place %d name must be 1..%d characters", ErrSceneInvalid, i, SceneMaxNameRunes)
		}
		key := strings.ToLower(name)
		if placeNames[key] {
			return SceneDefinition{}, fmt.Errorf("%w: duplicate place name %q", ErrSceneInvalid, name)
		}
		placeNames[key] = true
		kind := strings.TrimSpace(strings.ToLower(p.Kind))
		if !validPlaceKinds[kind] {
			return SceneDefinition{}, fmt.Errorf("%w: place %q has unsupported kind %q", ErrSceneInvalid, name, p.Kind)
		}
		if !isFinite(p.X) || !isFinite(p.Y) || !isFinite(p.W) || !isFinite(p.H) || !isFinite(p.Z) {
			return SceneDefinition{}, fmt.Errorf("%w: place %q coordinates must be finite numbers", ErrSceneInvalid, name)
		}
		if p.W <= 0 || p.H <= 0 || p.W > in.Width*2 || p.H > in.Height*2 {
			return SceneDefinition{}, fmt.Errorf("%w: place %q width and height must be positive and within bounds", ErrSceneInvalid, name)
		}
		if p.X < -in.Width || p.X > in.Width*2 || p.Y < -in.Height || p.Y > in.Height*2 || p.Z < -SceneMaxZ || p.Z > SceneMaxZ {
			return SceneDefinition{}, fmt.Errorf("%w: place %q position out of bounds", ErrSceneInvalid, name)
		}
		label := strings.TrimSpace(p.Label)
		if utf8.RuneCountInString(label) > SceneMaxLabel {
			return SceneDefinition{}, fmt.Errorf("%w: place %q label must be at most %d characters", ErrSceneInvalid, name, SceneMaxLabel)
		}
		personaID := strings.TrimSpace(p.PersonaID)
		if personaID != "" {
			if kind != "figure" {
				return SceneDefinition{}, fmt.Errorf("%w: place %q personaId is only valid for figure places", ErrSceneInvalid, name)
			}
			if !isValidUUID(personaID) {
				return SceneDefinition{}, fmt.Errorf("%w: place %q personaId must be a valid id", ErrSceneInvalid, name)
			}
		}
		layerRef := strings.TrimSpace(p.Layer)
		if layerRef != "" {
			if !layerNames[strings.ToLower(layerRef)] {
				return SceneDefinition{}, fmt.Errorf("%w: place %q references unknown layer %q", ErrSceneInvalid, name, layerRef)
			}
		}
		out.Places = append(out.Places, ScenePlace{
			Name:      name,
			Kind:      kind,
			X:         p.X,
			Y:         p.Y,
			W:         p.W,
			H:         p.H,
			Z:         p.Z,
			Label:     label,
			PersonaID: personaID,
			Layer:     layerRef,
			Open:      p.Open,
		})
	}
	return out, nil
}

// ChairNames returns the set of valid chair place names in the scene.
func (s SceneDefinition) ChairNames() map[string]bool {
	out := make(map[string]bool)
	for _, p := range s.Places {
		if p.Kind == "chair" {
			out[p.Name] = true
		}
	}
	return out
}

// validateSceneLayerFileTx verifies that fileID is a picture attachment in roomID,
// not removed, already bound to a sent message (message_id IS NOT NULL), and that
// the owning message is not deleted.
func validateSceneLayerFileTx(ctx context.Context, tx pgx.Tx, roomID, fileID string) error {
	var (
		kind       string
		removedAt  *time.Time
		messageID  *string
		msgDeleted *time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT a.kind, a.removed_at, a.message_id::text, m.deleted_at
		FROM message_attachments a
		LEFT JOIN messages m ON m.id = a.message_id
		WHERE a.id = $1::uuid AND a.room_id = $2::uuid`,
		fileID, roomID,
	).Scan(&kind, &removedAt, &messageID, &msgDeleted)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: layer file must be a picture already sent in this channel", ErrSceneInvalid)
		}
		return fmt.Errorf("check layer file: %w", err)
	}
	if kind != "image" {
		return fmt.Errorf("%w: layer file must be a picture", ErrSceneInvalid)
	}
	if removedAt != nil {
		return fmt.Errorf("%w: layer picture has been removed", ErrSceneInvalid)
	}
	if messageID == nil || *messageID == "" {
		return fmt.Errorf("%w: layer picture must already be sent in a message in this channel", ErrSceneInvalid)
	}
	if msgDeleted != nil {
		return fmt.Errorf("%w: layer picture's message was deleted", ErrSceneInvalid)
	}
	return nil
}

// SetRoomScene validates and persists a channel's room scene.
func (s *Store) SetRoomScene(ctx context.Context, roomID, updatedByUserID string, in SceneDefinition) (RoomSceneRecord, error) {
	if !isValidUUID(roomID) {
		return RoomSceneRecord{}, ErrSceneNotFound
	}
	clean, err := ValidateScene(in)
	if err != nil {
		return RoomSceneRecord{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RoomSceneRecord{}, fmt.Errorf("begin scene tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var serverID string
	if err := tx.QueryRow(ctx, `SELECT server_id::text FROM rooms WHERE id = $1::uuid`, roomID).Scan(&serverID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RoomSceneRecord{}, ErrSceneNotFound
		}
		return RoomSceneRecord{}, err
	}

	for _, l := range clean.Layers {
		if l.File != "" {
			if err := validateSceneLayerFileTx(ctx, tx, roomID, l.File); err != nil {
				return RoomSceneRecord{}, err
			}
		}
	}
	if clean.Outside != nil {
		for _, l := range clean.Outside.Layers {
			if l.File != "" {
				if err := validateSceneLayerFileTx(ctx, tx, roomID, l.File); err != nil {
					return RoomSceneRecord{}, err
				}
			}
		}
	}
	for _, p := range clean.Places {
		if p.PersonaID != "" {
			var exists bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM personas WHERE id = $1::uuid AND server_id = $2::uuid)`,
				p.PersonaID, serverID,
			).Scan(&exists); err != nil {
				return RoomSceneRecord{}, err
			}
			if !exists {
				return RoomSceneRecord{}, fmt.Errorf("%w: figure %q references unknown persona", ErrSceneInvalid, p.Name)
			}
		}
	}

	raw, err := json.Marshal(clean)
	if err != nil {
		return RoomSceneRecord{}, fmt.Errorf("marshal scene: %w", err)
	}
	var rec RoomSceneRecord
	var updatedBy *string
	if err := tx.QueryRow(ctx, `
		INSERT INTO room_scenes (room_id, scene_json, updated_by, updated_at)
		VALUES ($1::uuid, $2::jsonb, $3::uuid, now())
		ON CONFLICT (room_id) DO UPDATE
		SET scene_json = EXCLUDED.scene_json, updated_by = EXCLUDED.updated_by, updated_at = now()
		RETURNING room_id::text, updated_by::text, updated_at`,
		roomID, raw, nullIfEmpty(updatedByUserID),
	).Scan(&rec.RoomID, &updatedBy, &rec.UpdatedAt); err != nil {
		return RoomSceneRecord{}, fmt.Errorf("upsert room scene: %w", err)
	}
	if updatedBy != nil {
		rec.UpdatedBy = *updatedBy
	}
	statuses, err := s.resolveSceneLayerStatusesTx(ctx, tx, roomID, clean.Layers, true)
	if err != nil {
		return RoomSceneRecord{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RoomSceneRecord{}, err
	}
	rec.Scene = clean
	rec.LayerStatuses = statuses
	return rec, nil
}

// GetRoomScene loads a channel's room scene with live layer health.
// includeReasons should be true only for server owners and admins.
func (s *Store) GetRoomScene(ctx context.Context, roomID string, includeReasons bool) (RoomSceneRecord, bool, error) {
	if !isValidUUID(roomID) {
		return RoomSceneRecord{}, false, nil
	}
	var (
		raw       []byte
		updatedBy *string
		updatedAt time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT scene_json, updated_by::text, updated_at
		FROM room_scenes
		WHERE room_id = $1::uuid`, roomID,
	).Scan(&raw, &updatedBy, &updatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RoomSceneRecord{}, false, nil
		}
		return RoomSceneRecord{}, false, err
	}
	var def SceneDefinition
	if err := json.Unmarshal(raw, &def); err != nil {
		return RoomSceneRecord{}, false, fmt.Errorf("decode scene: %w", err)
	}
	if def.Layers == nil {
		def.Layers = []SceneLayer{}
	}
	if def.Places == nil {
		def.Places = []ScenePlace{}
	}
	statuses, err := s.resolveSceneLayerStatuses(ctx, roomID, def.Layers, includeReasons)
	if err != nil {
		return RoomSceneRecord{}, false, err
	}
	rec := RoomSceneRecord{
		RoomID:        roomID,
		Scene:         def,
		LayerStatuses: statuses,
		UpdatedAt:     updatedAt,
	}
	if updatedBy != nil {
		rec.UpdatedBy = *updatedBy
	}
	return rec, true, nil
}

// DeleteRoomScene removes a channel's scene definition along with any table
// items and sticky notes belonging to that room's scene.
func (s *Store) DeleteRoomScene(ctx context.Context, roomID string) (bool, error) {
	if !isValidUUID(roomID) {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM scene_table_items WHERE room_id = $1::uuid`, roomID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM scene_sticky_notes WHERE room_id = $1::uuid`, roomID); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM room_scenes WHERE room_id = $1::uuid`, roomID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// RoomHasScene reports whether roomID has a saved scene.
func (s *Store) RoomHasScene(ctx context.Context, roomID string) (bool, error) {
	if !isValidUUID(roomID) {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_scenes WHERE room_id = $1::uuid)`, roomID).Scan(&ok)
	return ok, err
}

func (s *Store) attachRoomHasScene(ctx context.Context, rooms []Room) error {
	if len(rooms) == 0 {
		return nil
	}
	ids := make([]string, len(rooms))
	for i, r := range rooms {
		ids[i] = r.ID
	}
	rows, err := s.pool.Query(ctx, `SELECT room_id::text FROM room_scenes WHERE room_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	has := make(map[string]bool)
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			return err
		}
		has[rid] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range rooms {
		rooms[i].HasScene = has[rooms[i].ID]
	}
	return nil
}

type layerFileRow struct {
	kind       string
	removedAt  *time.Time
	messageID  *string
	msgDeleted *time.Time
}

func evaluateLayerStatuses(layers []SceneLayer, files map[string]layerFileRow, includeReasons bool) []SceneLayerStatus {
	out := make([]SceneLayerStatus, 0, len(layers))
	for _, l := range layers {
		st := SceneLayerStatus{Name: l.Name}
		if l.File == "" {
			st.Missing = true
			if includeReasons {
				st.MissingReason = "no picture file assigned"
			}
			out = append(out, st)
			continue
		}
		row, ok := files[l.File]
		if !ok {
			st.Missing = true
			if includeReasons {
				st.MissingReason = "picture file is missing from this channel"
			}
			out = append(out, st)
			continue
		}
		if row.kind != "image" {
			st.Missing = true
			if includeReasons {
				st.MissingReason = "file is not a picture"
			}
			out = append(out, st)
			continue
		}
		if row.removedAt != nil {
			st.Missing = true
			if includeReasons {
				st.MissingReason = "picture file was removed"
			}
			out = append(out, st)
			continue
		}
		if row.messageID == nil || *row.messageID == "" {
			st.Missing = true
			if includeReasons {
				st.MissingReason = "picture was never sent in a message"
			}
			out = append(out, st)
			continue
		}
		if row.msgDeleted != nil {
			st.Missing = true
			if includeReasons {
				st.MissingReason = "the message carrying this picture was deleted"
			}
			out = append(out, st)
			continue
		}
		st.File = l.File
		st.URL = "/api/files/" + l.File
		st.Missing = false
		out = append(out, st)
	}
	return out
}

func (s *Store) resolveSceneLayerStatuses(ctx context.Context, roomID string, layers []SceneLayer, includeReasons bool) ([]SceneLayerStatus, error) {
	return queryLayerStatuses(ctx, s.pool, roomID, layers, includeReasons)
}

func (s *Store) resolveSceneLayerStatusesTx(ctx context.Context, tx pgx.Tx, roomID string, layers []SceneLayer, includeReasons bool) ([]SceneLayerStatus, error) {
	return queryLayerStatuses(ctx, tx, roomID, layers, includeReasons)
}

type sceneQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queryLayerStatuses(ctx context.Context, q sceneQueryer, roomID string, layers []SceneLayer, includeReasons bool) ([]SceneLayerStatus, error) {
	ids := make([]string, 0, len(layers))
	seen := make(map[string]bool)
	for _, l := range layers {
		if l.File != "" && isValidUUID(l.File) && !seen[l.File] {
			seen[l.File] = true
			ids = append(ids, l.File)
		}
	}
	files := make(map[string]layerFileRow, len(ids))
	if len(ids) > 0 {
		rows, err := q.Query(ctx, `
			SELECT a.id::text, a.kind, a.removed_at, a.message_id::text, m.deleted_at
			FROM message_attachments a
			LEFT JOIN messages m ON m.id = a.message_id
			WHERE a.room_id = $1::uuid AND a.id = ANY($2::uuid[])`,
			roomID, ids,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var r layerFileRow
			if err := rows.Scan(&id, &r.kind, &r.removedAt, &r.messageID, &r.msgDeleted); err != nil {
				return nil, err
			}
			files[id] = r
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return evaluateLayerStatuses(layers, files, includeReasons), nil
}
