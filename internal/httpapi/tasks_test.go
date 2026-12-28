package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	static "github.com/cpuchip/ai-chattermax"
	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestTasksHTTPFlowPrivacyAndConflict(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st := store.New(pool)
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	alice, err := st.UpsertUserBySubject(ctx, "htask-a-"+tag, "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.UpsertUserBySubject(ctx, "htask-c-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "htask-sv-"+tag, "HTTP Tasks", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, cora.ID, "member"); err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "ops-"+tag, "ops", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	pBuilder, err := st.CreatePersona(ctx, sv.ID, alice.ID, "builder-"+tag, "Builder", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	pChecker, err := st.CreatePersona(ctx, sv.ID, alice.ID, "checker-"+tag, "Checker", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, pBuilder.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, pChecker.ID, room.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	keyBuilder, err := st.MintPersonaKey(ctx, pBuilder.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}
	keyChecker, err := st.MintPersonaKey(ctx, pChecker.ID, "k2")
	if err != nil {
		t.Fatal(err)
	}

	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	coraTok, err := st.CreateSession(ctx, cora.ID)
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", nil)
	api.SetCardUserResolver(authSvc.UserFromRequest)

	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.HandleFunc("GET /api/persona/tasks", api.PersonaListTasksHandler)
	root.HandleFunc("GET /api/persona/tasks/{id}", api.PersonaGetTaskHandler)
	root.HandleFunc("POST /api/persona/tasks", api.PersonaCreateTaskHandler)
	root.HandleFunc("PATCH /api/persona/tasks/{id}/face", api.PersonaUpdateTaskFaceHandler)
	root.HandleFunc("PUT /api/persona/tasks/{id}/goal", api.PersonaSetTaskGoalHandler)
	root.HandleFunc("POST /api/persona/tasks/{id}/goal/redact", api.PersonaRedactTaskGoalHandler)
	root.HandleFunc("POST /api/persona/tasks/{id}/promise", api.PersonaPromiseTaskHandler)
	root.HandleFunc("DELETE /api/persona/tasks/{id}/promise", api.PersonaReleaseTaskPromiseHandler)
	root.HandleFunc("POST /api/persona/tasks/{id}/stuck", api.PersonaSetTaskStuckHandler)
	root.HandleFunc("POST /api/persona/tasks/{id}/handin", api.PersonaSubmitTaskHandinHandler)
	root.HandleFunc("POST /api/persona/tasks/{id}/check", api.PersonaCheckTaskHandler)
	root.HandleFunc("POST /api/tasks/{id}/check", api.CheckTaskHandler)
	root.Handle("/api/", authSvc.Required(protected))

	doReq := func(method, target, cookieTok string, headers map[string]string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, target, bytes.NewReader(raw))
		req.Host = "chat.example.test"
		req.Header.Set("Content-Type", "application/json")
		if cookieTok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: cookieTok})
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// 1. Human creates task with goal via POST /api/rooms/{id}/tasks.
	//    CSRF origin check enforced in google mode.
	badOrigin := doReq("POST", "https://chat.example.test/api/rooms/"+room.ID+"/tasks", aliceTok,
		map[string]string{"Origin": "https://evil.example"}, map[string]any{"title": "Nope"})
	if badOrigin.Code != http.StatusForbidden {
		t.Fatalf("bad origin: got %d want 403", badOrigin.Code)
	}

	rec := doReq("POST", "https://chat.example.test/api/rooms/"+room.ID+"/tasks", aliceTok,
		map[string]string{"Origin": "https://chat.example.test"},
		map[string]any{
			"title": "Pin notes on pictures",
			"goal": map[string]any{
				"outcome": "Users can pin notes on pictures.",
				"criteria": []map[string]any{
					{"name": "unit-tests", "text": "Go tests pass", "personDecides": false},
					{"name": "phone-feel", "text": "Feels good on a phone", "personDecides": true},
				},
			},
		})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task: %d %s", rec.Code, rec.Body.String())
	}
	var task store.TaskView
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	// 2. Non-member Cora gets 404 on GET /api/tasks/{id} and /api/rooms/{id}/tasks.
	if r := doReq("GET", "https://chat.example.test/api/tasks/"+task.ID, coraTok, nil, nil); r.Code != http.StatusNotFound {
		t.Fatalf("cora getTask: got %d want 404", r.Code)
	}
	if r := doReq("GET", "https://chat.example.test/api/rooms/"+room.ID+"/tasks", coraTok, nil, nil); r.Code != http.StatusNotFound {
		t.Fatalf("cora listRoomTasks: got %d want 404", r.Code)
	}

	// 3. Query-string ?key= is NEVER accepted on persona task routes.
	if r := doReq("GET", "https://chat.example.test/api/persona/tasks?key="+keyBuilder, "", nil, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("query key on persona task route: got %d want 401", r.Code)
	}

	// 4. Builder promises and hands in; missing criterion returns 400 naming it.
	rProm := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/promise", "",
		map[string]string{"Authorization": "Bearer " + keyBuilder}, map[string]any{"text": "Building slice 1"})
	if rProm.Code != http.StatusOK {
		t.Fatalf("builder promise: %d %s", rProm.Code, rProm.Body.String())
	}
	rBadHI := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/handin", "",
		map[string]string{"Authorization": "Bearer " + keyBuilder},
		map[string]any{"answers": []map[string]any{{"criterion": "unit-tests", "answer": "ok", "evidence": "ci"}}})
	if rBadHI.Code != http.StatusBadRequest || !strings.Contains(rBadHI.Body.String(), "phone-feel") {
		t.Fatalf("missing criterion HTTP: %d %s", rBadHI.Code, rBadHI.Body.String())
	}
	rGoodHI := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/handin", "",
		map[string]string{"Authorization": "Bearer " + keyBuilder},
		map[string]any{"answers": []map[string]any{
			{"criterion": "unit-tests", "answer": "ok", "evidence": "ci"},
			{"criterion": "phone-feel", "answer": "tried", "evidence": "shot.png"},
		}})
	if rGoodHI.Code != http.StatusOK {
		t.Fatalf("good handin: %d %s", rGoodHI.Code, rGoodHI.Body.String())
	}
	if err := json.Unmarshal(rGoodHI.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	// 5. Persona key trying human cookie check endpoint -> 403.
	rWrongEndpoint := doReq("POST", "https://chat.example.test/api/tasks/"+task.ID+"/check", "",
		map[string]string{"Authorization": "Bearer " + keyChecker, "Origin": "https://chat.example.test"},
		map[string]any{"goalVersion": 1, "handinVersion": 1, "rev": task.Rev, "verdict": "passed"})
	if rWrongEndpoint.Code != http.StatusForbidden {
		t.Fatalf("persona on cookie check route: got %d want 403", rWrongEndpoint.Code)
	}

	// 6. Stale rev -> 409 with current task JSON payload.
	rStale := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/check", "",
		map[string]string{"Authorization": "Bearer " + keyChecker},
		map[string]any{"goalVersion": 1, "handinVersion": 1, "rev": task.Rev - 1, "verdict": "passed", "criteria": []string{"unit-tests"}})
	if rStale.Code != http.StatusConflict {
		t.Fatalf("stale rev: got %d want 409", rStale.Code)
	}
	var staleBody struct {
		Error string         `json:"error"`
		Task  store.TaskView `json:"task"`
	}
	if err := json.Unmarshal(rStale.Body.Bytes(), &staleBody); err != nil || staleBody.Task.Rev != task.Rev {
		t.Fatalf("stale 409 must include current task: %s", rStale.Body.String())
	}

	// 7. Checker persona blocked on personDecides criterion (403), succeeds on unit-tests with sameOwner notice,
	//    then Alice finishes via cookie check -> state="finished" + passed wake queued for Builder!
	rTaste := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/check", "",
		map[string]string{"Authorization": "Bearer " + keyChecker},
		map[string]any{"goalVersion": 1, "handinVersion": 1, "rev": task.Rev, "verdict": "passed"})
	if rTaste.Code != http.StatusForbidden {
		t.Fatalf("persona on personDecides: got %d want 403 (%s)", rTaste.Code, rTaste.Body.String())
	}
	rTech := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/check", "",
		map[string]string{"Authorization": "Bearer " + keyChecker},
		map[string]any{"goalVersion": 1, "handinVersion": 1, "rev": task.Rev, "verdict": "passed", "criteria": []string{"unit-tests"}})
	if rTech.Code != http.StatusOK {
		t.Fatalf("checker unit-tests: %d %s", rTech.Code, rTech.Body.String())
	}
	if err := json.Unmarshal(rTech.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	rFin := doReq("POST", "https://chat.example.test/api/tasks/"+task.ID+"/check", aliceTok,
		map[string]string{"Origin": "https://chat.example.test"},
		map[string]any{"goalVersion": 1, "handinVersion": 1, "rev": task.Rev, "verdict": "passed", "criteria": []string{"phone-feel"}})
	if rFin.Code != http.StatusOK {
		t.Fatalf("alice finish: %d %s", rFin.Code, rFin.Body.String())
	}
	if err := json.Unmarshal(rFin.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task.State != "finished" {
		t.Fatalf("expected finished, got %s", task.State)
	}

	// 8. Verify Release 13's card list endpoint does NOT return tasks!
	rCards := doReq("GET", "https://chat.example.test/api/rooms/"+room.ID+"/cards", aliceTok, nil, nil)
	if rCards.Code != http.StatusOK {
		t.Fatalf("listRoomCards: %d %s", rCards.Code, rCards.Body.String())
	}
	var cardList struct {
		Cards []store.CardView `json:"cards"`
	}
	if err := json.Unmarshal(rCards.Body.Bytes(), &cardList); err != nil {
		t.Fatal(err)
	}
	if len(cardList.Cards) != 0 {
		t.Fatalf("tasks must NEVER appear in GET /api/rooms/{id}/cards, got %d", len(cardList.Cards))
	}

	// 9. Verify passed wake arrives for Builder once.
	wakes, err := st.RunTaskWakePass(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	foundPassedWake := false
	for _, w := range wakes {
		if w.Task.ID == task.ID && w.PersonaID == pBuilder.ID && w.WakeMessage != nil && strings.Contains(w.WakeMessage.Body, "Task passed") {
			foundPassedWake = true
		}
	}
	if !foundPassedWake {
		t.Fatalf("expected passed wake for Builder, got wakes=%+v", wakes)
	}

	// 10. Belongs-to links + Use bucket over HTTP: creator adds same-room link,
	//     and JSON exposes "use" without any count/timestamp/name.
	rTask2 := doReq("POST", "https://chat.example.test/api/rooms/"+room.ID+"/tasks", aliceTok,
		map[string]string{"Origin": "https://chat.example.test"},
		map[string]any{"title": "Parent epic task"})
	if rTask2.Code != http.StatusCreated {
		t.Fatalf("create parent task: %d %s", rTask2.Code, rTask2.Body.String())
	}
	var parent store.TaskView
	if err := json.Unmarshal(rTask2.Body.Bytes(), &parent); err != nil {
		t.Fatal(err)
	}
	root.HandleFunc("POST /api/persona/tasks/{id}/links", api.PersonaAddTaskLinkHandler)
	root.HandleFunc("DELETE /api/persona/tasks/{id}/links/{linkId}", api.PersonaRemoveTaskLinkHandler)
	rLink := doReq("POST", "https://chat.example.test/api/persona/tasks/"+task.ID+"/links", "",
		map[string]string{"Authorization": "Bearer " + keyBuilder},
		map[string]any{"relation": "part_of", "targetKind": "task", "targetId": parent.ID})
	if rLink.Code != http.StatusOK {
		t.Fatalf("persona add link: %d %s", rLink.Code, rLink.Body.String())
	}
	var linked store.TaskView
	if err := json.Unmarshal(rLink.Body.Bytes(), &linked); err != nil {
		t.Fatal(err)
	}
	if len(linked.Links) != 1 || linked.Links[0].TargetID != parent.ID || linked.Use != "used_today" {
		t.Fatalf("unexpected linked task: links=%+v use=%q", linked.Links, linked.Use)
	}
	rUnlink := doReq("DELETE", "https://chat.example.test/api/persona/tasks/"+task.ID+"/links/"+linked.Links[0].ID, "",
		map[string]string{"Authorization": "Bearer " + keyBuilder}, nil)
	if rUnlink.Code != http.StatusOK {
		t.Fatalf("persona remove link: %d %s", rUnlink.Code, rUnlink.Body.String())
	}
}
