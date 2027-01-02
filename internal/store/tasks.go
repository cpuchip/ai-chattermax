package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	TaskDisclaimer = "A finished task decides about the work. It starts nothing by itself: no money, delete, publishing, or permission."

	TaskMaxTitleRunes      = 160
	TaskMaxLineRunes       = 240
	TaskMaxTextRunes       = 2000
	TaskMaxCriterionName            = 64
	TaskMaxCriteria                 = 3
	TaskMaxPerActorPerHour          = 60
	TaskMaxMutationsPerActorPerHour = 240
	TaskMaxOpenPerRoom              = 200
	TaskMaxLinksPerTask             = 25
	TaskBroadcastBackLimit          = 20
)

var (
	ErrTaskNotFound  = errors.New("task not found")
	ErrTaskForbidden = errors.New("task forbidden")
	ErrTaskBadInput  = errors.New("invalid task input")
	ErrTaskConflict  = errors.New("task conflict")
	ErrTaskStale     = errors.New("this task changed since you read it")
	ErrTaskHumanOnly = errors.New("only a signed-in person can say yes to this")
	ErrTaskRateLimit = errors.New("task limit reached")
)

// TaskActor identifies either a signed-in human ("user") or an agent ("persona").
type TaskActor struct {
	Kind        string // "user" | "persona"
	ID          string
	Name        string
	OwnerUserID string // populated when Kind == "persona"
}

func UserTaskActor(u User) TaskActor {
	return TaskActor{Kind: "user", ID: u.ID, Name: u.DisplayName}
}

func PersonaTaskActor(p Persona) TaskActor {
	return TaskActor{Kind: "persona", ID: p.ID, Name: p.DisplayName, OwnerUserID: p.OwnerUserID}
}

type TaskActorRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type TaskFace struct {
	AttachmentID string `json:"attachmentId,omitempty"`
	Line         string `json:"line,omitempty"`
}

type TaskPromise struct {
	By   TaskActorRef `json:"by"`
	Text string       `json:"text"`
	At   time.Time    `json:"at"`
}

type TaskCriterionInput struct {
	Name          string `json:"name"`
	Text          string `json:"text"`
	PersonDecides bool   `json:"personDecides"`
}

type TaskCriterion struct {
	ID            string `json:"id"`
	Position      int    `json:"position"`
	Name          string `json:"name"`
	Text          string `json:"text"`
	PersonDecides bool   `json:"personDecides"`
	Passed        bool   `json:"passed"`
}

type TaskGoalInput struct {
	Outcome    string               `json:"outcome"`
	Criteria   []TaskCriterionInput `json:"criteria"`
	OutOfScope string               `json:"outOfScope"`
	Reason     string               `json:"reason"`
}

type TaskGoalView struct {
	Version    int             `json:"version"`
	Outcome    string          `json:"outcome"`
	Criteria   []TaskCriterion `json:"criteria"`
	OutOfScope string          `json:"outOfScope,omitempty"`
	WrittenBy  TaskActorRef    `json:"writtenBy"`
	Reason     string          `json:"reason,omitempty"`
	Redacted   bool            `json:"redacted,omitempty"`
	RedactedBy *TaskActorRef   `json:"redactedBy,omitempty"`
	RedactedAt *time.Time      `json:"redactedAt,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
}

type TaskHandinAnswerInput struct {
	Criterion string `json:"criterion"` // criterion name or id
	Answer    string `json:"answer"`
	Evidence  string `json:"evidence"`
}

type TaskHandinAnswer struct {
	CriterionID   string `json:"criterionId"`
	CriterionName string `json:"criterionName"`
	Answer        string `json:"answer"`
	Evidence      string `json:"evidence"`
}

type TaskHandinInput struct {
	Summary string                  `json:"summary"`
	Answers []TaskHandinAnswerInput `json:"answers"`
}

type TaskHandinView struct {
	Version     int                `json:"version"`
	GoalVersion int                `json:"goalVersion"`
	By          TaskActorRef       `json:"by"`
	Summary     string             `json:"summary,omitempty"`
	Answers     []TaskHandinAnswer `json:"answers"`
	CreatedAt   time.Time          `json:"createdAt"`
}

type TaskCheckInput struct {
	GoalVersion   int      `json:"goalVersion"`
	HandinVersion int      `json:"handinVersion"`
	Rev           int      `json:"rev"`
	Verdict       string   `json:"verdict"` // "passed" | "handed_back"
	Criteria      []string `json:"criteria,omitempty"`
	Note          string   `json:"note,omitempty"`
}

type TaskCheckView struct {
	ID              string       `json:"id"`
	GoalVersion     int          `json:"goalVersion"`
	HandinVersion   int          `json:"handinVersion"`
	By              TaskActorRef `json:"by"`
	Verdict         string       `json:"verdict"`
	Criteria        []string     `json:"criteria,omitempty"`
	Note            string       `json:"note,omitempty"`
	SameOwner       bool         `json:"sameOwner,omitempty"`
	SameOwnerNotice string       `json:"sameOwnerNotice,omitempty"`
	Stale           bool         `json:"stale,omitempty"`
	StaleNotice     string       `json:"staleNotice,omitempty"`
	CreatedAt       time.Time    `json:"createdAt"`
}

type TaskEventView struct {
	ID        int64          `json:"id"`
	Actor     TaskActorRef   `json:"actor"`
	Event     string         `json:"event"`
	Reason    string         `json:"reason,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
}

type TaskLinkView struct {
	ID           string       `json:"id"`
	Relation     string       `json:"relation"`   // "part_of" | "came_from"
	TargetKind   string       `json:"targetKind"` // "task" | "card" | "message"
	TargetID     string       `json:"targetId"`
	TargetRoomID string       `json:"targetRoomId"`
	TargetTitle  string       `json:"targetTitle,omitempty"`
	AddedBy      TaskActorRef `json:"addedBy"`
	CreatedAt    time.Time    `json:"createdAt"`
}

type TaskView struct {
	ID              string          `json:"id"`
	ServerID        string          `json:"serverId"`
	RoomID          string          `json:"roomId"`
	Rev             int             `json:"rev"`
	Kind            string          `json:"kind"`
	Title           string          `json:"title"`
	State           string          `json:"state"`
	WaitingFor      string          `json:"waitingFor,omitempty"`
	WaitingSummary  string          `json:"waitingSummary"`
	StuckReason     string          `json:"stuckReason,omitempty"`
	SourceMessageID string          `json:"sourceMessageId,omitempty"`
	Face            *TaskFace       `json:"face,omitempty"`
	Asked           *TaskActorRef   `json:"asked,omitempty"`
	Promise         *TaskPromise    `json:"promise,omitempty"`
	Deleted         bool            `json:"deleted,omitempty"`
	GoalVersion     int             `json:"goalVersion"`
	Goal            *TaskGoalView   `json:"goal,omitempty"`
	HandinVersion   int             `json:"handinVersion"`
	Handin          *TaskHandinView `json:"handin,omitempty"`
	Checks          []TaskCheckView `json:"checks"`
	Back            []TaskEventView `json:"back"`
	BackTotal       int             `json:"backTotal,omitempty"`
	Builders        []TaskActorRef  `json:"builders"`
	Links           []TaskLinkView  `json:"links,omitempty"`
	Use             string          `json:"use,omitempty"`
	CreatedBy       TaskActorRef    `json:"createdBy"`
	Disclaimer      string          `json:"disclaimer"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
}

type CreateTaskInput struct {
	RoomID           string
	Title            string
	Reason           string
	SourceMessageID  string
	FaceAttachmentID string
	FaceLine         string
	Asked            *TaskActorRef
	Goal             *TaskGoalInput
}

type TaskWakeResult struct {
	RoomID      string
	PersonaID   string
	WakeMessage *Message
	Task        TaskView
}

type rawTask struct {
	id               string
	serverID         string
	roomID           string
	rev              int
	kind             string
	title            string
	sourceMessageID  *string
	faceAttachmentID *string
	faceLine         string
	state            string
	stuckReason      string
	stuckByKind      *string
	promisedByKind   *string
	promisedByID     *string
	promisedByName   string
	promisedText     string
	promisedAt       *time.Time
	askedKind        *string
	askedID          *string
	askedName        string
	goalVersion      int
	handinVersion    int
	createdByKind    string
	createdByID      string
	createdByName    string
	createdReason    string
	deletedAt        *time.Time
	lastUsedAt       time.Time
	createdAt        time.Time
	updatedAt        time.Time
}

const taskSelectCols = `
	id, server_id, room_id, rev, kind, title,
	source_message_id::text, face_attachment_id::text, face_line,
	state, stuck_reason, stuck_by_kind,
	promised_by_kind, promised_by_id::text, promised_by_name, promised_text, promised_at,
	asked_kind, asked_id::text, asked_name,
	goal_version, handin_version,
	created_by_kind, created_by_id::text, created_by_name, created_reason,
	deleted_at,
	last_used_at, created_at, updated_at`

func scanRawTask(row interface{ Scan(...any) error }) (rawTask, error) {
	var t rawTask
	err := row.Scan(
		&t.id, &t.serverID, &t.roomID, &t.rev, &t.kind, &t.title,
		&t.sourceMessageID, &t.faceAttachmentID, &t.faceLine,
		&t.state, &t.stuckReason, &t.stuckByKind,
		&t.promisedByKind, &t.promisedByID, &t.promisedByName, &t.promisedText, &t.promisedAt,
		&t.askedKind, &t.askedID, &t.askedName,
		&t.goalVersion, &t.handinVersion,
		&t.createdByKind, &t.createdByID, &t.createdByName, &t.createdReason,
		&t.deletedAt,
		&t.lastUsedAt, &t.createdAt, &t.updatedAt,
	)
	return t, err
}

func errTaskBad(msg string) error {
	return fmt.Errorf("%w: %s", ErrTaskBadInput, msg)
}

func errTaskForbid(msg string) error {
	return fmt.Errorf("%w: %s", ErrTaskForbidden, msg)
}

func errTaskConf(msg string) error {
	return fmt.Errorf("%w: %s", ErrTaskConflict, msg)
}

func cleanSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

func cleanMultiLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimSpace(s)
}

func validateTaskGoalInput(in TaskGoalInput) (outcome string, outOfScope string, reason string, criteria []TaskCriterionInput, err error) {
	outcome = cleanSingleLine(in.Outcome)
	if outcome == "" {
		return "", "", "", nil, errTaskBad("goal outcome is required (one sentence: how we know it worked)")
	}
	if utf8.RuneCountInString(outcome) > TaskMaxTextRunes {
		return "", "", "", nil, errTaskBad(fmt.Sprintf("goal outcome must be %d characters or fewer", TaskMaxTextRunes))
	}
	outOfScope = cleanMultiLine(in.OutOfScope)
	if utf8.RuneCountInString(outOfScope) > TaskMaxTextRunes {
		return "", "", "", nil, errTaskBad(fmt.Sprintf("outOfScope must be %d characters or fewer", TaskMaxTextRunes))
	}
	reason = cleanSingleLine(in.Reason)
	if utf8.RuneCountInString(reason) > TaskMaxLineRunes {
		return "", "", "", nil, errTaskBad(fmt.Sprintf("reason must be %d characters or fewer", TaskMaxLineRunes))
	}
	if len(in.Criteria) < 1 || len(in.Criteria) > TaskMaxCriteria {
		return "", "", "", nil, errTaskBad(fmt.Sprintf("a goal needs 1 to %d things that must still be true", TaskMaxCriteria))
	}
	seen := map[string]bool{}
	criteria = make([]TaskCriterionInput, 0, len(in.Criteria))
	for i, c := range in.Criteria {
		name := cleanSingleLine(c.Name)
		text := cleanSingleLine(c.Text)
		if name == "" {
			name = fmt.Sprintf("criterion-%d", i+1)
		}
		if utf8.RuneCountInString(name) > TaskMaxCriterionName {
			return "", "", "", nil, errTaskBad(fmt.Sprintf("criterion name %q must be %d characters or fewer", name, TaskMaxCriterionName))
		}
		if text == "" {
			return "", "", "", nil, errTaskBad(fmt.Sprintf("criterion %q needs text describing what must still be true", name))
		}
		if utf8.RuneCountInString(text) > TaskMaxTextRunes {
			return "", "", "", nil, errTaskBad(fmt.Sprintf("criterion %q text must be %d characters or fewer", name, TaskMaxTextRunes))
		}
		low := strings.ToLower(name)
		if seen[low] {
			return "", "", "", nil, errTaskBad(fmt.Sprintf("duplicate criterion name %q", name))
		}
		seen[low] = true
		criteria = append(criteria, TaskCriterionInput{
			Name:          name,
			Text:          text,
			PersonDecides: c.PersonDecides,
		})
	}
	return outcome, outOfScope, reason, criteria, nil
}

func validateTaskFaceTx(ctx context.Context, q cardQueryer, roomID, attachmentID, line string) (*string, string, error) {
	att := strings.TrimSpace(attachmentID)
	line = cleanSingleLine(line)
	if att != "" && line != "" {
		return nil, "", errTaskBad("face holds either one picture or one line, not both")
	}
	if utf8.RuneCountInString(line) > TaskMaxLineRunes {
		return nil, "", errTaskBad(fmt.Sprintf("face line must be %d characters or fewer", TaskMaxLineRunes))
	}
	if att != "" {
		if !isValidUUID(att) {
			return nil, "", errTaskBad("invalid faceAttachmentId")
		}
		var ok bool
		if err := q.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM message_attachments
				WHERE id = $1 AND room_id = $2 AND kind = 'image' AND message_id IS NOT NULL AND removed_at IS NULL
			)`, att, roomID).Scan(&ok); err != nil {
			return nil, "", err
		}
		if !ok {
			return nil, "", errTaskBad("face picture must be an active image in this room")
		}
		return &att, "", nil
	}
	return nil, line, nil
}

func actorCanAccessRoomTx(ctx context.Context, q cardQueryer, actor TaskActor, roomID string) (serverID string, ok bool, err error) {
	if !isValidUUID(roomID) || !isValidUUID(actor.ID) {
		return "", false, nil
	}
	switch actor.Kind {
	case "user":
		err = q.QueryRow(ctx, `
			SELECT r.server_id,
				EXISTS (
					SELECT 1 FROM server_members sm
					WHERE sm.server_id = r.server_id AND sm.user_id = $2
				) AND (
					r.visibility = 'public'
					OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2)
				)
			FROM rooms r WHERE r.id = $1`, roomID, actor.ID).Scan(&serverID, &ok)
	case "persona":
		err = q.QueryRow(ctx, `
			SELECT r.server_id,
				EXISTS (SELECT 1 FROM personas p WHERE p.id = $2 AND p.status = 'active')
				AND EXISTS (SELECT 1 FROM persona_room_grants g WHERE g.persona_id = $2 AND g.room_id = r.id)
			FROM rooms r WHERE r.id = $1`, roomID, actor.ID).Scan(&serverID, &ok)
	default:
		return "", false, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return serverID, ok, err
}

func checkPersonaTaskWriteTx(ctx context.Context, q cardQueryer, actor TaskActor, roomID string) error {
	if actor.Kind != "persona" {
		return nil
	}
	return CheckPersonaCanWriteRoomTx(ctx, q, roomID, actor.ID)
}

func roomAlternativesTx(ctx context.Context, q cardQueryer, roomID string, exclude map[string]bool) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	uRows, err := q.Query(ctx, `
		SELECT u.id::text, u.display_name
		FROM rooms r
		JOIN server_members sm ON sm.server_id = r.server_id
		JOIN users u ON u.id = sm.user_id
		WHERE r.id = $1
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = u.id))
		ORDER BY u.display_name`, roomID)
	if err != nil {
		return nil, err
	}
	for uRows.Next() {
		var id, name string
		if err := uRows.Scan(&id, &name); err != nil {
			uRows.Close()
			return nil, err
		}
		if exclude["user:"+id] || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	uRows.Close()
	if err := uRows.Err(); err != nil {
		return nil, err
	}
	pRows, err := q.Query(ctx, `
		SELECT p.id::text, p.display_name
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		WHERE g.room_id = $1 AND p.status = 'active'
		ORDER BY p.display_name`, roomID)
	if err != nil {
		return nil, err
	}
	for pRows.Next() {
		var id, name string
		if err := pRows.Scan(&id, &name); err != nil {
			pRows.Close()
			return nil, err
		}
		if exclude["persona:"+id] || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	pRows.Close()
	return names, pRows.Err()
}

func (s *Store) checkTaskMutationRateLimitTx(ctx context.Context, tx pgx.Tx, actor TaskActor) error {
	if !isValidUUID(actor.ID) {
		return nil
	}
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM task_events
		WHERE actor_kind = $1 AND actor_id = $2
		  AND event <> 'created'
		  AND created_at > now() - interval '1 hour'`,
		actor.Kind, actor.ID).Scan(&count); err != nil {
		return err
	}
	if count >= TaskMaxMutationsPerActorPerHour {
		return fmt.Errorf("%w: too many task updates in the last hour (limit %d)", ErrTaskRateLimit, TaskMaxMutationsPerActorPerHour)
	}
	return nil
}

type taskMutationKind string

const (
	taskMutFace           taskMutationKind = "face"
	taskMutGoalSet        taskMutationKind = "goal_set"
	taskMutGoalRedact     taskMutationKind = "goal_redact"
	taskMutPromise        taskMutationKind = "promise"
	taskMutPromiseRelease taskMutationKind = "promise_release"
	taskMutStuckSet       taskMutationKind = "stuck_set"
	taskMutStuckClear     taskMutationKind = "stuck_clear"
	taskMutHandin         taskMutationKind = "handin"
	taskMutCheck          taskMutationKind = "check"
	taskMutLinkAdd        taskMutationKind = "link_add"
	taskMutLinkRemove     taskMutationKind = "link_remove"
)

func taskStuckByPerson(t rawTask) bool {
	return t.state == "stuck" && t.stuckByKind != nil && *t.stuckByKind == "user"
}

// guardPersonDecisionTx is the single home for one rule across every agent tool:
// what a person decided or asked to decide, an agent never changes, by no detour.
func guardPersonDecisionTx(ctx context.Context, tx pgx.Tx, t rawTask, actor TaskActor, mut taskMutationKind, goalVersion int, linkCreatedByKind string) error {
	if actor.Kind != "persona" {
		return nil
	}

	// 1. A person's stuck mark: while it stands, an agent cannot clear it,
	//    overwrite its reason, hand in over it, or check over it.
	if taskStuckByPerson(t) {
		switch mut {
		case taskMutStuckSet, taskMutStuckClear, taskMutHandin, taskMutCheck:
			return errTaskForbid(fmt.Sprintf("a person marked this task stuck (%s); only a person can change or clear it", t.stuckReason))
		}
	}

	// 2. Face of a person-created task.
	if mut == taskMutFace && t.createdByKind == "user" {
		return errTaskForbid("only a person can change the face of a task created by a person")
	}

	// 3. A person's goal, "a person decides" criterion (even after redaction),
	//    or any check (pass or hand-back, superseded or not) by a person on that goal version.
	if mut == taskMutGoalSet || mut == taskMutGoalRedact {
		gv := t.goalVersion
		if mut == taskMutGoalRedact {
			gv = goalVersion
		}
		if gv >= 1 {
			var writtenByKind string
			var hasHumanOnly bool
			gerr := tx.QueryRow(ctx, `
				SELECT g.written_by_kind,
				       EXISTS (SELECT 1 FROM task_goal_criteria c WHERE c.goal_version_id = g.id AND c.human_only = true)
				FROM task_goal_versions g
				WHERE g.task_id = $1 AND g.version = $2`,
				t.id, gv).Scan(&writtenByKind, &hasHumanOnly)
			if gerr != nil && !errors.Is(gerr, pgx.ErrNoRows) {
				return gerr
			}
			if writtenByKind == "user" {
				return errTaskForbid("only a person can change or remove a goal written by a person")
			}
			if mut == taskMutGoalSet && hasHumanOnly {
				return errTaskForbid("only a person can change a goal where a person decides")
			}
			var personChecked bool
			if perr := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM task_checks
					WHERE task_id = $1 AND goal_version = $2
					  AND checker_kind = 'user'
					  AND verdict IN ('passed', 'handed_back')
				)`, t.id, gv).Scan(&personChecked); perr != nil {
				return perr
			}
			if personChecked {
				return errTaskForbid("only a person can change or remove a goal once a person has checked it")
			}
		}
	}

	// 4. A link added by a person.
	if mut == taskMutLinkRemove && linkCreatedByKind == "user" {
		return errTaskForbid("only a person can remove a link added by a person")
	}

	return nil
}

func (s *Store) recordTaskEventTx(ctx context.Context, tx pgx.Tx, taskID string, actor TaskActor, event, reason string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		raw = []byte("{}")
	}
	var actorID *string
	if actor.ID != "" {
		id := actor.ID
		actorID = &id
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO task_events (task_id, actor_kind, actor_id, actor_name, event, reason, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		taskID, actor.Kind, actorID, actor.Name, event, reason, raw)
	return err
}

func insertTaskGoalTx(ctx context.Context, tx pgx.Tx, taskID string, version int, actor TaskActor, outcome, outOfScope, reason string, criteria []TaskCriterionInput) (string, error) {
	var goalID string
	err := tx.QueryRow(ctx, `
		INSERT INTO task_goal_versions (
			task_id, version, outcome, out_of_scope,
			written_by_kind, written_by_id, written_by_name, reason
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		RETURNING id::text`,
		taskID, version, outcome, outOfScope,
		actor.Kind, actor.ID, actor.Name, reason,
	).Scan(&goalID)
	if err != nil {
		return "", err
	}
	for i, c := range criteria {
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_goal_criteria (goal_version_id, task_id, position, name, text, human_only)
			VALUES ($1,$2,$3,$4,$5,$6)`,
			goalID, taskID, i+1, c.Name, c.Text, c.PersonDecides); err != nil {
			return "", err
		}
	}
	return goalID, nil
}

func loadTaskGoalTx(ctx context.Context, q cardQueryer, taskID string, version int) (goalID string, gv *TaskGoalView, err error) {
	if version <= 0 {
		return "", nil, nil
	}
	var g TaskGoalView
	var redByKind, redByID *string
	var redByName string
	var redAt *time.Time
	err = q.QueryRow(ctx, `
		SELECT id::text, version, outcome, out_of_scope,
		       written_by_kind, written_by_id::text, written_by_name, reason,
		       redacted_at, redacted_by_kind, redacted_by_id::text, redacted_by_name, created_at
		FROM task_goal_versions
		WHERE task_id = $1 AND version = $2`, taskID, version).Scan(
		&goalID, &g.Version, &g.Outcome, &g.OutOfScope,
		&g.WrittenBy.Kind, &g.WrittenBy.ID, &g.WrittenBy.Name, &g.Reason,
		&redAt, &redByKind, &redByID, &redByName, &g.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if redAt != nil {
		g.Redacted = true
		g.RedactedAt = redAt
		if redByKind != nil && redByID != nil {
			g.RedactedBy = &TaskActorRef{Kind: *redByKind, ID: *redByID, Name: redByName}
		}
	}
	rows, err := q.Query(ctx, `
		SELECT id::text, position, name, text, human_only
		FROM task_goal_criteria
		WHERE goal_version_id = $1
		ORDER BY position ASC`, goalID)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	g.Criteria = []TaskCriterion{}
	for rows.Next() {
		var c TaskCriterion
		if err := rows.Scan(&c.ID, &c.Position, &c.Name, &c.Text, &c.PersonDecides); err != nil {
			return "", nil, err
		}
		g.Criteria = append(g.Criteria, c)
	}
	return goalID, &g, rows.Err()
}

func loadTaskHandinTx(ctx context.Context, q cardQueryer, taskID string, version int) (*TaskHandinView, error) {
	if version <= 0 {
		return nil, nil
	}
	var hid string
	var h TaskHandinView
	err := q.QueryRow(ctx, `
		SELECT id::text, version, goal_version, by_kind, by_id::text, by_name, summary, created_at
		FROM task_handins
		WHERE task_id = $1 AND version = $2`, taskID, version).Scan(
		&hid, &h.Version, &h.GoalVersion, &h.By.Kind, &h.By.ID, &h.By.Name, &h.Summary, &h.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT criterion_id::text, criterion_name, answer, evidence
		FROM task_handin_answers
		WHERE handin_id = $1
		ORDER BY criterion_name ASC`, hid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	h.Answers = []TaskHandinAnswer{}
	for rows.Next() {
		var a TaskHandinAnswer
		if err := rows.Scan(&a.CriterionID, &a.CriterionName, &a.Answer, &a.Evidence); err != nil {
			return nil, err
		}
		h.Answers = append(h.Answers, a)
	}
	return &h, rows.Err()
}

func loadTaskBuildersTx(ctx context.Context, q cardQueryer, taskID string) ([]TaskActorRef, map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT actor_kind, actor_id::text, actor_name
		FROM task_builders
		WHERE task_id = $1
		ORDER BY first_at ASC`, taskID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []TaskActorRef{}
	set := map[string]bool{}
	for rows.Next() {
		var r TaskActorRef
		if err := rows.Scan(&r.Kind, &r.ID, &r.Name); err != nil {
			return nil, nil, err
		}
		out = append(out, r)
		set[r.Kind+":"+r.ID] = true
	}
	return out, set, rows.Err()
}

func loadTaskChecksTx(ctx context.Context, q cardQueryer, t rawTask) ([]TaskCheckView, map[string]bool, map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text, goal_version, handin_version,
		       checker_kind, checker_id::text, checker_name,
		       verdict, criteria_names, note,
		       same_owner, same_owner_name, superseded_at, created_at
		FROM task_checks
		WHERE task_id = $1
		ORDER BY created_at ASC`, t.id)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	out := []TaskCheckView{}
	activePassed := map[string]bool{}      // criterion name (lower) -> passed by anyone
	activeHumanPassed := map[string]bool{} // criterion name (lower) -> passed by human user
	for rows.Next() {
		var c TaskCheckView
		var sameOwnerName string
		var supersededAt *time.Time
		if err := rows.Scan(
			&c.ID, &c.GoalVersion, &c.HandinVersion,
			&c.By.Kind, &c.By.ID, &c.By.Name,
			&c.Verdict, &c.Criteria, &c.Note,
			&c.SameOwner, &sameOwnerName, &supersededAt, &c.CreatedAt,
		); err != nil {
			return nil, nil, nil, err
		}
		if c.SameOwner && sameOwnerName != "" {
			c.SameOwnerNotice = fmt.Sprintf("both belong to %s", sameOwnerName)
		}
		if c.Verdict == "passed" {
			if c.GoalVersion < t.goalVersion {
				c.Stale = true
				c.StaleNotice = "changed since your yes"
			} else if supersededAt != nil || c.HandinVersion < t.handinVersion {
				c.Stale = true
				c.StaleNotice = "cleared by newer hand-in"
			} else if c.GoalVersion == t.goalVersion && c.HandinVersion == t.handinVersion {
				for _, cn := range c.Criteria {
					low := strings.ToLower(cn)
					activePassed[low] = true
					if c.By.Kind == "user" {
						activeHumanPassed[low] = true
					}
				}
			}
		}
		out = append(out, c)
	}
	return out, activePassed, activeHumanPassed, rows.Err()
}

func computeTaskUse(lastUsedAt, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	age := now.Sub(lastUsedAt)
	switch {
	case age < 24*time.Hour:
		return "used_today"
	case age < 14*24*time.Hour:
		return "used_lately"
	default:
		return "resting"
	}
}

func loadTaskLinksTx(ctx context.Context, q cardQueryer, t rawTask, viewer *TaskActor, roomAccessCache map[string]bool) ([]TaskLinkView, error) {
	rows, err := q.Query(ctx, `
		SELECT l.id::text, l.relation, l.target_kind, l.target_id::text, l.target_room_id::text,
		       COALESCE(tt.title, cc.title, '') AS target_title,
		       l.created_by_kind, l.created_by_id::text, l.created_by_name, l.created_at
		FROM task_links l
		LEFT JOIN tasks tt ON l.target_kind = 'task' AND tt.id = l.target_id
		LEFT JOIN cards cc ON l.target_kind = 'card' AND cc.id = l.target_id
		WHERE l.task_id = $1
		ORDER BY l.created_at ASC`, t.id)
	if err != nil {
		return nil, err
	}
	var all []TaskLinkView
	for rows.Next() {
		var lk TaskLinkView
		if err := rows.Scan(
			&lk.ID, &lk.Relation, &lk.TargetKind, &lk.TargetID, &lk.TargetRoomID,
			&lk.TargetTitle, &lk.AddedBy.Kind, &lk.AddedBy.ID, &lk.AddedBy.Name, &lk.CreatedAt,
		); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, lk)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, nil
	}
	out := make([]TaskLinkView, 0, len(all))
	for _, lk := range all {
		if lk.TargetRoomID != t.roomID {
			if viewer == nil {
				continue
			}
			allowed, cached := roomAccessCache[lk.TargetRoomID]
			if !cached {
				var err error
				_, allowed, err = actorCanAccessRoomTx(ctx, q, *viewer, lk.TargetRoomID)
				if err != nil {
					return nil, err
				}
				roomAccessCache[lk.TargetRoomID] = allowed
			}
			if !allowed {
				continue
			}
		}
		out = append(out, lk)
	}
	return out, nil
}

func loadTaskEventsTx(ctx context.Context, q cardQueryer, t rawTask, viewer *TaskActor, roomAccessCache map[string]bool) ([]TaskEventView, error) {
	rows, err := q.Query(ctx, `
		SELECT id, actor_kind, COALESCE(actor_id::text, ''), actor_name, event, reason, detail, created_at
		FROM task_events
		WHERE task_id = $1
		ORDER BY id ASC`, t.id)
	if err != nil {
		return nil, err
	}
	var all []TaskEventView
	for rows.Next() {
		var e TaskEventView
		var detailRaw []byte
		if err := rows.Scan(&e.ID, &e.Actor.Kind, &e.Actor.ID, &e.Actor.Name, &e.Event, &e.Reason, &detailRaw, &e.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		if len(detailRaw) > 0 {
			var m map[string]any
			if jerr := json.Unmarshal(detailRaw, &m); jerr == nil && len(m) > 0 {
				e.Detail = m
			}
		}
		all = append(all, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]TaskEventView, 0, len(all))
	for _, e := range all {
		if (e.Event == "link_added" || e.Event == "link_removed") && e.Detail != nil {
			if targetRoom, ok := e.Detail["targetRoomId"].(string); ok && targetRoom != "" && targetRoom != t.roomID {
				if viewer == nil {
					continue
				}
				allowed, cached := roomAccessCache[targetRoom]
				if !cached {
					var aerr error
					_, allowed, aerr = actorCanAccessRoomTx(ctx, q, *viewer, targetRoom)
					if aerr != nil {
						return nil, aerr
					}
					roomAccessCache[targetRoom] = allowed
				}
				if !allowed {
					continue
				}
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func computeWaiting(t rawTask, goal *TaskGoalView, handin *TaskHandinView, checks []TaskCheckView) (waitingFor, summary string) {
	switch t.state {
	case "finished":
		return "", "Finished"
	case "stuck":
		return "unstuck", "Stuck: " + t.stuckReason
	}
	if goal == nil || goal.Redacted {
		return "goal", "Waiting for a goal"
	}
	if handin != nil && handin.GoalVersion == t.goalVersion {
		handedBack := false
		for _, chk := range checks {
			if chk.GoalVersion == t.goalVersion && chk.HandinVersion == handin.Version {
				handedBack = chk.Verdict == "handed_back"
			}
		}
		if handedBack {
			if t.promisedByID != nil && *t.promisedByID != "" {
				return "work", "Handed back to " + t.promisedByName
			}
			return "promise", "Handed back; waiting for somebody to promise"
		}
		var needHuman []string
		var needAny []string
		for _, c := range goal.Criteria {
			if c.Passed {
				continue
			}
			if c.PersonDecides {
				label := c.Text
				if label == "" {
					label = c.Name
				}
				needHuman = append(needHuman, label)
			} else {
				needAny = append(needAny, c.Name)
			}
		}
		if len(needAny) == 0 && len(needHuman) > 0 {
			return "person_check", "Waiting for a person to check: " + strings.Join(needHuman, ", ")
		}
		if len(needAny) > 0 || len(needHuman) > 0 {
			return "check", "Waiting for a second pair of eyes"
		}
	}
	if t.promisedByID != nil && *t.promisedByID != "" {
		return "work", "Being made by " + t.promisedByName
	}
	return "promise", "Waiting for somebody to promise"
}

func buildTaskView(ctx context.Context, q cardQueryer, t rawTask, viewer *TaskActor, now time.Time) (TaskView, error) {
	_, goal, err := loadTaskGoalTx(ctx, q, t.id, t.goalVersion)
	if err != nil {
		return TaskView{}, err
	}
	handin, err := loadTaskHandinTx(ctx, q, t.id, t.handinVersion)
	if err != nil {
		return TaskView{}, err
	}
	builders, _, err := loadTaskBuildersTx(ctx, q, t.id)
	if err != nil {
		return TaskView{}, err
	}
	checks, activePassed, activeHumanPassed, err := loadTaskChecksTx(ctx, q, t)
	if err != nil {
		return TaskView{}, err
	}
	if goal != nil && handin != nil && handin.GoalVersion == t.goalVersion {
		for i := range goal.Criteria {
			low := strings.ToLower(goal.Criteria[i].Name)
			if goal.Criteria[i].PersonDecides {
				goal.Criteria[i].Passed = activeHumanPassed[low]
			} else {
				goal.Criteria[i].Passed = activePassed[low]
			}
		}
	}
	roomAccessCache := map[string]bool{t.roomID: true}
	links, err := loadTaskLinksTx(ctx, q, t, viewer, roomAccessCache)
	if err != nil {
		return TaskView{}, err
	}
	back, err := loadTaskEventsTx(ctx, q, t, viewer, roomAccessCache)
	if err != nil {
		return TaskView{}, err
	}
	waitFor, waitSummary := computeWaiting(t, goal, handin, checks)

	v := TaskView{
		ID:             t.id,
		ServerID:       t.serverID,
		RoomID:         t.roomID,
		Rev:            t.rev,
		Kind:           t.kind,
		Title:          t.title,
		State:          t.state,
		WaitingFor:     waitFor,
		WaitingSummary: waitSummary,
		StuckReason:    t.stuckReason,
		GoalVersion:    t.goalVersion,
		Goal:           goal,
		HandinVersion:  t.handinVersion,
		Handin:         handin,
		Checks:         checks,
		Back:           back,
		BackTotal:      len(back),
		Builders:       builders,
		Links:          links,
		Use:            computeTaskUse(t.lastUsedAt, now),
		CreatedBy:      TaskActorRef{Kind: t.createdByKind, ID: t.createdByID, Name: t.createdByName},
		Disclaimer:     TaskDisclaimer,
		CreatedAt:      t.createdAt,
		UpdatedAt:      t.updatedAt,
	}
	if t.sourceMessageID != nil {
		v.SourceMessageID = *t.sourceMessageID
	}
	if (t.faceAttachmentID != nil && *t.faceAttachmentID != "") || t.faceLine != "" {
		f := &TaskFace{Line: t.faceLine}
		if t.faceAttachmentID != nil {
			f.AttachmentID = *t.faceAttachmentID
		}
		v.Face = f
	}
	if t.promisedByKind != nil && t.promisedByID != nil && t.promisedAt != nil {
		v.Promise = &TaskPromise{
			By:   TaskActorRef{Kind: *t.promisedByKind, ID: *t.promisedByID, Name: t.promisedByName},
			Text: t.promisedText,
			At:   *t.promisedAt,
		}
	}
	if t.askedKind != nil && t.askedID != nil && *t.askedID != "" {
		v.Asked = &TaskActorRef{
			Kind: *t.askedKind,
			ID:   *t.askedID,
			Name: t.askedName,
		}
	}
	return v, nil
}

// CreateTask creates a new task record in in.RoomID for either a human user or persona.
func (s *Store) CreateTask(ctx context.Context, actor TaskActor, in CreateTaskInput) (TaskView, error) {
	v, _, err := s.CreateTaskWithNotification(ctx, actor, in)
	return v, err
}

// CreateTaskWithNotification creates a new task record and returns any non-quiet
// task_asked notifications to push live after commit.
func (s *Store) CreateTaskWithNotification(ctx context.Context, actor TaskActor, in CreateTaskInput) (TaskView, []CreatedNotification, error) {
	var notifs []CreatedNotification
	v, err := s.createTask(ctx, actor, in, &notifs)
	if err != nil {
		return TaskView{}, nil, err
	}
	return v, notifs, nil
}

func (s *Store) createTask(ctx context.Context, actor TaskActor, in CreateTaskInput, outNotifs *[]CreatedNotification) (TaskView, error) {
	title := cleanSingleLine(in.Title)
	if title == "" {
		return TaskView{}, errTaskBad("title is required")
	}
	if utf8.RuneCountInString(title) > TaskMaxTitleRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("title must be %d characters or fewer", TaskMaxTitleRunes))
	}
	reason := cleanSingleLine(in.Reason)
	if utf8.RuneCountInString(reason) > TaskMaxLineRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("reason must be %d characters or fewer", TaskMaxLineRunes))
	}
	roomID := strings.TrimSpace(in.RoomID)
	if !isValidUUID(roomID) {
		return TaskView{}, ErrTaskNotFound
	}

	var gOutcome, gOutOfScope, gReason string
	var gCriteria []TaskCriterionInput
	if in.Goal != nil {
		var err error
		gOutcome, gOutOfScope, gReason, gCriteria, err = validateTaskGoalInput(*in.Goal)
		if err != nil {
			return TaskView{}, err
		}
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('task_create:' || $1))`, roomID); err != nil {
		return TaskView{}, err
	}

	serverID, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, roomID)
	if err != nil {
		return TaskView{}, err
	}
	if !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, roomID); err != nil {
		return TaskView{}, err
	}

	// Validate optional source message link (same room; copies nothing from body).
	var srcMsgID *string
	if raw := strings.TrimSpace(in.SourceMessageID); raw != "" {
		if !isValidUUID(raw) {
			return TaskView{}, errTaskBad("invalid sourceMessageId")
		}
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM messages WHERE id = $1 AND room_id = $2)`, raw, roomID).Scan(&ok); err != nil {
			return TaskView{}, err
		}
		if !ok {
			return TaskView{}, errTaskBad("sourceMessageId must belong to this room")
		}
		srcMsgID = &raw
	}

	faceAttID, faceLine, err := validateTaskFaceTx(ctx, tx, roomID, in.FaceAttachmentID, in.FaceLine)
	if err != nil {
		return TaskView{}, err
	}

	var askedKind, askedID *string
	askedName := ""
	if in.Asked != nil && strings.TrimSpace(in.Asked.ID) != "" {
		ak := strings.ToLower(strings.TrimSpace(in.Asked.Kind))
		aid := strings.TrimSpace(in.Asked.ID)
		if (ak != "user" && ak != "persona") || !isValidUUID(aid) {
			return TaskView{}, errTaskBad("invalid asked target")
		}
		_, targetOK, aerr := actorCanAccessRoomTx(ctx, tx, TaskActor{Kind: ak, ID: aid}, roomID)
		if aerr != nil {
			return TaskView{}, aerr
		}
		if !targetOK {
			return TaskView{}, errTaskBad("the person or agent asked must have access to this room")
		}
		if ak == "user" {
			if err := tx.QueryRow(ctx, `SELECT display_name FROM users WHERE id = $1`, aid).Scan(&askedName); err != nil {
				return TaskView{}, errTaskBad("asked person not found")
			}
		} else {
			if err := tx.QueryRow(ctx, `SELECT display_name FROM personas WHERE id = $1 AND status = 'active'`, aid).Scan(&askedName); err != nil {
				return TaskView{}, errTaskBad("asked agent not found")
			}
		}
		askedKind = &ak
		askedID = &aid
	}

	// Rate & open caps.
	var openCount, hourCount int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE room_id = $1 AND state <> 'finished' AND deleted_at IS NULL`, roomID).Scan(&openCount); err != nil {
		return TaskView{}, err
	}
	if openCount >= TaskMaxOpenPerRoom {
		return TaskView{}, fmt.Errorf("%w: this room already has %d open tasks (limit %d)", ErrTaskRateLimit, openCount, TaskMaxOpenPerRoom)
	}
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM tasks
		WHERE created_by_kind = $1 AND created_by_id = $2 AND created_at > now() - interval '1 hour'`,
		actor.Kind, actor.ID).Scan(&hourCount); err != nil {
		return TaskView{}, err
	}
	if hourCount >= TaskMaxPerActorPerHour {
		return TaskView{}, fmt.Errorf("%w: you have created %d tasks in the last hour (limit %d)", ErrTaskRateLimit, hourCount, TaskMaxPerActorPerHour)
	}

	goalVer := 0
	if in.Goal != nil {
		goalVer = 1
	}

	t, err := scanRawTask(tx.QueryRow(ctx, `
		INSERT INTO tasks (
			server_id, room_id, kind, title, source_message_id,
			face_attachment_id, face_line, asked_kind, asked_id, asked_name,
			state, goal_version,
			created_by_kind, created_by_id, created_by_name, created_reason
		) VALUES ($1,$2,'task',$3,$4,$5,$6,$7,$8,$9,'waiting',$10,$11,$12,$13,$14)
		RETURNING `+taskSelectCols,
		serverID, roomID, title, srcMsgID,
		faceAttID, faceLine, askedKind, askedID, askedName,
		goalVer,
		actor.Kind, actor.ID, actor.Name, reason,
	))
	if err != nil {
		return TaskView{}, err
	}

	evDetail := map[string]any{"rev": t.rev}
	if srcMsgID != nil {
		evDetail["sourceMessageId"] = *srcMsgID
	}
	if askedKind != nil && askedID != nil {
		evDetail["askedKind"] = *askedKind
		evDetail["askedId"] = *askedID
		evDetail["askedName"] = askedName
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "created", reason, evDetail); err != nil {
		return TaskView{}, err
	}

	if in.Goal != nil {
		if _, err := insertTaskGoalTx(ctx, tx, t.id, 1, actor, gOutcome, gOutOfScope, gReason, gCriteria); err != nil {
			return TaskView{}, err
		}
		if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "goal_set", "", map[string]any{
			"goalVersion":   1,
			"criteriaCount": len(gCriteria),
		}); err != nil {
			return TaskView{}, err
		}
	}

	// Notify whoever was explicitly asked: agents via task_wakes (in working rooms
	// or when a person asks; held back when stopped), people via a room notification.
	// Never copy the task title into notifications so removing a task leaves zero title text behind.
	if askedKind != nil && askedID != nil {
		if *askedKind == "persona" && !(actor.Kind == "persona" && actor.ID == *askedID) {
			if werr := queueTaskWakeTx(ctx, tx, actor, t.id, t.roomID, *askedID, "asked", goalVer, 0); werr != nil {
				return TaskView{}, werr
			}
		} else if *askedKind == "user" && !(actor.Kind == "user" && actor.ID == *askedID) {
			quiet, qerr := isRoomNotifQuietTx(ctx, tx, *askedID, t.roomID, "task_asked", actor.Kind)
			if qerr != nil {
				return TaskView{}, qerr
			}
			body := fmt.Sprintf("%s asked you to take a task", actor.Name)
			var nid string
			var createdAt time.Time
			if nerr := tx.QueryRow(ctx, `
				INSERT INTO notifications (user_id, kind, room_id, task_id, body, quiet)
				VALUES ($1, 'task_asked', $2, $3, $4, $5)
				RETURNING id, created_at`, *askedID, t.roomID, t.id, body, quiet).Scan(&nid, &createdAt); nerr != nil {
				return TaskView{}, nerr
			}
			if !quiet && outNotifs != nil {
				var roomName string
				_ = tx.QueryRow(ctx, `SELECT name FROM rooms WHERE id = $1`, t.roomID).Scan(&roomName)
				*outNotifs = append(*outNotifs, CreatedNotification{
					UserID: *askedID,
					Notification: Notification{
						ID:        nid,
						Kind:      "task_asked",
						ServerID:  t.serverID,
						RoomID:    t.roomID,
						RoomName:  roomName,
						TaskID:    t.id,
						From:      "Chattermax",
						Snippet:   body,
						Quiet:     false,
						CreatedAt: createdAt,
					},
				})
			}
		}
	}

	view, err := buildTaskView(ctx, tx, t, &actor, time.Now())
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return view, nil
}

// GetTask returns a single task visible to actor (room privacy enforced).
func (s *Store) GetTask(ctx context.Context, actor TaskActor, taskID string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	t, err := scanRawTask(s.pool.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	_, allowed, err := actorCanAccessRoomTx(ctx, s.pool, actor, t.roomID)
	if err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	return buildTaskView(ctx, s.pool, t, &actor, time.Now())
}

// ListTasks returns tasks in roomID (or across all rooms granted to a persona when roomID is empty).
func (s *Store) ListTasks(ctx context.Context, actor TaskActor, roomID string, limit int) ([]TaskView, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	roomID = strings.TrimSpace(roomID)
	var rows pgx.Rows
	var err error
	if roomID != "" {
		if !isValidUUID(roomID) {
			return nil, ErrTaskNotFound
		}
		_, allowed, aerr := actorCanAccessRoomTx(ctx, s.pool, actor, roomID)
		if aerr != nil {
			return nil, aerr
		}
		if !allowed {
			return nil, ErrTaskNotFound
		}
		rows, err = s.pool.Query(ctx, `
			SELECT `+taskSelectCols+` FROM tasks
			WHERE room_id = $1 AND deleted_at IS NULL
			ORDER BY updated_at DESC LIMIT $2`, roomID, limit)
	} else {
		if actor.Kind != "persona" || !isValidUUID(actor.ID) {
			return nil, ErrTaskNotFound
		}
		rows, err = s.pool.Query(ctx, `
			SELECT `+taskSelectCols+` FROM tasks t
			WHERE t.deleted_at IS NULL
			  AND EXISTS (SELECT 1 FROM persona_room_grants g WHERE g.persona_id = $1 AND g.room_id = t.room_id)
			ORDER BY t.updated_at DESC LIMIT $2`, actor.ID, limit)
	}
	if err != nil {
		return nil, err
	}
	var raw []rawTask
	for rows.Next() {
		t, err := scanRawTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]TaskView, 0, len(raw))
	for _, t := range raw {
		v, err := buildTaskView(ctx, s.pool, t, &actor, now)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// UpdateTaskFace sets or clears the Face (one picture or one line). Creator only.
func (s *Store) UpdateTaskFace(ctx context.Context, actor TaskActor, taskID, attachmentID, line string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutFace, 0, ""); err != nil {
		return TaskView{}, err
	}
	if t.createdByKind != actor.Kind || t.createdByID != actor.ID {
		return TaskView{}, errTaskForbid("only whoever created this task can change its face")
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}
	faceAttID, faceLine, err := validateTaskFaceTx(ctx, tx, t.roomID, attachmentID, line)
	if err != nil {
		return TaskView{}, err
	}
	now := time.Now()
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET face_attachment_id = $2, face_line = $3, rev = rev + 1, updated_at = $4, last_used_at = $4
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, faceAttID, faceLine, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "face_updated", "", map[string]any{"rev": t.rev}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// SetTaskGoal writes goal v1 or creates a new goal version. Refused for any past
// or present builder (naming who else in the room can write it).
func (s *Store) SetTaskGoal(ctx context.Context, actor TaskActor, taskID string, in TaskGoalInput) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	outcome, outOfScope, reason, criteria, err := validateTaskGoalInput(in)
	if err != nil {
		return TaskView{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}

	// Any builder (past or present) cannot write or change the goal.
	_, builderSet, err := loadTaskBuildersTx(ctx, tx, t.id)
	if err != nil {
		return TaskView{}, err
	}
	if builderSet[actor.Kind+":"+actor.ID] {
		alts, _ := roomAlternativesTx(ctx, tx, t.roomID, builderSet)
		if len(alts) > 0 {
			return TaskView{}, errTaskForbid(fmt.Sprintf("a builder cannot write or change the goal (someone else in this room can: %s)", strings.Join(alts, ", ")))
		}
		return TaskView{}, errTaskForbid("a builder cannot write or change the goal")
	}

	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutGoalSet, t.goalVersion, ""); err != nil {
		return TaskView{}, err
	}

	newVer := t.goalVersion + 1
	if _, err := insertTaskGoalTx(ctx, tx, t.id, newVer, actor, outcome, outOfScope, reason, criteria); err != nil {
		return TaskView{}, err
	}

	nextState := t.state
	if nextState == "finished" || (nextState == "waiting" && t.promisedByID != nil) {
		if t.promisedByID != nil && *t.promisedByID != "" {
			nextState = "in_progress"
		} else {
			nextState = "waiting"
		}
	}
	now := time.Now()
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET goal_version = $2, state = $3, rev = rev + 1, updated_at = $4, last_used_at = $4
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, newVer, nextState, now))
	if err != nil {
		return TaskView{}, err
	}

	// Store only metadata (no sensitive goal text) in task_events so redaction is total.
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "goal_set", "", map[string]any{
		"goalVersion":   newVer,
		"criteriaCount": len(criteria),
		"rev":           t.rev,
	}); err != nil {
		return TaskView{}, err
	}

	// Goal changes (version >= 2) wake the current promiser persona
	// and any persona who previously said yes on an older goal version, once each.
	if newVer >= 2 {
		targets := map[string]bool{}
		if t.promisedByKind != nil && *t.promisedByKind == "persona" && t.promisedByID != nil {
			targets[*t.promisedByID] = true
		}
		pRows, perr := tx.Query(ctx, `
			SELECT DISTINCT checker_id::text FROM task_checks
			WHERE task_id = $1 AND verdict = 'passed' AND checker_kind = 'persona' AND goal_version < $2`,
			t.id, newVer)
		if perr == nil {
			for pRows.Next() {
				var pid string
				if pRows.Scan(&pid) == nil && pid != "" {
					targets[pid] = true
				}
			}
			pRows.Close()
		}
		for pid := range targets {
			if actor.Kind == "persona" && actor.ID == pid {
				continue
			}
			if werr := queueTaskWakeTx(ctx, tx, actor, t.id, t.roomID, pid, "goal_changed", newVer, t.handinVersion); werr != nil {
				return TaskView{}, werr
			}
		}
	}

	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// RedactTaskGoal empties mistaken private text from a goal version and its
// criteria in place while preserving who wrote/redacted it and when.
func (s *Store) RedactTaskGoal(ctx context.Context, actor TaskActor, taskID string, goalVersion int, reason string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	if goalVersion < 1 {
		return TaskView{}, errTaskBad("goalVersion must be >= 1")
	}
	reason = cleanSingleLine(reason)
	if utf8.RuneCountInString(reason) > TaskMaxLineRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("reason must be %d characters or fewer", TaskMaxLineRunes))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}

	var goalID, writtenKind, writtenID string
	err = tx.QueryRow(ctx, `
		SELECT id::text, written_by_kind, written_by_id::text
		FROM task_goal_versions
		WHERE task_id = $1 AND version = $2`, taskID, goalVersion).Scan(&goalID, &writtenKind, &writtenID)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}

	canRedact := writtenKind == actor.Kind && writtenID == actor.ID
	if !canRedact && actor.Kind == "user" {
		var isAdmin bool
		_ = tx.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM server_members WHERE server_id = $1 AND user_id = $2 AND role IN ('owner','admin'))
				OR EXISTS (SELECT 1 FROM room_members WHERE room_id = $3 AND user_id = $2 AND role = 'moderator')`,
			t.serverID, actor.ID, t.roomID).Scan(&isAdmin)
		canRedact = isAdmin
	}
	if !canRedact {
		return TaskView{}, errTaskForbid("only the goal's author or a room admin can redact a goal")
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutGoalRedact, goalVersion, ""); err != nil {
		return TaskView{}, err
	}

	now := time.Now()
	if _, err := tx.Exec(ctx, `
		UPDATE task_goal_versions
		SET outcome = '', out_of_scope = '', reason = '',
		    redacted_at = $2, redacted_by_kind = $3, redacted_by_id = $4, redacted_by_name = $5
		WHERE id = $1`, goalID, now, actor.Kind, actor.ID, actor.Name); err != nil {
		return TaskView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_goal_criteria
		SET name = 'redacted-' || position::text, text = ''
		WHERE goal_version_id = $1`, goalID); err != nil {
		return TaskView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_handin_answers a
		SET criterion_name = c.name
		FROM task_goal_criteria c
		WHERE a.criterion_id = c.id AND c.goal_version_id = $1`, goalID); err != nil {
		return TaskView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_checks
		SET criteria_names = '{}'
		WHERE task_id = $1 AND goal_version = $2`, taskID, goalVersion); err != nil {
		return TaskView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_events
		SET detail = detail - 'criteria'
		WHERE task_id = $1 AND event IN ('checked_passed', 'finished') AND (detail->>'goalVersion')::int = $2`, taskID, goalVersion); err != nil {
		return TaskView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_events
		SET reason = ''
		WHERE task_id = $1 AND event = 'goal_set' AND (detail->>'goalVersion')::int = $2`, taskID, goalVersion); err != nil {
		return TaskView{}, err
	}

	nextState := t.state
	if goalVersion == t.goalVersion && nextState == "finished" {
		if t.promisedByID != nil && *t.promisedByID != "" {
			nextState = "in_progress"
		} else {
			nextState = "waiting"
		}
	}
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET state = $2, rev = rev + 1, updated_at = $3, last_used_at = $3
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, nextState, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "goal_redacted", reason, map[string]any{
		"goalVersion": goalVersion,
		"rev":         t.rev,
	}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// PromiseTask takes or updates the caller's own promise. Refused if the caller
// wrote the current goal in force or another holds the promise.
func (s *Store) PromiseTask(ctx context.Context, actor TaskActor, taskID, text string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	text = cleanSingleLine(text)
	if text == "" {
		return TaskView{}, errTaskBad("promise text is required (what you promise to do)")
	}
	if utf8.RuneCountInString(text) > TaskMaxLineRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("promise text must be %d characters or fewer", TaskMaxLineRunes))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if t.state == "finished" {
		return TaskView{}, errTaskConf("this task is already finished")
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutPromise, 0, ""); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}

	// Whoever wrote the goal in force cannot take the promise.
	if t.goalVersion >= 1 {
		_, goal, gerr := loadTaskGoalTx(ctx, tx, t.id, t.goalVersion)
		if gerr != nil {
			return TaskView{}, gerr
		}
		if goal != nil && goal.WrittenBy.Kind == actor.Kind && goal.WrittenBy.ID == actor.ID {
			alts, _ := roomAlternativesTx(ctx, tx, t.roomID, map[string]bool{actor.Kind + ":" + actor.ID: true})
			if len(alts) > 0 {
				return TaskView{}, errTaskForbid(fmt.Sprintf("whoever wrote the goal in force cannot promise this task (someone else in this room can: %s)", strings.Join(alts, ", ")))
			}
			return TaskView{}, errTaskForbid("whoever wrote the goal in force cannot promise this task")
		}
	}

	// Only the promiser may update their own promise; never overwrite another's.
	if t.promisedByID != nil && *t.promisedByID != "" {
		if t.promisedByKind == nil || *t.promisedByKind != actor.Kind || *t.promisedByID != actor.ID {
			return TaskView{}, errTaskConf(fmt.Sprintf("only the one who promises can change it; currently promised by %s", t.promisedByName))
		}
	}

	// Record permanent builder history.
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_builders (task_id, actor_kind, actor_id, actor_name, first_role)
		VALUES ($1,$2,$3,$4,'promise')
		ON CONFLICT (task_id, actor_kind, actor_id) DO NOTHING`,
		t.id, actor.Kind, actor.ID, actor.Name); err != nil {
		return TaskView{}, err
	}

	nextState := t.state
	if nextState == "waiting" {
		nextState = "in_progress"
	}
	now := time.Now()
	promisedAt := now
	if t.promisedAt != nil {
		promisedAt = *t.promisedAt
	}
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET promised_by_kind = $2, promised_by_id = $3, promised_by_name = $4,
		    promised_text = $5, promised_at = $6, state = $7,
		    rev = rev + 1, updated_at = $8, last_used_at = $8
		WHERE id = $1
		RETURNING `+taskSelectCols,
		taskID, actor.Kind, actor.ID, actor.Name, text, promisedAt, nextState, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "promised", text, map[string]any{"rev": t.rev}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// ReleaseTaskPromise releases ONLY the caller's own promise. Permanent builder
// history in task_builders is intentionally preserved.
func (s *Store) ReleaseTaskPromise(ctx context.Context, actor TaskActor, taskID, reason string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	reason = cleanSingleLine(reason)
	if utf8.RuneCountInString(reason) > TaskMaxLineRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("reason must be %d characters or fewer", TaskMaxLineRunes))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if t.state == "finished" {
		return TaskView{}, errTaskConf("this task is already finished")
	}
	if t.promisedByID == nil || *t.promisedByID == "" {
		return TaskView{}, errTaskConf("nobody currently holds a promise on this task")
	}
	if t.promisedByKind == nil || *t.promisedByKind != actor.Kind || *t.promisedByID != actor.ID {
		return TaskView{}, errTaskForbid("only the one who promised can release their promise")
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutPromiseRelease, 0, ""); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}

	nextState := t.state
	if nextState == "in_progress" {
		nextState = "waiting"
	}
	now := time.Now()
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET promised_by_kind = NULL, promised_by_id = NULL, promised_by_name = '',
		    promised_text = '', promised_at = NULL, state = $2,
		    rev = rev + 1, updated_at = $3, last_used_at = $3
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, nextState, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "promise_released", reason, map[string]any{"rev": t.rev}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// SetTaskStuck marks a task stuck (requires a plain non-empty sentence) or unstuck.
func (s *Store) SetTaskStuck(ctx context.Context, actor TaskActor, taskID string, stuck bool, reason string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	reason = cleanSingleLine(reason)
	if stuck && reason == "" {
		return TaskView{}, errTaskBad("marking a task stuck needs one plain sentence saying why")
	}
	if utf8.RuneCountInString(reason) > TaskMaxLineRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("reason must be %d characters or fewer", TaskMaxLineRunes))
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if t.state == "finished" {
		return TaskView{}, errTaskConf("a finished task cannot be marked stuck")
	}
	stuckMut := taskMutStuckSet
	if !stuck {
		stuckMut = taskMutStuckClear
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, stuckMut, 0, ""); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}

	nextState := "stuck"
	stuckReason := reason
	var stuckByKind *string
	ak := actor.Kind
	stuckByKind = &ak
	evName := "stuck"
	if !stuck {
		stuckReason = ""
		stuckByKind = nil
		evName = "unstuck"
		if t.promisedByID != nil && *t.promisedByID != "" {
			nextState = "in_progress"
		} else {
			nextState = "waiting"
		}
	}
	now := time.Now()
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET state = $2, stuck_reason = $3, stuck_by_kind = $4, rev = rev + 1, updated_at = $5, last_used_at = $5
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, nextState, stuckReason, stuckByKind, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, evName, reason, map[string]any{"rev": t.rev}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// SubmitTaskHandin submits a versioned hand-in answering every active criterion
// by name with evidence. Refuses if any criterion is missing (naming it), if the
// caller wrote the current goal in force, and clears earlier check yeses.
func (s *Store) SubmitTaskHandin(ctx context.Context, actor TaskActor, taskID string, in TaskHandinInput) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	summary := cleanMultiLine(in.Summary)
	if utf8.RuneCountInString(summary) > TaskMaxTextRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("summary must be %d characters or fewer", TaskMaxTextRunes))
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if t.state == "finished" {
		return TaskView{}, errTaskConf("this task is already finished")
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutHandin, 0, ""); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}
	if t.goalVersion < 1 {
		return TaskView{}, errTaskBad("a goal is needed before handing in")
	}
	_, goal, err := loadTaskGoalTx(ctx, tx, t.id, t.goalVersion)
	if err != nil {
		return TaskView{}, err
	}
	if goal == nil || goal.Redacted || len(goal.Criteria) == 0 {
		return TaskView{}, errTaskBad("the current goal was redacted; write a new goal before handing in")
	}
	// Goal author in force cannot hand in work on it.
	if goal.WrittenBy.Kind == actor.Kind && goal.WrittenBy.ID == actor.ID {
		alts, _ := roomAlternativesTx(ctx, tx, t.roomID, map[string]bool{actor.Kind + ":" + actor.ID: true})
		if len(alts) > 0 {
			return TaskView{}, errTaskForbid(fmt.Sprintf("whoever wrote the goal in force cannot hand in work on it (someone else in this room can: %s)", strings.Join(alts, ", ")))
		}
		return TaskView{}, errTaskForbid("whoever wrote the goal in force cannot hand in work on it")
	}

	byName := map[string]TaskCriterion{}
	byID := map[string]TaskCriterion{}
	for _, c := range goal.Criteria {
		byName[strings.ToLower(c.Name)] = c
		byID[c.ID] = c
	}

	type resolvedAns struct {
		crit     TaskCriterion
		answer   string
		evidence string
	}
	matched := map[string]resolvedAns{}
	for _, raw := range in.Answers {
		ref := strings.TrimSpace(raw.Criterion)
		crit, ok := byID[ref]
		if !ok {
			crit, ok = byName[strings.ToLower(ref)]
		}
		if !ok {
			return TaskView{}, errTaskBad(fmt.Sprintf("unknown criterion %q", ref))
		}
		if _, dup := matched[crit.ID]; dup {
			return TaskView{}, errTaskBad(fmt.Sprintf("duplicate answer for criterion %q", crit.Name))
		}
		ans := cleanMultiLine(raw.Answer)
		if ans == "" {
			return TaskView{}, errTaskBad(fmt.Sprintf("criterion %q needs an answer", crit.Name))
		}
		if utf8.RuneCountInString(ans) > TaskMaxTextRunes {
			return TaskView{}, errTaskBad(fmt.Sprintf("answer for %q must be %d characters or fewer", crit.Name, TaskMaxTextRunes))
		}
		ev := cleanMultiLine(raw.Evidence)
		if ev == "" {
			return TaskView{}, errTaskBad(fmt.Sprintf("criterion %q needs evidence (a link, test, or picture)", crit.Name))
		}
		if utf8.RuneCountInString(ev) > TaskMaxTextRunes {
			return TaskView{}, errTaskBad(fmt.Sprintf("evidence for %q must be %d characters or fewer", crit.Name, TaskMaxTextRunes))
		}
		matched[crit.ID] = resolvedAns{crit: crit, answer: ans, evidence: ev}
	}

	var missing []string
	for _, c := range goal.Criteria {
		if _, ok := matched[c.ID]; !ok {
			missing = append(missing, c.Name)
		}
	}
	if len(missing) > 0 {
		return TaskView{}, errTaskBad(fmt.Sprintf("hand-in is missing answers for: %s", strings.Join(missing, ", ")))
	}

	// Permanent builder history.
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_builders (task_id, actor_kind, actor_id, actor_name, first_role)
		VALUES ($1,$2,$3,$4,'handin')
		ON CONFLICT (task_id, actor_kind, actor_id) DO NOTHING`,
		t.id, actor.Kind, actor.ID, actor.Name); err != nil {
		return TaskView{}, err
	}

	now := time.Now()
	// A new hand-in clears earlier check yeses.
	if _, err := tx.Exec(ctx, `
		UPDATE task_checks SET superseded_at = $2
		WHERE task_id = $1 AND verdict = 'passed' AND superseded_at IS NULL`, t.id, now); err != nil {
		return TaskView{}, err
	}

	newVer := t.handinVersion + 1
	var handinID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO task_handins (task_id, version, goal_version, by_kind, by_id, by_name, summary)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING id::text`,
		t.id, newVer, t.goalVersion, actor.Kind, actor.ID, actor.Name, summary,
	).Scan(&handinID); err != nil {
		return TaskView{}, err
	}
	for _, c := range goal.Criteria {
		ra := matched[c.ID]
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_handin_answers (handin_id, criterion_id, criterion_name, answer, evidence)
			VALUES ($1,$2,$3,$4,$5)`,
			handinID, c.ID, c.Name, ra.answer, ra.evidence); err != nil {
			return TaskView{}, err
		}
	}

	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET handin_version = $2, state = 'waiting', stuck_reason = '', stuck_by_kind = NULL,
		    rev = rev + 1, updated_at = $3, last_used_at = $3
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, newVer, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "handed_in", summary, map[string]any{
		"handinVersion": newVer,
		"goalVersion":   t.goalVersion,
		"rev":           t.rev,
	}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// CheckTask records a second pair of eyes passing or handing back a hand-in.
// Enforces: no self-check (past or present builders), exact goal/handin/rev
// pinning (returns current TaskView + ErrTaskStale on mismatch), personDecides
// human-only enforcement, and same-owner disclosure.
func (s *Store) CheckTask(ctx context.Context, actor TaskActor, taskID string, in TaskCheckInput) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	verdict := strings.ToLower(strings.TrimSpace(in.Verdict))
	if verdict != "passed" && verdict != "handed_back" {
		return TaskView{}, errTaskBad(`verdict must be "passed" or "handed_back"`)
	}
	note := cleanMultiLine(in.Note)
	if utf8.RuneCountInString(note) > TaskMaxTextRunes {
		return TaskView{}, errTaskBad(fmt.Sprintf("note must be %d characters or fewer", TaskMaxTextRunes))
	}
	if verdict == "handed_back" && note == "" {
		return TaskView{}, errTaskBad("handing back needs a plain note explaining why")
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	if t.state == "finished" {
		return TaskView{}, errTaskConf("this task is already finished")
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutCheck, 0, ""); err != nil {
		return TaskView{}, err
	}
	if t.state == "stuck" {
		return TaskView{}, errTaskConf("this task is stuck; clear stuck before checking")
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}
	if t.goalVersion < 1 || t.handinVersion < 1 {
		return TaskView{}, errTaskBad("there is no hand-in to check yet")
	}
	if verdict == "passed" {
		var alreadyHandedBack bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM task_checks
				WHERE task_id = $1 AND goal_version = $2 AND handin_version = $3 AND verdict = 'handed_back'
			)`, t.id, t.goalVersion, t.handinVersion).Scan(&alreadyHandedBack); err != nil {
			return TaskView{}, err
		}
		if alreadyHandedBack {
			return TaskView{}, errTaskConf("this hand-in was handed back; a fresh hand-in is needed before it can pass")
		}
	}

	// Pin goalVersion, handinVersion, and rev; return current view on 409.
	if in.GoalVersion != t.goalVersion || in.HandinVersion != t.handinVersion || in.Rev != t.rev {
		cur, berr := buildTaskView(ctx, tx, t, &actor, time.Now())
		if berr != nil {
			return TaskView{}, berr
		}
		return cur, ErrTaskStale
	}

	// No builder (past or present) may check or finish their own task.
	_, builderSet, err := loadTaskBuildersTx(ctx, tx, t.id)
	if err != nil {
		return TaskView{}, err
	}
	if builderSet[actor.Kind+":"+actor.ID] {
		return TaskView{}, errTaskForbid("nobody can check or finish their own task; a second pair of eyes is needed")
	}

	_, goal, err := loadTaskGoalTx(ctx, tx, t.id, t.goalVersion)
	if err != nil {
		return TaskView{}, err
	}
	if goal == nil || goal.Redacted || len(goal.Criteria) == 0 {
		return TaskView{}, errTaskBad("the current goal was redacted; a new goal and hand-in are needed")
	}
	handin, err := loadTaskHandinTx(ctx, tx, t.id, t.handinVersion)
	if err != nil {
		return TaskView{}, err
	}
	if handin == nil || handin.GoalVersion != t.goalVersion {
		return TaskView{}, errTaskBad("the goal changed since the last hand-in; a fresh hand-in is needed before checking")
	}

	// If an agent checks work built by its own owner OR by another agent of the
	// same owner, allow it but explicitly record and display "both belong to <OwnerName>".
	// When a person checks their own agent's work, that is normal and needs no notice.
	sameOwner := false
	sameOwnerName := ""
	if actor.Kind == "persona" {
		ownerUID := actor.OwnerUserID
		if ownerUID == "" {
			_ = tx.QueryRow(ctx, `SELECT owner_user_id::text FROM personas WHERE id = $1`, actor.ID).Scan(&ownerUID)
		}
		if ownerUID != "" {
			var ownerName string
			qerr := tx.QueryRow(ctx, `
				SELECT u.display_name
				FROM users u
				WHERE u.id = $2
				  AND (
				    EXISTS (
				      SELECT 1 FROM task_builders tb
				      WHERE tb.task_id = $1 AND tb.actor_kind = 'user' AND tb.actor_id = $2
				    )
				    OR EXISTS (
				      SELECT 1 FROM task_builders tb
				      JOIN personas p ON p.id = tb.actor_id
				      WHERE tb.task_id = $1 AND tb.actor_kind = 'persona' AND p.owner_user_id = $2
				    )
				  )
				LIMIT 1`, t.id, ownerUID).Scan(&ownerName)
			if qerr == nil && ownerName != "" {
				sameOwner = true
				sameOwnerName = ownerName
			}
		}
	}

	now := time.Now()
	if verdict == "handed_back" {
		// Supersede any partial yeses on this hand-in.
		if _, err := tx.Exec(ctx, `
			UPDATE task_checks SET superseded_at = $2
			WHERE task_id = $1 AND verdict = 'passed' AND superseded_at IS NULL`, t.id, now); err != nil {
			return TaskView{}, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_checks (
				task_id, goal_version, handin_version,
				checker_kind, checker_id, checker_name,
				verdict, criteria_names, note, same_owner, same_owner_name
			) VALUES ($1,$2,$3,$4,$5,$6,'handed_back','{}',$7,$8,$9)`,
			t.id, t.goalVersion, t.handinVersion,
			actor.Kind, actor.ID, actor.Name,
			note, sameOwner, sameOwnerName); err != nil {
			return TaskView{}, err
		}
		nextState := "waiting"
		if t.promisedByID != nil && *t.promisedByID != "" {
			nextState = "in_progress"
		}
		t, err = scanRawTask(tx.QueryRow(ctx, `
			UPDATE tasks
			SET state = $2, rev = rev + 1, updated_at = $3, last_used_at = $3
			WHERE id = $1
			RETURNING `+taskSelectCols, taskID, nextState, now))
		if err != nil {
			return TaskView{}, err
		}
		evDetail := map[string]any{
			"goalVersion":   t.goalVersion,
			"handinVersion": t.handinVersion,
			"rev":           t.rev,
		}
		if sameOwner {
			evDetail["sameOwner"] = true
			evDetail["sameOwnerNotice"] = fmt.Sprintf("both belong to %s", sameOwnerName)
		}
		if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "handed_back", note, evDetail); err != nil {
			return TaskView{}, err
		}
		// Wake builder persona once when handed back (working room or human checker).
		if handin.By.Kind == "persona" {
			if err := queueTaskWakeTx(ctx, tx, actor, t.id, t.roomID, handin.By.ID, "handed_back", t.goalVersion, t.handinVersion); err != nil {
				return TaskView{}, err
			}
		}
		v, err := buildTaskView(ctx, tx, t, &actor, now)
		if err != nil {
			return TaskView{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return TaskView{}, err
		}
		return v, nil
	}

	// verdict == "passed": resolve targeted criteria (default: all active criteria).
	byName := map[string]TaskCriterion{}
	byID := map[string]TaskCriterion{}
	for _, c := range goal.Criteria {
		byName[strings.ToLower(c.Name)] = c
		byID[c.ID] = c
	}
	var targetCriteria []TaskCriterion
	if len(in.Criteria) == 0 {
		targetCriteria = append(targetCriteria, goal.Criteria...)
	} else {
		seen := map[string]bool{}
		for _, raw := range in.Criteria {
			ref := strings.TrimSpace(raw)
			crit, ok := byID[ref]
			if !ok {
				crit, ok = byName[strings.ToLower(ref)]
			}
			if !ok {
				return TaskView{}, errTaskBad(fmt.Sprintf("unknown criterion %q", ref))
			}
			if !seen[crit.ID] {
				seen[crit.ID] = true
				targetCriteria = append(targetCriteria, crit)
			}
		}
	}

	// Criteria marked "a person decides" refuse persona keys.
	if actor.Kind == "persona" {
		var humanOnlyNames []string
		for _, c := range targetCriteria {
			if c.PersonDecides {
				humanOnlyNames = append(humanOnlyNames, c.Name)
			}
		}
		if len(humanOnlyNames) > 0 {
			return TaskView{}, fmt.Errorf("%w: %s (marked: a person decides)", ErrTaskHumanOnly, strings.Join(humanOnlyNames, ", "))
		}
	}

	critNames := make([]string, 0, len(targetCriteria))
	for _, c := range targetCriteria {
		critNames = append(critNames, c.Name)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_checks (
			task_id, goal_version, handin_version,
			checker_kind, checker_id, checker_name,
			verdict, criteria_names, note, same_owner, same_owner_name
		) VALUES ($1,$2,$3,$4,$5,$6,'passed',$7,$8,$9,$10)`,
		t.id, t.goalVersion, t.handinVersion,
		actor.Kind, actor.ID, actor.Name,
		critNames, note, sameOwner, sameOwnerName); err != nil {
		return TaskView{}, err
	}

	// Re-evaluate whether EVERY active criterion of (goalVersion, handinVersion) is now passed.
	_, activePassed, activeHumanPassed, err := loadTaskChecksTx(ctx, tx, t)
	if err != nil {
		return TaskView{}, err
	}
	allPassed := true
	for _, c := range goal.Criteria {
		low := strings.ToLower(c.Name)
		if c.PersonDecides {
			if !activeHumanPassed[low] {
				allPassed = false
				break
			}
		} else if !activePassed[low] {
			allPassed = false
			break
		}
	}

	nextState := t.state
	if allPassed {
		nextState = "finished"
	} else {
		nextState = "waiting"
	}
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET state = $2, stuck_reason = '', rev = rev + 1, updated_at = $3, last_used_at = $3
		WHERE id = $1
		RETURNING `+taskSelectCols, taskID, nextState, now))
	if err != nil {
		return TaskView{}, err
	}

	evDetail := map[string]any{
		"goalVersion":   t.goalVersion,
		"handinVersion": t.handinVersion,
		"criteria":      critNames,
		"rev":           t.rev,
	}
	if sameOwner {
		evDetail["sameOwner"] = true
		evDetail["sameOwnerNotice"] = fmt.Sprintf("both belong to %s", sameOwnerName)
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "checked_passed", note, evDetail); err != nil {
		return TaskView{}, err
	}
	if allPassed {
		if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "finished", note, evDetail); err != nil {
			return TaskView{}, err
		}
		if _, merr := tx.Exec(ctx, `
			UPDATE notifications
			SET read_at = now()
			WHERE task_id = $1 AND read_at IS NULL`, t.id); merr != nil {
			return TaskView{}, merr
		}
		// Wake builder persona once when task passes (working room or human checker).
		if handin.By.Kind == "persona" {
			if err := queueTaskWakeTx(ctx, tx, actor, t.id, t.roomID, handin.By.ID, "passed", t.goalVersion, t.handinVersion); err != nil {
				return TaskView{}, err
			}
		}
	}

	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// queueTaskWakeTx records at most one waiting wake per (task_id, target_persona_id)
// so a stopped room (or rapid changes before a wake pass) never floods on resume.
// In a room for people, only what a person does wakes an agent; an agent's action
// stands on the card without waking another agent. In a working room, agents may
// wake each other (still held back while a stop stands).
func queueTaskWakeTx(ctx context.Context, tx pgx.Tx, actor TaskActor, taskID, roomID, targetPersonaID, wakeKind string, goalVersion, handinVersion int) error {
	var roomKind string
	var workingUntil *time.Time
	var peopleOnly bool
	if err := tx.QueryRow(ctx, `SELECT room_kind, working_until, people_only FROM rooms WHERE id = $1`, roomID).Scan(&roomKind, &workingUntil, &peopleOnly); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if peopleOnly {
		return nil
	}
	var targetWriteMode string
	var targetPolicy, personaPolicy *string
	gerr := tx.QueryRow(ctx, `
		SELECT g.write_mode, g.respond_policy, p.respond_policy
		FROM persona_room_grants g
		JOIN personas p ON p.id = g.persona_id
		WHERE g.persona_id = $1 AND g.room_id = $2`, targetPersonaID, roomID).Scan(&targetWriteMode, &targetPolicy, &personaPolicy)
	if gerr != nil && !errors.Is(gerr, pgx.ErrNoRows) {
		return gerr
	}
	if gerr == nil {
		pp := "mentioned"
		if personaPolicy != nil {
			pp = *personaPolicy
		}
		if targetWriteMode != "write" || EffectiveRespondPolicy(pp, targetPolicy) == "passive" {
			return nil
		}
	}
	if actor.Kind == "persona" {
		if roomKind != "working" || (workingUntil != nil && !workingUntil.After(time.Now())) {
			return nil
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE task_wakes
		SET wake_kind = $3, goal_version = $4, handin_version = $5, created_at = now()
		WHERE id = (
			SELECT id FROM task_wakes
			WHERE task_id = $1 AND target_persona_id = $2 AND notified_at IS NULL
			ORDER BY created_at DESC
			LIMIT 1
		)
		  AND notified_at IS NULL`,
		taskID, targetPersonaID, wakeKind, goalVersion, handinVersion)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO task_wakes (task_id, room_id, target_persona_id, wake_kind, goal_version, handin_version)
		VALUES ($1,$2,$3,$4,$5,$6)`,
		taskID, roomID, targetPersonaID, wakeKind, goalVersion, handinVersion)
	return err
}

// RunTaskWakePass frees orphaned task promises and delivers queued
// task wakes (handed_back, passed, goal_changed) through the same
// background loop and system-message mechanism as decision cards.
func (s *Store) RunTaskWakePass(ctx context.Context, now time.Time) ([]TaskWakeResult, error) {
	if now.IsZero() {
		now = time.Now()
	}
	results := s.releaseOrphanTaskPromises(ctx, now)

	rows, err := s.pool.Query(ctx, `
		SELECT tw.id::text
		FROM task_wakes tw
		JOIN rooms r ON r.id = tw.room_id
		LEFT JOIN personas p ON p.id = tw.target_persona_id
		LEFT JOIN persona_room_grants g ON g.persona_id = tw.target_persona_id AND g.room_id = tw.room_id
		WHERE tw.notified_at IS NULL
		  AND NOT r.working_paused
		  AND NOT r.people_only
		  AND COALESCE(g.write_mode, 'write') = 'write'
		  AND COALESCE(g.respond_policy, p.respond_policy, 'mentioned') <> 'passive'
		ORDER BY tw.created_at ASC
		LIMIT 25`)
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
		res, ok, werr := s.wakeOneTask(ctx, id, now)
		if werr != nil {
			log.Printf("task wake %s: %v", id, werr)
			continue
		}
		if ok {
			results = append(results, res)
		}
	}
	return results, nil
}

func (s *Store) releaseOrphanTaskPromises(ctx context.Context, now time.Time) []TaskWakeResult {
	// Filter healthy promised tasks out in SQL so 25 healthy tasks never starve an orphan.
	rows, err := s.pool.Query(ctx, `
		SELECT t.id::text FROM tasks t
		WHERE t.deleted_at IS NULL
		  AND t.promised_by_id IS NOT NULL
		  AND t.state <> 'finished'
		  AND (
		    (t.promised_by_kind = 'user' AND NOT EXISTS (
		      SELECT 1 FROM rooms r
		      JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = t.promised_by_id
		      WHERE r.id = t.room_id
		        AND (r.visibility = 'public'
		             OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = t.promised_by_id))
		    ))
		    OR
		    (t.promised_by_kind = 'persona' AND NOT (
		      EXISTS (SELECT 1 FROM personas p WHERE p.id = t.promised_by_id AND p.status = 'active')
		      AND EXISTS (SELECT 1 FROM persona_room_grants g WHERE g.persona_id = t.promised_by_id AND g.room_id = t.room_id)
		      AND EXISTS (SELECT 1 FROM persona_keys k WHERE k.persona_id = t.promised_by_id AND k.revoked_at IS NULL)
		    ))
		  )
		ORDER BY t.updated_at ASC
		LIMIT 25`)
	if err != nil {
		log.Printf("task orphan promise scan: %v", err)
		return nil
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	var results []TaskWakeResult
	for _, id := range ids {
		res, ok, oerr := s.releaseOneOrphanTaskPromise(ctx, id, now)
		if oerr != nil {
			log.Printf("task orphan promise %s: %v", id, oerr)
			continue
		}
		if ok {
			results = append(results, res)
		}
	}
	return results
}

func (s *Store) releaseOneOrphanTaskPromise(ctx context.Context, taskID string, now time.Time) (TaskWakeResult, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskWakeResult{}, false, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `
		SELECT `+taskSelectCols+` FROM tasks
		WHERE id = $1 AND deleted_at IS NULL AND promised_by_id IS NOT NULL AND state <> 'finished'
		FOR UPDATE SKIP LOCKED`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskWakeResult{}, false, nil
	}
	if err != nil {
		return TaskWakeResult{}, false, err
	}

	reason := ""
	switch *t.promisedByKind {
	case "user":
		var ok bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM rooms r
				JOIN server_members sm ON sm.server_id = r.server_id AND sm.user_id = $2
				WHERE r.id = $1
				  AND (r.visibility = 'public'
				       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = $2))
			)`, t.roomID, *t.promisedByID).Scan(&ok); err != nil {
			return TaskWakeResult{}, false, err
		}
		if ok {
			return TaskWakeResult{}, false, nil
		}
		reason = fmt.Sprintf("%s left the room", t.promisedByName)
	case "persona":
		var exists, inRoom, hasKey bool
		if err := tx.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active'),
				EXISTS (SELECT 1 FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2),
				EXISTS (SELECT 1 FROM persona_keys WHERE persona_id = $1 AND revoked_at IS NULL)`,
			*t.promisedByID, t.roomID).Scan(&exists, &inRoom, &hasKey); err != nil {
			return TaskWakeResult{}, false, err
		}
		switch {
		case !exists:
			reason = fmt.Sprintf("%s was deleted", t.promisedByName)
		case !inRoom:
			reason = fmt.Sprintf("%s was removed from the room", t.promisedByName)
		case !hasKey:
			reason = fmt.Sprintf("%s's key was revoked", t.promisedByName)
		default:
			return TaskWakeResult{}, false, nil
		}
	}

	nextState := t.state
	if nextState == "in_progress" {
		nextState = "waiting"
	}
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks
		SET promised_by_kind = NULL, promised_by_id = NULL, promised_by_name = '',
		    promised_text = '', promised_at = NULL, state = $2,
		    rev = rev + 1, updated_at = $3
		WHERE id = $1
		RETURNING `+taskSelectCols, t.id, nextState, now))
	if err != nil {
		return TaskWakeResult{}, false, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, TaskActor{Kind: "system", Name: "Chattermax"}, "promise_orphaned", reason, map[string]any{"rev": t.rev}); err != nil {
		return TaskWakeResult{}, false, err
	}
	v, err := buildTaskView(ctx, tx, t, nil, now)
	if err != nil {
		return TaskWakeResult{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskWakeResult{}, false, err
	}
	return TaskWakeResult{RoomID: t.roomID, Task: v}, true, nil
}

func (s *Store) wakeOneTask(ctx context.Context, wakeID string, now time.Time) (TaskWakeResult, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskWakeResult{}, false, err
	}
	defer tx.Rollback(ctx)

	// Lock order everywhere: 1. tasks (FOR UPDATE), 2. task_wakes (FOR UPDATE SKIP LOCKED), 3. rooms (FOR SHARE).
	// Reading task_id unlocked first prevents AB/BA deadlocks with CheckTask, SetTaskGoal, and DeleteTask.
	var taskID string
	err = tx.QueryRow(ctx, `
		SELECT task_id::text
		FROM task_wakes
		WHERE id = $1 AND notified_at IS NULL`, wakeID).Scan(&taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskWakeResult{}, false, nil
	}
	if err != nil {
		return TaskWakeResult{}, false, err
	}

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskWakeResult{}, false, nil
	}
	if err != nil {
		return TaskWakeResult{}, false, err
	}

	var roomID, targetPersonaID, wakeKind string
	err = tx.QueryRow(ctx, `
		SELECT room_id::text, target_persona_id::text, wake_kind
		FROM task_wakes
		WHERE id = $1 AND notified_at IS NULL
		FOR UPDATE SKIP LOCKED`, wakeID).Scan(&roomID, &targetPersonaID, &wakeKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskWakeResult{}, false, nil
	}
	if err != nil {
		return TaskWakeResult{}, false, err
	}

	if t.deletedAt != nil {
		_, _ = tx.Exec(ctx, `UPDATE task_wakes SET notified_at = $2, wake_status = 'cancelled' WHERE id = $1`, wakeID, now)
		_ = tx.Commit(ctx)
		return TaskWakeResult{}, false, nil
	}

	var roomPaused bool
	if err := tx.QueryRow(ctx, `SELECT working_paused FROM rooms WHERE id = $1 FOR SHARE`, roomID).Scan(&roomPaused); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TaskWakeResult{}, false, nil
		}
		return TaskWakeResult{}, false, err
	}
	if roomPaused {
		return TaskWakeResult{}, false, nil
	}

	var personaExists, personaPaused, inRoom, hasActiveKey bool
	if err := tx.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active'),
			EXISTS (SELECT 1 FROM personas WHERE id = $1 AND status = 'active' AND paused = true),
			EXISTS (SELECT 1 FROM persona_room_grants WHERE persona_id = $1 AND room_id = $2),
			EXISTS (SELECT 1 FROM persona_keys WHERE persona_id = $1 AND revoked_at IS NULL)`,
		targetPersonaID, roomID).Scan(&personaExists, &personaPaused, &inRoom, &hasActiveKey); err != nil {
		return TaskWakeResult{}, false, err
	}
	wakeStatus := "sent"
	switch {
	case !personaExists:
		wakeStatus = "persona_deleted"
	case !inRoom:
		wakeStatus = "persona_removed"
	case !hasActiveKey:
		wakeStatus = "key_revoked"
	}

	var wakeMsg *Message
	var wakeMsgID *string
	if wakeStatus == "sent" {
		// Never copy the task title into a wake line so removing a task leaves zero title text behind.
		var body string
		switch wakeKind {
		case "asked":
			body = fmt.Sprintf("Task for you (task %s). Use chattermax_task_read to read it and decide whether to promise.", t.id)
		case "handed_back":
			body = fmt.Sprintf("Task handed back (task %s). Use chattermax_task_read to read why.", t.id)
		case "passed":
			body = fmt.Sprintf("Task passed (task %s). Use chattermax_task_read to read the check.", t.id)
		default:
			body = fmt.Sprintf("Task goal changed (task %s). Use chattermax_task_read to read the new goal.", t.id)
		}
		q := `
			WITH ins AS (
				INSERT INTO messages (room_id, sender_user_id, sender_persona_id, sender_system, system_target_persona_id, suppressed_addressing, body)
				VALUES ($1, NULL, $2, true, $2, $3, $4)
				RETURNING ` + messageReturningCols + `
			)
			SELECT ` + resolvedCols + `
			FROM ins m ` + resolvedJoins
		m, merr := scanMessage(tx.QueryRow(ctx, q, roomID, targetPersonaID, personaPaused, body))
		if merr != nil {
			return TaskWakeResult{}, false, fmt.Errorf("insert task wake message: %w", merr)
		}
		if !personaPaused {
			m.Addressed = []string{targetPersonaID}
		}
		wakeMsg = &m
		mid := m.ID
		wakeMsgID = &mid
	}

	if _, err := tx.Exec(ctx, `
		UPDATE task_wakes
		SET notified_at = $2, wake_status = $3, wake_message_id = $4
		WHERE id = $1`, wakeID, now, wakeStatus, wakeMsgID); err != nil {
		return TaskWakeResult{}, false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_wakes
		SET notified_at = $3, wake_status = 'coalesced'
		WHERE task_id = $1 AND target_persona_id = $2 AND notified_at IS NULL AND id <> $4`,
		taskID, targetPersonaID, now, wakeID); err != nil {
		return TaskWakeResult{}, false, err
	}
	ev := "wake_sent"
	if wakeStatus != "sent" {
		ev = "wake_failed"
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, TaskActor{Kind: "system", Name: "Chattermax"}, ev, "", map[string]any{
		"wakeKind": wakeKind,
		"status":   wakeStatus,
	}); err != nil {
		return TaskWakeResult{}, false, err
	}
	v, err := buildTaskView(ctx, tx, t, nil, now)
	if err != nil {
		return TaskWakeResult{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskWakeResult{}, false, err
	}
	return TaskWakeResult{
		RoomID:      roomID,
		PersonaID:   targetPersonaID,
		WakeMessage: wakeMsg,
		Task:        v,
	}, true, nil
}

func canEditTaskLinksTx(ctx context.Context, q cardQueryer, t rawTask, actor TaskActor) (bool, error) {
	if t.createdByKind == actor.Kind && t.createdByID == actor.ID {
		return true, nil
	}
	if t.promisedByKind != nil && t.promisedByID != nil && *t.promisedByKind == actor.Kind && *t.promisedByID == actor.ID {
		return true, nil
	}
	_, builderSet, err := loadTaskBuildersTx(ctx, q, t.id)
	if err != nil {
		return false, err
	}
	return builderSet[actor.Kind+":"+actor.ID], nil
}

// AddTaskLink adds a "part_of" or "came_from" link from taskID to a task, card,
// or message that the caller can read. Only whoever created or works on the task
// may add links. Cross-room links remain invisible to viewers without access to
// the target room.
func (s *Store) AddTaskLink(ctx context.Context, actor TaskActor, taskID, relation, targetKind, targetID string) (TaskView, error) {
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	relation = strings.ToLower(strings.TrimSpace(relation))
	if relation != "part_of" && relation != "came_from" {
		return TaskView{}, errTaskBad(`relation must be "part_of" or "came_from"`)
	}
	targetKind = strings.ToLower(strings.TrimSpace(targetKind))
	if targetKind != "task" && targetKind != "card" && targetKind != "message" {
		return TaskView{}, errTaskBad(`targetKind must be "task", "card", or "message"`)
	}
	targetID = strings.TrimSpace(targetID)
	if !isValidUUID(targetID) {
		return TaskView{}, ErrTaskNotFound
	}
	if targetKind == "task" && targetID == taskID {
		return TaskView{}, errTaskBad("a task cannot link to itself")
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	canEdit, err := canEditTaskLinksTx(ctx, tx, t, actor)
	if err != nil {
		return TaskView{}, err
	}
	if !canEdit {
		return TaskView{}, errTaskForbid("only whoever made or works on this task can add links")
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutLinkAdd, 0, ""); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}
	var linkCount int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_links WHERE task_id = $1`, t.id).Scan(&linkCount); err != nil {
		return TaskView{}, err
	}
	if linkCount >= TaskMaxLinksPerTask {
		return TaskView{}, fmt.Errorf("%w: this task already has %d links (limit %d)", ErrTaskRateLimit, linkCount, TaskMaxLinksPerTask)
	}

	// Look up target's real room_id and enforce caller read access on target room
	// so private rooms can never be probed through link creation.
	var targetRoomID string
	switch targetKind {
	case "task":
		err = tx.QueryRow(ctx, `SELECT room_id::text FROM tasks WHERE id = $1 AND deleted_at IS NULL`, targetID).Scan(&targetRoomID)
	case "card":
		err = tx.QueryRow(ctx, `SELECT room_id::text FROM cards WHERE id = $1`, targetID).Scan(&targetRoomID)
	case "message":
		err = tx.QueryRow(ctx, `SELECT room_id::text FROM messages WHERE id = $1 AND room_id IS NOT NULL`, targetID).Scan(&targetRoomID)
	}
	if errors.Is(err, pgx.ErrNoRows) || targetRoomID == "" {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, targetAllowed, err := actorCanAccessRoomTx(ctx, tx, actor, targetRoomID); err != nil || !targetAllowed {
		return TaskView{}, ErrTaskNotFound
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO task_links (task_id, relation, target_kind, target_id, target_room_id, created_by_kind, created_by_id, created_by_name)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (task_id, relation, target_kind, target_id) DO NOTHING`,
		t.id, relation, targetKind, targetID, targetRoomID, actor.Kind, actor.ID, actor.Name)
	if err != nil {
		return TaskView{}, err
	}
	if tag.RowsAffected() == 0 {
		return TaskView{}, errTaskConf("that link is already on this task")
	}

	now := time.Now()
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks SET rev = rev + 1, updated_at = $2, last_used_at = $2
		WHERE id = $1
		RETURNING `+taskSelectCols, t.id, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "link_added", "", map[string]any{
		"relation":     relation,
		"targetKind":   targetKind,
		"targetId":     targetID,
		"targetRoomId": targetRoomID,
		"rev":          t.rev,
	}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// RemoveTaskLink removes a link from taskID. Creator or builders only, and the
// caller must be able to read the link's target room.
func (s *Store) RemoveTaskLink(ctx context.Context, actor TaskActor, taskID, linkID string) (TaskView, error) {
	if !isValidUUID(taskID) || !isValidUUID(linkID) {
		return TaskView{}, ErrTaskNotFound
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}
	canEdit, err := canEditTaskLinksTx(ctx, tx, t, actor)
	if err != nil {
		return TaskView{}, err
	}
	if !canEdit {
		return TaskView{}, errTaskForbid("only whoever made or works on this task can remove links")
	}

	var relation, targetKind, targetID, targetRoomID, createdByKind string
	err = tx.QueryRow(ctx, `
		SELECT relation, target_kind, target_id::text, target_room_id::text, created_by_kind
		FROM task_links
		WHERE id = $1 AND task_id = $2`, linkID, t.id).Scan(&relation, &targetKind, &targetID, &targetRoomID, &createdByKind)
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if err := guardPersonDecisionTx(ctx, tx, t, actor, taskMutLinkRemove, 0, createdByKind); err != nil {
		return TaskView{}, err
	}
	if err := s.checkTaskMutationRateLimitTx(ctx, tx, actor); err != nil {
		return TaskView{}, err
	}
	if targetRoomID != t.roomID {
		if _, targetAllowed, err := actorCanAccessRoomTx(ctx, tx, actor, targetRoomID); err != nil || !targetAllowed {
			return TaskView{}, ErrTaskNotFound
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM task_links WHERE id = $1 AND task_id = $2`, linkID, t.id); err != nil {
		return TaskView{}, err
	}
	now := time.Now()
	t, err = scanRawTask(tx.QueryRow(ctx, `
		UPDATE tasks SET rev = rev + 1, updated_at = $2, last_used_at = $2
		WHERE id = $1
		RETURNING `+taskSelectCols, t.id, now))
	if err != nil {
		return TaskView{}, err
	}
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "link_removed", "", map[string]any{
		"relation":     relation,
		"targetKind":   targetKind,
		"targetId":     targetID,
		"targetRoomId": targetRoomID,
		"rev":          t.rev,
	}); err != nil {
		return TaskView{}, err
	}
	v, err := buildTaskView(ctx, tx, t, &actor, now)
	if err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return v, nil
}

// DeleteTask permanently scrubs all text and child records of a task and marks
// it deleted. People only: allowed for the task's creator, a server owner/admin,
// or a room moderator.
func (s *Store) DeleteTask(ctx context.Context, actor TaskActor, taskID string) (TaskView, error) {
	if actor.Kind != "user" || !isValidUUID(actor.ID) {
		return TaskView{}, errTaskForbid("only a signed-in person can remove a task")
	}
	if !isValidUUID(taskID) {
		return TaskView{}, ErrTaskNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TaskView{}, err
	}
	defer tx.Rollback(ctx)

	t, err := scanRawTask(tx.QueryRow(ctx, `SELECT `+taskSelectCols+` FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskView{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskView{}, err
	}
	if _, allowed, err := actorCanAccessRoomTx(ctx, tx, actor, t.roomID); err != nil || !allowed {
		return TaskView{}, ErrTaskNotFound
	}
	if err := checkPersonaTaskWriteTx(ctx, tx, actor, t.roomID); err != nil {
		return TaskView{}, err
	}

	canDelete := t.createdByKind == "user" && t.createdByID == actor.ID
	if !canDelete {
		var isAdmin bool
		_ = tx.QueryRow(ctx, `
			SELECT
				EXISTS (SELECT 1 FROM servers WHERE id = $1 AND owner_user_id = $2)
				OR EXISTS (SELECT 1 FROM server_members WHERE server_id = $1 AND user_id = $2 AND role IN ('owner','admin'))
				OR EXISTS (SELECT 1 FROM room_members WHERE room_id = $3 AND user_id = $2 AND role = 'moderator')`,
			t.serverID, actor.ID, t.roomID).Scan(&isAdmin)
		canDelete = isAdmin
	}
	if !canDelete {
		return TaskView{}, errTaskForbid("only whoever made this task or a room admin can remove it")
	}

	now := time.Now()
	if _, err := tx.Exec(ctx, `DELETE FROM task_handin_answers WHERE handin_id IN (SELECT id FROM task_handins WHERE task_id = $1)`, t.id); err != nil {
		return TaskView{}, err
	}
	for _, stmt := range []string{
		`DELETE FROM task_handins WHERE task_id = $1`,
		`DELETE FROM task_checks WHERE task_id = $1`,
		`DELETE FROM task_goal_criteria WHERE task_id = $1`,
		`DELETE FROM task_goal_versions WHERE task_id = $1`,
		`DELETE FROM task_events WHERE task_id = $1`,
		`DELETE FROM task_links WHERE task_id = $1`,
		`DELETE FROM task_builders WHERE task_id = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, t.id); err != nil {
			return TaskView{}, err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_wakes
		SET notified_at = $2, wake_status = 'cancelled'
		WHERE task_id = $1 AND notified_at IS NULL`, t.id, now); err != nil {
		return TaskView{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE notifications
		SET read_at = $2
		WHERE task_id = $1 AND read_at IS NULL`, t.id, now); err != nil {
		return TaskView{}, err
	}
	var newRev int
	if err := tx.QueryRow(ctx, `
		UPDATE tasks
		SET title = '', source_message_id = NULL,
		    face_attachment_id = NULL, face_line = '',
		    stuck_reason = '', stuck_by_kind = NULL,
		    promised_by_kind = NULL, promised_by_id = NULL, promised_by_name = '', promised_text = '', promised_at = NULL,
		    asked_kind = NULL, asked_id = NULL, asked_name = '',
		    created_reason = '',
		    goal_version = 0, handin_version = 0,
		    deleted_at = $2, deleted_by_user_id = $3,
		    rev = rev + 1, updated_at = $2
		WHERE id = $1
		RETURNING rev`, t.id, now, actor.ID).Scan(&newRev); err != nil {
		return TaskView{}, err
	}
	// Keep one clean history line ("<Name> removed this task" + timestamp) with zero old text.
	if err := s.recordTaskEventTx(ctx, tx, t.id, actor, "removed", "", map[string]any{}); err != nil {
		return TaskView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TaskView{}, err
	}
	return TaskView{
		ID:       t.id,
		ServerID: t.serverID,
		RoomID:   t.roomID,
		Rev:      newRev,
		Kind:     "task",
		Deleted:  true,
	}, nil
}

func flattenTaskSourceText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func titleCopiedFromMessage(title, msgBody string) bool {
	flatTitle := flattenTaskSourceText(title)
	flatBody := flattenTaskSourceText(msgBody)
	if flatTitle == "" || flatBody == "" {
		return false
	}
	if flatTitle == flatBody {
		return true
	}
	trimmed := strings.TrimSpace(strings.TrimSuffix(flatTitle, "..."))
	if trimmed != "" && strings.HasPrefix(flatBody, trimmed) {
		return true
	}
	return false
}

// scrubTasksForDeletedMessageTx runs inside DeleteRoomMessageByUser's
// transaction so any task whose title was copied from the deleted message
// immediately loses that text and drops the source message pointer.
func scrubTasksForDeletedMessageTx(ctx context.Context, tx pgx.Tx, roomID, messageID, prevBody string) ([]TaskView, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+taskSelectCols+`
		FROM tasks
		WHERE room_id = $1 AND source_message_id = $2 AND deleted_at IS NULL
		FOR UPDATE`, roomID, messageID)
	if err != nil {
		return nil, err
	}
	var matched []rawTask
	for rows.Next() {
		t, serr := scanRawTask(rows)
		if serr != nil {
			rows.Close()
			return nil, serr
		}
		matched = append(matched, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, nil
	}
	now := time.Now()
	var updated []TaskView
	for _, t := range matched {
		nextTitle := t.title
		if titleCopiedFromMessage(t.title, prevBody) {
			nextTitle = "Task from a deleted message"
		}
		nt, uerr := scanRawTask(tx.QueryRow(ctx, `
			UPDATE tasks
			SET title = $2, source_message_id = NULL, rev = rev + 1, updated_at = $3
			WHERE id = $1
			RETURNING `+taskSelectCols, t.id, nextTitle, now))
		if uerr != nil {
			return nil, uerr
		}
		v, berr := buildTaskView(ctx, tx, nt, nil, now)
		if berr != nil {
			return nil, berr
		}
		updated = append(updated, v)
	}
	return updated, nil
}

// RoomMemberHumanUserIDs returns the user IDs of human server members who
// currently have read access to roomID (all server members for public rooms,
// only explicit room_members who are also server members for private rooms).
// Fails closed (returns nil) on error so removed or unauthorized members never
// receive out-of-room task.changed frames.
func (s *Store) RoomMemberHumanUserIDs(ctx context.Context, roomID string) []string {
	if !isValidUUID(roomID) {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sm.user_id::text
		FROM rooms r
		JOIN server_members sm ON sm.server_id = r.server_id
		WHERE r.id = $1::uuid
		  AND (r.visibility = 'public'
		       OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.user_id = sm.user_id))`,
		roomID,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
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
