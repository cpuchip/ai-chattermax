package store

import (
	"context"
	"fmt"
	"time"
)

// TurnCounts holds turn counts across the rolling last hour and last 24 hours.
type TurnCounts struct {
	ServerRepliesHour    int `json:"serverRepliesHour"`
	ServerRepliesDay     int `json:"serverRepliesDay"`
	ServerDeliveriesHour int `json:"serverDeliveriesHour"`
	ServerDeliveriesDay  int `json:"serverDeliveriesDay"`
	ReportedTurnsHour    int `json:"reportedTurnsHour"`
	ReportedTurnsDay     int `json:"reportedTurnsDay"`
}

// PersonaTurnUsage holds one persona's room usage summary.
type PersonaTurnUsage struct {
	PersonaID   string `json:"personaId"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName"`
	Paused      bool   `json:"paused"`
	TurnCounts
}

// RoomUsage is the response payload for GET /api/rooms/{id}/usage.
type RoomUsage struct {
	RoomID        string             `json:"roomId"`
	RoomKind      string             `json:"roomKind"`
	WorkingUntil  *time.Time         `json:"workingUntil,omitempty"`
	WorkingPaused bool               `json:"workingPaused"`
	Note          string             `json:"note"`
	Totals        TurnCounts         `json:"totals"`
	Agents        []PersonaTurnUsage `json:"agents"`
}

// UsageCostNote explains clearly that turn counts are not flat spend.
const UsageCostNote = "Turns are not flat cost: later turns in a long session re-read earlier context and cost more than early ones."

// RecordRoomTurnEvent appends one turn-usage row ('reply', 'delivery', or 'reported').
func (s *Store) RecordRoomTurnEvent(ctx context.Context, roomID, personaID, source string) error {
	if roomID == "" || personaID == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO room_turn_events (room_id, persona_id, source)
		VALUES ($1, $2, $3)`, roomID, personaID, source)
	if err != nil {
		return fmt.Errorf("record room turn event: %w", err)
	}
	return nil
}

// GetRoomUsage returns server-counted replies/deliveries and client-reported
// turn acks for the last 1 hour and last 24 hours in roomID.
func (s *Store) GetRoomUsage(ctx context.Context, roomID string, now time.Time) (RoomUsage, error) {
	room, err := s.GetRoom(ctx, roomID)
	if err != nil {
		return RoomUsage{}, err
	}
	sinceHour := now.Add(-time.Hour)
	sinceDay := now.Add(-24 * time.Hour)

	granted, err := s.PersonasForRoom(ctx, roomID)
	if err != nil {
		return RoomUsage{}, err
	}
	byID := make(map[string]*PersonaTurnUsage, len(granted))
	order := make([]string, 0, len(granted))
	for _, p := range granted {
		u := &PersonaTurnUsage{
			PersonaID:   p.ID,
			Slug:        p.Slug,
			DisplayName: p.DisplayName,
			Paused:      p.Paused,
		}
		byID[p.ID] = u
		order = append(order, p.ID)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT e.persona_id::text, p.slug, p.display_name, p.paused, e.source,
		       COUNT(*) FILTER (WHERE e.created_at >= $2)::int AS hour_count,
		       COUNT(*)::int AS day_count
		FROM room_turn_events e
		JOIN personas p ON p.id = e.persona_id
		WHERE e.room_id = $1 AND e.created_at >= $3
		GROUP BY e.persona_id, p.slug, p.display_name, p.paused, e.source
		ORDER BY p.display_name`,
		roomID, sinceHour, sinceDay,
	)
	if err != nil {
		return RoomUsage{}, err
	}
	defer rows.Close()

	var totals TurnCounts
	for rows.Next() {
		var pid, slug, name, source string
		var paused bool
		var hourCount, dayCount int
		if err := rows.Scan(&pid, &slug, &name, &paused, &source, &hourCount, &dayCount); err != nil {
			return RoomUsage{}, err
		}
		u, ok := byID[pid]
		if !ok {
			u = &PersonaTurnUsage{
				PersonaID:   pid,
				Slug:        slug,
				DisplayName: name,
				Paused:      paused,
			}
			byID[pid] = u
			order = append(order, pid)
		}
		switch source {
		case "reply":
			u.ServerRepliesHour += hourCount
			u.ServerRepliesDay += dayCount
			totals.ServerRepliesHour += hourCount
			totals.ServerRepliesDay += dayCount
		case "delivery":
			u.ServerDeliveriesHour += hourCount
			u.ServerDeliveriesDay += dayCount
			totals.ServerDeliveriesHour += hourCount
			totals.ServerDeliveriesDay += dayCount
		case "reported":
			u.ReportedTurnsHour += hourCount
			u.ReportedTurnsDay += dayCount
			totals.ReportedTurnsHour += hourCount
			totals.ReportedTurnsDay += dayCount
		}
	}
	if err := rows.Err(); err != nil {
		return RoomUsage{}, err
	}

	agents := make([]PersonaTurnUsage, 0, len(order))
	for _, pid := range order {
		agents = append(agents, *byID[pid])
	}
	kind := room.RoomKind
	if kind == "" {
		kind = "people"
	}
	return RoomUsage{
		RoomID:        room.ID,
		RoomKind:      kind,
		WorkingUntil:  room.WorkingUntil,
		WorkingPaused: room.WorkingPaused,
		Note:          UsageCostNote,
		Totals:        totals,
		Agents:        agents,
	}, nil
}
