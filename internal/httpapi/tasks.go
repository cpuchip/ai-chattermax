package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// TaskBroadcaster pushes room-scoped task updates and committed wake notices.
type TaskBroadcaster interface {
	BroadcastTaskChanged(roomID string, task store.TaskView, extraHumanUserIDs []string)
	BroadcastRoomMessage(roomID string, msg store.Message, addressed []string)
	SendNotification(userID string, n store.Notification)
}

// SetTaskBroadcaster attaches the live gateway hub for task events.
func (a *API) SetTaskBroadcaster(b TaskBroadcaster) {
	a.taskBroadcaster = b
}

func (a *API) humanTaskActorForMutation(w http.ResponseWriter, r *http.Request) (store.TaskActor, bool) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.TaskActor{}, false
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.ID == "" {
		writeErr(w, http.StatusUnauthorized, "sign in first")
		return store.TaskActor{}, false
	}
	return store.UserTaskActor(u), true
}

func (a *API) humanCookieForTaskCheck(w http.ResponseWriter, r *http.Request) (store.TaskActor, bool) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.TaskActor{}, false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusForbidden, "use /api/persona/tasks/{id}/check for agent keys; only a signed-in person can check human-only criteria")
		return store.TaskActor{}, false
	}
	if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
		return store.UserTaskActor(u), true
	}
	if a.cardUserResolver != nil {
		if u, ok := a.cardUserResolver(r); ok && u.ID != "" {
			return store.UserTaskActor(u), true
		}
	}
	writeErr(w, http.StatusUnauthorized, "sign in to check a task")
	return store.TaskActor{}, false
}

func plainTaskErr(err error, sentinel error) string {
	msg := err.Error()
	prefix := sentinel.Error() + ": "
	return strings.TrimPrefix(msg, prefix)
}

func writeTaskErr(w http.ResponseWriter, err error, staleTask *store.TaskView) {
	switch {
	case store.IsAgentWriteRefusal(err):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrTaskNotFound):
		writeErr(w, http.StatusNotFound, "task not found")
	case errors.Is(err, store.ErrTaskHumanOnly):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrTaskForbidden):
		writeErr(w, http.StatusForbidden, plainTaskErr(err, store.ErrTaskForbidden))
	case errors.Is(err, store.ErrTaskStale):
		w.Header().Set("Cache-Control", "no-store")
		body := map[string]any{"error": err.Error()}
		if staleTask != nil {
			body["task"] = *staleTask
		}
		writeJSON(w, http.StatusConflict, body)
	case errors.Is(err, store.ErrTaskConflict):
		writeErr(w, http.StatusConflict, plainTaskErr(err, store.ErrTaskConflict))
	case errors.Is(err, store.ErrTaskRateLimit):
		writeErr(w, http.StatusTooManyRequests, plainTaskErr(err, store.ErrTaskRateLimit))
	case errors.Is(err, store.ErrTaskBadInput):
		writeErr(w, http.StatusBadRequest, plainTaskErr(err, store.ErrTaskBadInput))
	default:
		writeErr(w, http.StatusInternalServerError, "could not update task")
	}
}

func (a *API) broadcastTask(ctx context.Context, task store.TaskView) {
	if a.taskBroadcaster != nil {
		extraUsers := a.store.RoomMemberHumanUserIDs(ctx, task.RoomID)
		a.taskBroadcaster.BroadcastTaskChanged(task.RoomID, task, extraUsers)
	}
}

func parseLimitParam(r *http.Request) int {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	return limit
}

// --- Human routes ---

func (a *API) listRoomTasks(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	tasks, err := a.store.ListTasks(r.Context(), store.UserTaskActor(u), r.PathValue("id"), parseLimitParam(r))
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (a *API) getTask(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	task, err := a.store.GetTask(r.Context(), store.UserTaskActor(u), r.PathValue("id"))
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

type taskCreateBody struct {
	RoomID           string               `json:"roomId"`
	Title            string               `json:"title"`
	Reason           string               `json:"reason"`
	SourceMessageID  string               `json:"sourceMessageId"`
	FaceAttachmentID string               `json:"faceAttachmentId"`
	FaceLine         string               `json:"faceLine"`
	Asked            *store.TaskActorRef  `json:"asked"`
	Goal             *store.TaskGoalInput `json:"goal"`
}

func (a *API) handleCreateTask(w http.ResponseWriter, r *http.Request, actor store.TaskActor, roomOverride string) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	var in taskCreateBody
	if !decode(w, r, &in) {
		return
	}
	roomID := roomOverride
	if roomID == "" {
		roomID = in.RoomID
	}
	var createdTask store.TaskView
	var notifs []store.CreatedNotification
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   actor.Kind,
		ActorID:     actor.ID,
		OpKind:      "task.create",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("task.create", roomID, in),
	}, func(txCtx context.Context) (int, []string, error) {
		task, n, err := a.store.CreateTaskWithNotification(txCtx, actor, store.CreateTaskInput{
			RoomID:           roomID,
			Title:            in.Title,
			Reason:           in.Reason,
			SourceMessageID:  in.SourceMessageID,
			FaceAttachmentID: in.FaceAttachmentID,
			FaceLine:         in.FaceLine,
			Asked:            in.Asked,
			Goal:             in.Goal,
		})
		if err != nil {
			return 0, nil, err
		}
		createdTask = task
		notifs = n
		return http.StatusCreated, []string{task.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeTaskErr(w, err, nil)
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		fresh, gerr := a.store.GetTask(r.Context(), actor, res.ResourceIDs[0])
		if gerr != nil {
			writeTaskErr(w, gerr, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	a.broadcastTask(r.Context(), createdTask)
	if a.taskBroadcaster != nil {
		for _, cn := range notifs {
			a.taskBroadcaster.SendNotification(cn.UserID, cn.Notification)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.StatusCode, createdTask)
}

func (a *API) deleteTask(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	removed, err := a.store.DeleteTask(r.Context(), actor, r.PathValue("id"))
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), removed)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, removed)
}

func (a *API) createRoomTask(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleCreateTask(w, r, actor, r.PathValue("id"))
}

func (a *API) handleUpdateTaskFace(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	var in struct {
		AttachmentID string `json:"attachmentId"`
		Line         string `json:"line"`
	}
	if !decode(w, r, &in) {
		return
	}
	task, err := a.store.UpdateTaskFace(r.Context(), actor, r.PathValue("id"), in.AttachmentID, in.Line)
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) updateTaskFace(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleUpdateTaskFace(w, r, actor)
}

func (a *API) handleSetTaskGoal(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	var in store.TaskGoalInput
	if !decode(w, r, &in) {
		return
	}
	task, err := a.store.SetTaskGoal(r.Context(), actor, r.PathValue("id"), in)
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) setTaskGoal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleSetTaskGoal(w, r, actor)
}

func (a *API) handleRedactTaskGoal(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	var in struct {
		GoalVersion int    `json:"goalVersion"`
		Reason      string `json:"reason"`
	}
	if !decode(w, r, &in) {
		return
	}
	task, err := a.store.RedactTaskGoal(r.Context(), actor, r.PathValue("id"), in.GoalVersion, in.Reason)
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) redactTaskGoal(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleRedactTaskGoal(w, r, actor)
}

func (a *API) handlePromiseTask(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	var in struct {
		Text string `json:"text"`
	}
	if !decode(w, r, &in) {
		return
	}
	task, err := a.store.PromiseTask(r.Context(), actor, r.PathValue("id"), in.Text)
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) promiseTask(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handlePromiseTask(w, r, actor)
}

func (a *API) handleReleaseTaskPromise(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	if reason == "" && r.Body != nil && r.ContentLength != 0 {
		var in struct {
			Reason string `json:"reason"`
		}
		if !decode(w, r, &in) {
			return
		}
		reason = in.Reason
	}
	task, err := a.store.ReleaseTaskPromise(r.Context(), actor, r.PathValue("id"), reason)
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) releaseTaskPromise(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleReleaseTaskPromise(w, r, actor)
}

func (a *API) handleSetTaskStuck(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	var in struct {
		Stuck  bool   `json:"stuck"`
		Reason string `json:"reason"`
	}
	if !decode(w, r, &in) {
		return
	}
	task, err := a.store.SetTaskStuck(r.Context(), actor, r.PathValue("id"), in.Stuck, in.Reason)
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) setTaskStuck(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleSetTaskStuck(w, r, actor)
}

func (a *API) handleSubmitTaskHandin(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	var in store.TaskHandinInput
	if !decode(w, r, &in) {
		return
	}
	taskID := r.PathValue("id")
	var updated store.TaskView
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   actor.Kind,
		ActorID:     actor.ID,
		OpKind:      "task.handin",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("task.handin", taskID, in),
	}, func(txCtx context.Context) (int, []string, error) {
		task, err := a.store.SubmitTaskHandin(txCtx, actor, taskID, in)
		if err != nil {
			return 0, nil, err
		}
		updated = task
		return http.StatusOK, []string{task.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeTaskErr(w, err, nil)
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		fresh, gerr := a.store.GetTask(r.Context(), actor, res.ResourceIDs[0])
		if gerr != nil {
			writeTaskErr(w, gerr, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	a.broadcastTask(r.Context(), updated)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.StatusCode, updated)
}

func (a *API) submitTaskHandin(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleSubmitTaskHandin(w, r, actor)
}

func (a *API) handleCheckTask(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	var in store.TaskCheckInput
	if !decode(w, r, &in) {
		return
	}
	taskID := r.PathValue("id")
	var updated store.TaskView
	var staleTask *store.TaskView
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   actor.Kind,
		ActorID:     actor.ID,
		OpKind:      "task.check",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("task.check", taskID, in),
	}, func(txCtx context.Context) (int, []string, error) {
		task, err := a.store.CheckTask(txCtx, actor, taskID, in)
		if err != nil {
			if errors.Is(err, store.ErrTaskStale) {
				tv := task
				staleTask = &tv
			}
			return 0, nil, err
		}
		updated = task
		return http.StatusOK, []string{task.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeTaskErr(w, err, staleTask)
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		fresh, gerr := a.store.GetTask(r.Context(), actor, res.ResourceIDs[0])
		if gerr != nil {
			writeTaskErr(w, gerr, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	a.broadcastTask(r.Context(), updated)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.StatusCode, updated)
}

// CheckTaskHandler handles POST /api/tasks/{id}/check (cookie session only).
func (a *API) CheckTaskHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanCookieForTaskCheck(w, r)
	if !ok {
		return
	}
	a.handleCheckTask(w, r, actor)
}

func (a *API) handleAddTaskLink(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	var in struct {
		Relation   string `json:"relation"`
		TargetKind string `json:"targetKind"`
		TargetID   string `json:"targetId"`
	}
	if !decode(w, r, &in) {
		return
	}
	taskID := r.PathValue("id")
	var updated store.TaskView
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   actor.Kind,
		ActorID:     actor.ID,
		OpKind:      "task.link",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("task.link", taskID, in),
	}, func(txCtx context.Context) (int, []string, error) {
		task, err := a.store.AddTaskLink(txCtx, actor, taskID, in.Relation, in.TargetKind, in.TargetID)
		if err != nil {
			return 0, nil, err
		}
		updated = task
		return http.StatusOK, []string{task.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
		writeTaskErr(w, err, nil)
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		fresh, gerr := a.store.GetTask(r.Context(), actor, res.ResourceIDs[0])
		if gerr != nil {
			writeTaskErr(w, gerr, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	a.broadcastTask(r.Context(), updated)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.StatusCode, updated)
}

func (a *API) addTaskLink(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleAddTaskLink(w, r, actor)
}

func (a *API) handleRemoveTaskLink(w http.ResponseWriter, r *http.Request, actor store.TaskActor) {
	task, err := a.store.RemoveTaskLink(r.Context(), actor, r.PathValue("id"), r.PathValue("linkId"))
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	a.broadcastTask(r.Context(), task)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) removeTaskLink(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.humanTaskActorForMutation(w, r)
	if !ok {
		return
	}
	a.handleRemoveTaskLink(w, r, actor)
}

// --- Persona routes (Authorization: Bearer <key> only) ---

func (a *API) PersonaListTasksHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	roomID := strings.TrimSpace(r.URL.Query().Get("roomId"))
	tasks, err := a.store.ListTasks(r.Context(), store.PersonaTaskActor(p), roomID, parseLimitParam(r))
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (a *API) PersonaGetTaskHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	task, err := a.store.GetTask(r.Context(), store.PersonaTaskActor(p), r.PathValue("id"))
	if err != nil {
		writeTaskErr(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, task)
}

func (a *API) PersonaCreateTaskHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleCreateTask(w, r, store.PersonaTaskActor(p), "")
}

func (a *API) PersonaUpdateTaskFaceHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleUpdateTaskFace(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaSetTaskGoalHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleSetTaskGoal(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaRedactTaskGoalHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleRedactTaskGoal(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaPromiseTaskHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handlePromiseTask(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaReleaseTaskPromiseHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleReleaseTaskPromise(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaSetTaskStuckHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleSetTaskStuck(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaSubmitTaskHandinHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleSubmitTaskHandin(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaCheckTaskHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleCheckTask(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaAddTaskLinkHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleAddTaskLink(w, r, store.PersonaTaskActor(p))
}

func (a *API) PersonaRemoveTaskLinkHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	a.handleRemoveTaskLink(w, r, store.PersonaTaskActor(p))
}

// BroadcastTaskWakes emits server-authored wake messages and task.changed
// frames after RunTaskWakePass commits.
func (a *API) BroadcastTaskWakes(ctx context.Context, results []store.TaskWakeResult) {
	if a.taskBroadcaster == nil || len(results) == 0 {
		return
	}
	for _, res := range results {
		if res.WakeMessage != nil {
			a.taskBroadcaster.BroadcastRoomMessage(res.RoomID, *res.WakeMessage, res.WakeMessage.Addressed)
		}
		extraUsers := a.store.RoomMemberHumanUserIDs(ctx, res.RoomID)
		a.taskBroadcaster.BroadcastTaskChanged(res.RoomID, res.Task, extraUsers)
	}
}
