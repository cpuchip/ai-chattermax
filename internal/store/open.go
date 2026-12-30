package store

import (
	"context"
	"sort"
	"strings"
	"time"
)

// OpenBoard groups every open card and task (plus items finished in the last
// 7 days) across the rooms a viewer can open right now. Computed live from the
// existing cards and tasks tables with zero secondary table.
type OpenBoard struct {
	ServerID     string     `json:"serverId,omitempty"`
	WaitingCount int        `json:"waitingCount"`
	WaitsForYou  []OpenItem `json:"waitsForYou"`
	Stuck        []OpenItem `json:"stuck"`
	Working      []OpenItem `json:"working"`
	FinishedWeek []OpenItem `json:"finishedWeek"`
	GeneratedAt  time.Time  `json:"generatedAt"`
}

// OpenItem is one card or task row in OpenBoard.
type OpenItem struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"`  // "card" | "task"
	Group           string    `json:"group"` // "waits_for_you" | "stuck" | "working" | "finished_week"
	ServerID        string    `json:"serverId"`
	ServerName      string    `json:"serverName"`
	RoomID          string    `json:"roomId"`
	RoomName        string    `json:"roomName"`
	RoomVisibility  string    `json:"roomVisibility"`
	RoomKind        string    `json:"roomKind"`
	RoomStopped     bool      `json:"roomStopped"`
	Title           string    `json:"title"`
	Needed          string    `json:"needed"`
	Who             string    `json:"who,omitempty"`
	State           string    `json:"state"`
	WaitingFor      string    `json:"waitingFor,omitempty"`
	WaiterCount     int       `json:"waiterCount"`
	CountsOnBadge   bool      `json:"countsOnBadge"`
	PendingUndo     bool      `json:"pendingUndo,omitempty"`
	SourceMessageID string    `json:"sourceMessageId,omitempty"`
	StuckReason     string    `json:"stuckReason,omitempty"`
	PromisedByName  string    `json:"promisedByName,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
	Card            *CardView `json:"card,omitempty"`
}

type openRoomMeta struct {
	id         string
	serverID   string
	serverName string
	name       string
	visibility string
	roomKind   string
	stopped    bool
	notifMode  string // "" | "called" | "silent"
}

func emptyOpenBoard(serverID string, now time.Time) OpenBoard {
	return OpenBoard{
		ServerID:     serverID,
		WaitsForYou:  []OpenItem{},
		Stuck:        []OpenItem{},
		Working:      []OpenItem{},
		FinishedWeek: []OpenItem{},
		GeneratedAt:  now,
	}
}

func (s *Store) accessibleRoomsForOpen(ctx context.Context, actor TaskActor, serverID, roomID string) ([]openRoomMeta, error) {
	serverID = strings.TrimSpace(serverID)
	roomID = strings.TrimSpace(roomID)
	if serverID != "" && !isValidUUID(serverID) {
		return nil, nil
	}
	if roomID != "" && !isValidUUID(roomID) {
		return nil, nil
	}
	var rows interface {
		Next() bool
		Scan(...any) error
		Close()
		Err() error
	}
	var err error
	if actor.Kind == "user" {
		if roomID != "" {
			rows, err = s.pool.Query(ctx, `
				SELECT r.id::text, r.server_id::text, sv.name, r.name, r.visibility, r.room_kind,
				       r.working_paused, COALESCE(np.mode, '')
				FROM rooms r
				JOIN servers sv ON sv.id = r.server_id
				JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $1
				LEFT JOIN room_notification_prefs np ON np.room_id = r.id AND np.user_id = $1
				WHERE r.id = $2
				  AND (r.visibility = 'public'
				       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $1))
				ORDER BY sv.name, r.name`, actor.ID, roomID)
		} else if serverID != "" {
			rows, err = s.pool.Query(ctx, `
				SELECT r.id::text, r.server_id::text, sv.name, r.name, r.visibility, r.room_kind,
				       r.working_paused, COALESCE(np.mode, '')
				FROM rooms r
				JOIN servers sv ON sv.id = r.server_id
				JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $1
				LEFT JOIN room_notification_prefs np ON np.room_id = r.id AND np.user_id = $1
				WHERE r.server_id = $2
				  AND (r.visibility = 'public'
				       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $1))
				ORDER BY sv.name, r.name`, actor.ID, serverID)
		} else {
			rows, err = s.pool.Query(ctx, `
				SELECT r.id::text, r.server_id::text, sv.name, r.name, r.visibility, r.room_kind,
				       r.working_paused, COALESCE(np.mode, '')
				FROM rooms r
				JOIN servers sv ON sv.id = r.server_id
				JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $1
				LEFT JOIN room_notification_prefs np ON np.room_id = r.id AND np.user_id = $1
				WHERE (r.visibility = 'public'
				       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $1))
				ORDER BY sv.name, r.name`, actor.ID)
		}
	} else {
		if serverID != "" {
			rows, err = s.pool.Query(ctx, `
				SELECT r.id::text, r.server_id::text, sv.name, r.name, r.visibility, r.room_kind,
				       r.working_paused, ''
				FROM rooms r
				JOIN servers sv ON sv.id = r.server_id
				JOIN persona_room_grants g ON g.room_id = r.id AND g.persona_id = $1
				WHERE r.server_id = $2
				ORDER BY sv.name, r.name`, actor.ID, serverID)
		} else {
			rows, err = s.pool.Query(ctx, `
				SELECT r.id::text, r.server_id::text, sv.name, r.name, r.visibility, r.room_kind,
				       r.working_paused, ''
				FROM rooms r
				JOIN servers sv ON sv.id = r.server_id
				JOIN persona_room_grants g ON g.room_id = r.id AND g.persona_id = $1
				ORDER BY sv.name, r.name`, actor.ID)
		}
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openRoomMeta
	for rows.Next() {
		var rm openRoomMeta
		if err := rows.Scan(&rm.id, &rm.serverID, &rm.serverName, &rm.name, &rm.visibility, &rm.roomKind, &rm.stopped, &rm.notifMode); err != nil {
			return nil, err
		}
		out = append(out, rm)
	}
	return out, rows.Err()
}

// quietRuleForOpen mirrors isRoomNotifQuietTx in memory using the already
// fetched room kind and notification mode.
func quietRuleForOpen(rm openRoomMeta, isCard bool, humanInvolved bool) bool {
	if rm.notifMode == "silent" {
		return true
	}
	if rm.roomKind == "working" {
		if rm.stopped && isCard {
			return true
		}
		if isCard {
			return false
		}
		return !humanInvolved
	}
	return false
}

// ListOpenForUser returns the live cross-room OpenBoard for a signed-in person.
func (s *Store) ListOpenForUser(ctx context.Context, userID, serverID string) (OpenBoard, error) {
	now := time.Now()
	if !isValidUUID(userID) {
		return emptyOpenBoard(serverID, now), nil
	}
	return s.listOpen(ctx, TaskActor{Kind: "user", ID: userID}, serverID, "", now)
}

// ListOpenForUserInRoom returns the live per-viewer OpenBoard scoped to a single
// accessible room (used for the gray room's private chair view).
func (s *Store) ListOpenForUserInRoom(ctx context.Context, userID, roomID string) (OpenBoard, error) {
	now := time.Now()
	if !isValidUUID(userID) || !isValidUUID(roomID) {
		return emptyOpenBoard("", now), nil
	}
	return s.listOpen(ctx, TaskActor{Kind: "user", ID: userID}, "", roomID, now)
}

// ListOpenForPersona returns the live read-only OpenBoard for a persona across
// its granted rooms. Pending/partial card answers remain hidden until finalized.
func (s *Store) ListOpenForPersona(ctx context.Context, personaID, serverID string) (OpenBoard, error) {
	now := time.Now()
	if !isValidUUID(personaID) {
		return emptyOpenBoard(serverID, now), nil
	}
	return s.listOpen(ctx, TaskActor{Kind: "persona", ID: personaID}, serverID, "", now)
}

func (s *Store) listOpen(ctx context.Context, actor TaskActor, serverID, roomID string, now time.Time) (OpenBoard, error) {
	serverID = strings.TrimSpace(serverID)
	board := emptyOpenBoard(serverID, now)
	forPersona := actor.Kind == "persona"

	rooms, err := s.accessibleRoomsForOpen(ctx, actor, serverID, roomID)
	if err != nil {
		return OpenBoard{}, err
	}
	if len(rooms) == 0 {
		return board, nil
	}
	roomByID := make(map[string]openRoomMeta, len(rooms))
	roomIDs := make([]string, 0, len(rooms))
	for _, rm := range rooms {
		roomByID[rm.id] = rm
		roomIDs = append(roomIDs, rm.id)
	}

	weekAgo := now.Add(-7 * 24 * time.Hour)

	// 1. Batched cards (exclude withdrawn; include open + last 7 days answered).
	cRows, err := s.pool.Query(ctx, `
		SELECT `+cardSelectCols+`
		FROM cards
		WHERE room_id = ANY($1::uuid[])
		  AND state <> 'withdrawn'
		  AND (state = 'open'
		       OR (pending_until IS NOT NULL AND pending_until > $2)
		       OR updated_at > $3)
		ORDER BY created_at ASC`, roomIDs, now, weekAgo)
	if err != nil {
		return OpenBoard{}, err
	}
	var rawCards []rawCard
	cardIDs := make([]string, 0)
	waiterUserSet := map[string]bool{}
	for cRows.Next() {
		c, serr := scanRawCard(cRows)
		if serr != nil {
			cRows.Close()
			return OpenBoard{}, serr
		}
		rawCards = append(rawCards, c)
		cardIDs = append(cardIDs, c.id)
		for _, uid := range c.waitingOnIDs {
			waiterUserSet[uid] = true
		}
	}
	cRows.Close()
	if err := cRows.Err(); err != nil {
		return OpenBoard{}, err
	}

	// Batched card answers.
	answersByCard := map[string][]CardAnswer{}
	if len(cardIDs) > 0 {
		aRows, aerr := s.pool.Query(ctx, `
			SELECT a.card_id::text, a.user_id::text, u.display_name, a.choice,
			       COALESCE(a.piece_id,''), COALESCE(a.piece_version,0),
			       a.note, a.answered_at
			FROM card_answers a
			JOIN users u ON u.id = a.user_id
			WHERE a.card_id = ANY($1::uuid[])
			ORDER BY a.answered_at, u.display_name`, cardIDs)
		if aerr != nil {
			return OpenBoard{}, aerr
		}
		for aRows.Next() {
			var cid string
			var a CardAnswer
			if serr := aRows.Scan(&cid, &a.ByID, &a.By, &a.Choice, &a.PieceID, &a.PieceVersion, &a.Note, &a.AnsweredAt); serr != nil {
				aRows.Close()
				return OpenBoard{}, serr
			}
			answersByCard[cid] = append(answersByCard[cid], a)
		}
		aRows.Close()
		if err := aRows.Err(); err != nil {
			return OpenBoard{}, err
		}
	}

	// Batched waiter names + room membership flags (avoids N+1 per card).
	waiterNames := map[string]string{}
	waiterRoomAccess := map[string]bool{}
	if len(waiterUserSet) > 0 {
		wIDs := make([]string, 0, len(waiterUserSet))
		for uid := range waiterUserSet {
			wIDs = append(wIDs, uid)
		}
		uRows, uerr := s.pool.Query(ctx, `SELECT id::text, display_name FROM users WHERE id = ANY($1::uuid[])`, wIDs)
		if uerr != nil {
			return OpenBoard{}, uerr
		}
		for uRows.Next() {
			var id, name string
			if serr := uRows.Scan(&id, &name); serr != nil {
				uRows.Close()
				return OpenBoard{}, serr
			}
			waiterNames[id] = name
		}
		uRows.Close()
		if err := uRows.Err(); err != nil {
			return OpenBoard{}, err
		}
		accRows, aerr := s.pool.Query(ctx, `
			SELECT r.id::text, sm.user_id::text
			FROM rooms r
			JOIN server_members sm ON sm.server_id = r.server_id
			WHERE r.id = ANY($1::uuid[])
			  AND sm.user_id = ANY($2::uuid[])
			  AND (r.visibility = 'public'
			       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = sm.user_id))`,
			roomIDs, wIDs)
		if aerr != nil {
			return OpenBoard{}, aerr
		}
		for accRows.Next() {
			var rid, uid string
			if serr := accRows.Scan(&rid, &uid); serr != nil {
				accRows.Close()
				return OpenBoard{}, serr
			}
			waiterRoomAccess[rid+"|"+uid] = true
		}
		accRows.Close()
		if err := accRows.Err(); err != nil {
			return OpenBoard{}, err
		}
	}

	// 2. Batched tasks (non-deleted; open + finished within last 7 days).
	tRows, err := s.pool.Query(ctx, `
		SELECT t.id, t.server_id, t.room_id, t.rev, t.kind, t.title,
		       t.source_message_id::text, t.face_attachment_id::text, t.face_line,
		       t.state, t.stuck_reason, t.stuck_by_kind,
		       t.promised_by_kind, t.promised_by_id::text, t.promised_by_name, t.promised_text, t.promised_at,
		       t.asked_kind, t.asked_id::text, t.asked_name,
		       t.goal_version, t.handin_version,
		       t.created_by_kind, t.created_by_id::text, t.created_by_name, t.created_reason,
		       t.deleted_at,
		       t.last_used_at, t.created_at, t.updated_at,
		       CASE WHEN t.source_message_id IS NOT NULL AND m.deleted_at IS NULL THEN t.source_message_id::text ELSE '' END
		FROM tasks t
		LEFT JOIN messages m ON m.id = t.source_message_id
		WHERE t.room_id = ANY($1::uuid[])
		  AND t.deleted_at IS NULL
		  AND (t.state <> 'finished' OR t.updated_at > $2)
		ORDER BY t.created_at ASC`, roomIDs, weekAgo)
	if err != nil {
		return OpenBoard{}, err
	}
	var rawTasks []rawTask
	taskIDs := make([]string, 0)
	liveSourceMsg := map[string]string{}
	for tRows.Next() {
		var t rawTask
		var srcMsg string
		if serr := tRows.Scan(
			&t.id, &t.serverID, &t.roomID, &t.rev, &t.kind, &t.title,
			&t.sourceMessageID, &t.faceAttachmentID, &t.faceLine,
			&t.state, &t.stuckReason, &t.stuckByKind,
			&t.promisedByKind, &t.promisedByID, &t.promisedByName, &t.promisedText, &t.promisedAt,
			&t.askedKind, &t.askedID, &t.askedName,
			&t.goalVersion, &t.handinVersion,
			&t.createdByKind, &t.createdByID, &t.createdByName, &t.createdReason,
			&t.deletedAt,
			&t.lastUsedAt, &t.createdAt, &t.updatedAt,
			&srcMsg,
		); serr != nil {
			tRows.Close()
			return OpenBoard{}, serr
		}
		rawTasks = append(rawTasks, t)
		taskIDs = append(taskIDs, t.id)
		if srcMsg != "" {
			liveSourceMsg[t.id] = srcMsg
		}
	}
	tRows.Close()
	if err := tRows.Err(); err != nil {
		return OpenBoard{}, err
	}

	// Batched task builders, goals, criteria, handins, checks.
	type critLite struct {
		name          string
		personDecides bool
	}
	buildersByTask := map[string]map[string]bool{}
	goalByTask := map[string]struct {
		id       string
		redacted bool
		criteria []critLite
	}{}
	handinGoalByTask := map[string]int{}
	checksByTask := map[string][]struct {
		goalVersion   int
		handinVersion int
		checkerKind   string
		verdict       string
		names         []string
		superseded    bool
	}{}
	if len(taskIDs) > 0 {
		bRows, berr := s.pool.Query(ctx, `
			SELECT task_id::text, actor_kind, actor_id::text
			FROM task_builders
			WHERE task_id = ANY($1::uuid[])`, taskIDs)
		if berr != nil {
			return OpenBoard{}, berr
		}
		for bRows.Next() {
			var tid, ak, aid string
			if serr := bRows.Scan(&tid, &ak, &aid); serr != nil {
				bRows.Close()
				return OpenBoard{}, serr
			}
			m := buildersByTask[tid]
			if m == nil {
				m = map[string]bool{}
				buildersByTask[tid] = m
			}
			m[ak+":"+aid] = true
		}
		bRows.Close()
		if err := bRows.Err(); err != nil {
			return OpenBoard{}, err
		}

		gRows, gerr := s.pool.Query(ctx, `
			SELECT gv.task_id::text, gv.id::text, gv.redacted_at IS NOT NULL
			FROM task_goal_versions gv
			JOIN tasks t ON t.id = gv.task_id AND t.goal_version = gv.version
			WHERE gv.task_id = ANY($1::uuid[])`, taskIDs)
		if gerr != nil {
			return OpenBoard{}, gerr
		}
		var goalVersionIDs []string
		taskByGoalVersion := map[string]string{}
		for gRows.Next() {
			var tid, gid string
			var redacted bool
			if serr := gRows.Scan(&tid, &gid, &redacted); serr != nil {
				gRows.Close()
				return OpenBoard{}, serr
			}
			goalByTask[tid] = struct {
				id       string
				redacted bool
				criteria []critLite
			}{id: gid, redacted: redacted}
			goalVersionIDs = append(goalVersionIDs, gid)
			taskByGoalVersion[gid] = tid
		}
		gRows.Close()
		if err := gRows.Err(); err != nil {
			return OpenBoard{}, err
		}

		if len(goalVersionIDs) > 0 {
			crRows, cerr := s.pool.Query(ctx, `
				SELECT goal_version_id::text, name, human_only
				FROM task_goal_criteria
				WHERE goal_version_id = ANY($1::uuid[])
				ORDER BY position ASC`, goalVersionIDs)
			if cerr != nil {
				return OpenBoard{}, cerr
			}
			for crRows.Next() {
				var gvid, name string
				var humanOnly bool
				if serr := crRows.Scan(&gvid, &name, &humanOnly); serr != nil {
					crRows.Close()
					return OpenBoard{}, serr
				}
				tid := taskByGoalVersion[gvid]
				g := goalByTask[tid]
				g.criteria = append(g.criteria, critLite{name: name, personDecides: humanOnly})
				goalByTask[tid] = g
			}
			crRows.Close()
			if err := crRows.Err(); err != nil {
				return OpenBoard{}, err
			}
		}

		hRows, herr := s.pool.Query(ctx, `
			SELECT h.task_id::text, h.goal_version
			FROM task_handins h
			JOIN tasks t ON t.id = h.task_id AND t.handin_version = h.version
			WHERE h.task_id = ANY($1::uuid[])`, taskIDs)
		if herr != nil {
			return OpenBoard{}, herr
		}
		for hRows.Next() {
			var tid string
			var gv int
			if serr := hRows.Scan(&tid, &gv); serr != nil {
				hRows.Close()
				return OpenBoard{}, serr
			}
			handinGoalByTask[tid] = gv
		}
		hRows.Close()
		if err := hRows.Err(); err != nil {
			return OpenBoard{}, err
		}

		ckRows, ckerr := s.pool.Query(ctx, `
			SELECT task_id::text, goal_version, handin_version, checker_kind, verdict, criteria_names, superseded_at IS NOT NULL
			FROM task_checks
			WHERE task_id = ANY($1::uuid[])
			ORDER BY created_at ASC`, taskIDs)
		if ckerr != nil {
			return OpenBoard{}, ckerr
		}
		for ckRows.Next() {
			var tid string
			var row struct {
				goalVersion   int
				handinVersion int
				checkerKind   string
				verdict       string
				names         []string
				superseded    bool
			}
			if serr := ckRows.Scan(&tid, &row.goalVersion, &row.handinVersion, &row.checkerKind, &row.verdict, &row.names, &row.superseded); serr != nil {
				ckRows.Close()
				return OpenBoard{}, serr
			}
			checksByTask[tid] = append(checksByTask[tid], row)
		}
		ckRows.Close()
		if err := ckRows.Err(); err != nil {
			return OpenBoard{}, err
		}
	}

	// 3. Batched "part_of" waiter counts, strictly filtered to rooms the viewer can open!
	waiterCounts := map[string]int{}
	allTargetIDs := make([]string, 0, len(cardIDs)+len(taskIDs))
	allTargetIDs = append(allTargetIDs, cardIDs...)
	allTargetIDs = append(allTargetIDs, taskIDs...)
	if len(allTargetIDs) > 0 {
		lRows, lerr := s.pool.Query(ctx, `
			SELECT tl.target_id::text, COUNT(DISTINCT src.id)
			FROM task_links tl
			JOIN tasks src ON src.id = tl.task_id
			WHERE tl.relation = 'part_of'
			  AND tl.target_kind IN ('task', 'card')
			  AND tl.target_id = ANY($1::uuid[])
			  AND src.deleted_at IS NULL
			  AND src.state <> 'finished'
			  AND src.room_id = ANY($2::uuid[])
			GROUP BY tl.target_id`, allTargetIDs, roomIDs)
		if lerr != nil {
			return OpenBoard{}, lerr
		}
		for lRows.Next() {
			var targetID string
			var cnt int
			if serr := lRows.Scan(&targetID, &cnt); serr != nil {
				lRows.Close()
				return OpenBoard{}, serr
			}
			waiterCounts[targetID] = cnt
		}
		lRows.Close()
		if err := lRows.Err(); err != nil {
			return OpenBoard{}, err
		}
	}

	// Build card items.
	for _, c := range rawCards {
		rm := roomByID[c.roomID]
		answers := answersByCard[c.id]
		if answers == nil {
			answers = []CardAnswer{}
		}
		waiters := make([]CardWaiter, 0, len(c.waitingOnIDs))
		gone := make([]CardWaiter, 0)
		waitingNames := make([]string, 0, len(c.waitingOnIDs))
		for _, uid := range c.waitingOnIDs {
			name, ok := waiterNames[uid]
			if !ok {
				w := CardWaiter{ID: uid, Name: "removed member"}
				waiters = append(waiters, w)
				gone = append(gone, w)
				continue
			}
			w := CardWaiter{ID: uid, Name: name}
			waiters = append(waiters, w)
			if !waiterRoomAccess[c.roomID+"|"+uid] {
				gone = append(gone, w)
			} else {
				waitingNames = append(waitingNames, name)
			}
		}

		// Build CardView via the single shared constructor in cards.go so new fields
		// (suggest, against, etc.) can never drift between rooms and /open.
		cv := newCardView(c, waiters, gone, answers, forPersona, now)
		if forPersona && c.notifiedAt == nil {
			cv.Answers = []CardAnswer{}
			cv.PendingUntil = nil
			cv.NotifiedAt = nil
			cv.WakeStatus = ""
			cv.WakeMessageID = ""
			cv.UpdatedAt = c.personaUpdatedAt
			if c.state == "answered" {
				cv.State = "open"
			}
		}

		isWaitingOnMe := false
		myAnswered := false
		if !forPersona {
			for _, uid := range c.waitingOnIDs {
				if uid == actor.ID {
					isWaitingOnMe = true
					break
				}
			}
			for _, a := range answers {
				if a.ByID == actor.ID {
					myAnswered = true
					break
				}
			}
		}
		pendingWindow := c.pendingUntil != nil && now.Before(*c.pendingUntil)
		myUndoable := myAnswered && c.notifiedAt == nil && (c.state == "open" || pendingWindow)
		finalized := c.state == "answered" && !pendingWindow

		item := OpenItem{
			ID:             c.id,
			Kind:           "card",
			ServerID:       rm.serverID,
			ServerName:     rm.serverName,
			RoomID:         rm.id,
			RoomName:       rm.name,
			RoomVisibility: rm.visibility,
			RoomKind:       rm.roomKind,
			RoomStopped:    rm.stopped,
			Title:          c.title,
			Who:            c.ownerPersonaName,
			State:          cv.State,
			WaiterCount:    waiterCounts[c.id],
			CreatedAt:      c.createdAt,
			UpdatedAt:      cv.UpdatedAt,
			Card:           &cv,
		}
		if finalized && !forPersona {
			item.Group = "finished_week"
			item.Needed = "Answered"
			board.FinishedWeek = append(board.FinishedWeek, item)
		} else if !forPersona && isWaitingOnMe && (!myAnswered || myUndoable) {
			item.Group = "waits_for_you"
			if myUndoable {
				item.PendingUndo = true
				item.Needed = "Answered. You can still undo."
				item.CountsOnBadge = false
			} else {
				item.Needed = "Waiting for your answer"
				item.CountsOnBadge = !quietRuleForOpen(rm, true, true)
			}
			board.WaitsForYou = append(board.WaitsForYou, item)
		} else if c.state == "open" || pendingWindow || (forPersona && c.notifiedAt == nil) {
			item.Group = "working"
			if pendingWindow && !forPersona {
				item.Needed = "Answered, undo window open"
			} else if len(waitingNames) > 0 {
				item.Needed = "Waiting for " + strings.Join(waitingNames, ", ")
			} else {
				item.Needed = "Open question"
			}
			board.Working = append(board.Working, item)
		} else if finalized && forPersona {
			item.Group = "finished_week"
			item.Needed = "Answered"
			board.FinishedWeek = append(board.FinishedWeek, item)
		}
	}

	// Build task items.
	actorKey := actor.Kind + ":" + actor.ID
	for _, t := range rawTasks {
		rm := roomByID[t.roomID]
		isBuilder := buildersByTask[t.id][actorKey]
		goal := goalByTask[t.id]
		hasActiveGoal := goal.id != "" && !goal.redacted && len(goal.criteria) > 0
		hgv, hasHandin := handinGoalByTask[t.id]
		hasCurrentHandin := hasActiveGoal && hasHandin && hgv == t.goalVersion

		activePassed := map[string]bool{}
		activeHumanPassed := map[string]bool{}
		for _, ck := range checksByTask[t.id] {
			if ck.superseded || ck.goalVersion != t.goalVersion || ck.handinVersion != t.handinVersion || ck.verdict != "passed" {
				continue
			}
			for _, name := range ck.names {
				low := strings.ToLower(strings.TrimSpace(name))
				activePassed[low] = true
				if ck.checkerKind == "user" {
					activeHumanPassed[low] = true
				}
			}
		}

		waitFor := ""
		needLine := ""
		var needAny, needHuman []string
		switch t.state {
		case "finished":
			waitFor = "finished"
			needLine = "Finished"
		case "stuck":
			waitFor = "stuck"
			if t.stuckReason != "" {
				needLine = "Stuck: " + t.stuckReason
			} else {
				needLine = "Stuck"
			}
		default:
			if !hasActiveGoal {
				waitFor = "goal"
				needLine = "Waiting for a goal"
			} else if hasCurrentHandin {
				for _, cr := range goal.criteria {
					low := strings.ToLower(cr.name)
					if cr.personDecides {
						if !activeHumanPassed[low] {
							needHuman = append(needHuman, cr.name)
						}
					} else if !activePassed[low] {
						needAny = append(needAny, cr.name)
					}
				}
				if len(needAny) == 0 && len(needHuman) > 0 {
					waitFor = "person_check"
					needLine = "Waiting for a person to check: " + strings.Join(needHuman, ", ")
				} else if len(needAny) > 0 || len(needHuman) > 0 {
					waitFor = "check"
					needLine = "Waiting for a second pair of eyes"
				}
			}
			if waitFor == "" {
				if t.promisedByID != nil && *t.promisedByID != "" {
					waitFor = "work"
					needLine = "Being worked on by " + t.promisedByName
				} else if t.askedID != nil && *t.askedID != "" {
					waitFor = "promise"
					needLine = t.askedName + " was asked"
				} else {
					waitFor = "promise"
					needLine = "Open to take"
				}
			}
		}

		isPromiser := t.promisedByKind != nil && t.promisedByID != nil && *t.promisedByKind == actor.Kind && *t.promisedByID == actor.ID
		isAsked := t.askedKind != nil && t.askedID != nil && *t.askedKind == actor.Kind && *t.askedID == actor.ID
		needsMyCheck := false
		if !isBuilder {
			if waitFor == "person_check" && actor.Kind == "user" {
				needsMyCheck = true
			} else if waitFor == "check" && (actor.Kind == "user" || len(needAny) > 0) {
				needsMyCheck = true
			}
		}
		isMaker := t.createdByKind == actor.Kind && t.createdByID == actor.ID
		needsGoal := waitFor == "goal" && actor.Kind == "user" && isMaker && !isBuilder
		humanInvolved := t.createdByKind == "user" || waitFor == "person_check" || len(needHuman) > 0

		item := OpenItem{
			ID:              t.id,
			Kind:            "task",
			ServerID:        rm.serverID,
			ServerName:      rm.serverName,
			RoomID:          rm.id,
			RoomName:        rm.name,
			RoomVisibility:  rm.visibility,
			RoomKind:        rm.roomKind,
			RoomStopped:     rm.stopped,
			Title:           t.title,
			Needed:          needLine,
			Who:             t.createdByName,
			State:           t.state,
			WaitingFor:      waitFor,
			WaiterCount:     waiterCounts[t.id],
			SourceMessageID: liveSourceMsg[t.id],
			StuckReason:     t.stuckReason,
			PromisedByName:  t.promisedByName,
			CreatedAt:       t.createdAt,
			UpdatedAt:       t.updatedAt,
		}
		if t.state == "finished" {
			item.Group = "finished_week"
			board.FinishedWeek = append(board.FinishedWeek, item)
		} else if t.state == "stuck" {
			item.Group = "stuck"
			board.Stuck = append(board.Stuck, item)
		} else if needsMyCheck || needsGoal || (isPromiser && waitFor != "check" && waitFor != "person_check") || (isAsked && (t.promisedByID == nil || *t.promisedByID == "")) {
			item.Group = "waits_for_you"
			if needsMyCheck {
				item.Needed = needLine
			} else if needsGoal {
				item.Needed = "Waiting for you to write the goal"
			} else if isPromiser {
				item.Needed = "You promised this"
			} else if isAsked {
				item.Needed = t.createdByName + " asked you to take this"
			}
			// Keep badge parity with the quiet bell rule.
			badgeWait := needsMyCheck || needsGoal || (isAsked && (t.promisedByID == nil || *t.promisedByID == ""))
			item.CountsOnBadge = badgeWait && !quietRuleForOpen(rm, false, humanInvolved)
			board.WaitsForYou = append(board.WaitsForYou, item)
		} else {
			if isPromiser && (waitFor == "check" || waitFor == "person_check") {
				item.Needed = "Waiting for someone else to check your work"
			}
			item.Group = "working"
			board.Working = append(board.Working, item)
		}
	}

	sortOpenWaitFirstOldest := func(items []OpenItem) {
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].WaiterCount != items[j].WaiterCount {
				return items[i].WaiterCount > items[j].WaiterCount
			}
			return items[i].CreatedAt.Before(items[j].CreatedAt)
		})
	}
	sortOpenWaitFirstNewest := func(items []OpenItem) {
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].WaiterCount != items[j].WaiterCount {
				return items[i].WaiterCount > items[j].WaiterCount
			}
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		})
	}
	sortOpenWaitFirstOldest(board.WaitsForYou)
	sortOpenWaitFirstOldest(board.Stuck)
	sortOpenWaitFirstNewest(board.Working)
	sortOpenWaitFirstNewest(board.FinishedWeek)

	for _, it := range board.WaitsForYou {
		if it.CountsOnBadge {
			board.WaitingCount++
		}
	}
	return board, nil
}
