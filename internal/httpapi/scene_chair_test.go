package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestSceneChairPrivacyAndAccessMatrix(t *testing.T) {
	env, cleanup := setupSceneEnv(t)
	defer cleanup()
	ctx := context.Background()
	st, srv, tokens, room := env.st, env.srv, env.tokens, env.room
	alice, bob, helper, helperKey := env.alice, env.bob, env.helper, env.helperKey

	// Scene with zero chairs first — proves what waits for you is reachable even without a chair.
	noChairScene := store.SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []store.SceneLayer{{Name: "room-base", File: "", Z: 1}},
		Places: []store.ScenePlace{
			{Name: "table-ideas", Kind: "table", X: 218, Y: 195, W: 228, H: 310, Z: 10, Label: "Ideas", Open: boolPtr(true)},
		},
	}
	r := doSceneHTTP(t, srv, "PUT", "/api/rooms/"+room.ID+"/scene", tokens["alice"], "", srv.URL, noChairScene)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("PUT no-chair scene: %d", r.StatusCode)
	}

	// Add a 4th user ("Erin") who starts in the room and is later removed.
	suf := fmt.Sprintf("%d", time.Now().UnixNano())
	erin, err := st.UpsertUserBySubject(ctx, "sc-erin-"+suf, "Erin", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, env.sv.ID, erin.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, room.ID, erin.ID, "member"); err != nil {
		t.Fatal(err)
	}
	erinTok, err := st.CreateSession(ctx, erin.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Second room on the same server to verify room isolation (other-room cards never leak here).
	otherRoom, err := st.CreateRoom(ctx, env.sv.ID, "sc-other-"+suf, "Other", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, otherRoom.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, helper.ID, otherRoom.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	// 1. Question waiting ONLY on Alice in this room.
	aliceCard, _, err := st.CreateCard(ctx, helper, store.CreateCardInput{
		RoomID:       room.ID,
		Title:        "Approve rudder angle?",
		Choices:      []string{"Approve", "Hold"},
		WaitingOnIDs: []string{alice.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Question waiting ONLY on Alice in otherRoom (must never appear in room's chair board).
	if _, _, err := st.CreateCard(ctx, helper, store.CreateCardInput{
		RoomID:       otherRoom.ID,
		Title:        "Other room secret question?",
		Choices:      []string{"Yes", "No"},
		WaitingOnIDs: []string{alice.ID},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Task in this room waiting ONLY on Bob (Bob sets goal, Alice promises & hands in -> waits on non-builder Bob).
	checkTask, err := st.CreateTask(ctx, store.UserTaskActor(bob), store.CreateTaskInput{
		RoomID: room.ID,
		Title:  "Check hull seam",
	})
	if err != nil {
		t.Fatal(err)
	}
	checkTask, err = st.SetTaskGoal(ctx, store.UserTaskActor(bob), checkTask.ID, store.TaskGoalInput{
		Outcome: "Seam holds pressure",
		Criteria: []store.TaskCriterionInput{
			{Name: "Visual inspection", Text: "Person inspects seam", PersonDecides: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkTask, err = st.PromiseTask(ctx, store.UserTaskActor(alice), checkTask.ID, "I will seal it")
	if err != nil {
		t.Fatal(err)
	}
	checkTask, err = st.SubmitTaskHandin(ctx, store.UserTaskActor(alice), checkTask.ID, store.TaskHandinInput{
		Summary: "Sealed and cured",
		Answers: []store.TaskHandinAnswerInput{
			{Criterion: "Visual inspection", Answer: "Inspected dry seam", Evidence: "24h cure complete"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 4. Stuck task in this room (visible in channel situation).
	stuckTask, err := st.CreateTask(ctx, store.UserTaskActor(bob), store.CreateTaskInput{
		RoomID: room.ID,
		Title:  "Paint mast",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetTaskStuck(ctx, store.UserTaskActor(bob), stuckTask.ID, true, "Waiting on primer"); err != nil {
		t.Fatal(err)
	}

	// --- Access matrix ---
	chairPath := "/api/rooms/" + room.ID + "/scene/chair"

	// Signed-out -> 401.
	r = doSceneHTTP(t, srv, "GET", chairPath, "", "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed-out GET chair: want 401, got %d", r.StatusCode)
	}

	// Agent via Bearer -> 403 (agents never see what waits at a person's chair).
	r = doSceneHTTP(t, srv, "GET", chairPath, "", helperKey, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("agent Bearer GET chair: want 403, got %d", r.StatusCode)
	}

	// Agent via ?key= -> 403.
	r = doSceneHTTP(t, srv, "GET", chairPath+"?key="+helperKey, "", "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("agent ?key= GET chair: want 403, got %d", r.StatusCode)
	}

	// Stranger (Cora) -> 404.
	r = doSceneHTTP(t, srv, "GET", chairPath, tokens["cora"], "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("stranger GET chair: want 404, got %d", r.StatusCode)
	}

	// Erin starts with access (200), then loses room access -> 404 immediately.
	r = doSceneHTTP(t, srv, "GET", chairPath, erinTok, "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("erin member GET chair: want 200, got %d", r.StatusCode)
	}
	if _, err := env.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1::uuid AND user_id = $2::uuid`, room.ID, erin.ID); err != nil {
		t.Fatal(err)
	}
	r = doSceneHTTP(t, srv, "GET", chairPath, erinTok, "", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("removed erin GET chair: want 404, got %d", r.StatusCode)
	}

	// --- Rule 9 privacy: Alice vs Bob ---
	var aliceBoard store.OpenBoard
	r = doSceneHTTP(t, srv, "GET", chairPath, tokens["alice"], "", "", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("alice GET chair: want 200, got %d", r.StatusCode)
	}
	if cc := r.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("alice GET chair Cache-Control want no-store, got %q", cc)
	}
	if err := json.NewDecoder(r.Body).Decode(&aliceBoard); err != nil {
		r.Body.Close()
		t.Fatal(err)
	}
	r.Body.Close()

	// Alice sees ONLY her room card in WaitsForYou (not checkTask where Alice is builder, not otherRoom card).
	if len(aliceBoard.WaitsForYou) != 1 || aliceBoard.WaitsForYou[0].ID != aliceCard.ID {
		t.Fatalf("alice WaitsForYou want [%s], got %+v", aliceCard.ID, aliceBoard.WaitsForYou)
	}
	if aliceBoard.WaitingCount != 1 {
		t.Fatalf("alice WaitingCount want 1, got %d", aliceBoard.WaitingCount)
	}
	if len(aliceBoard.Stuck) != 1 || aliceBoard.Stuck[0].ID != stuckTask.ID {
		t.Fatalf("alice Stuck want [%s], got %+v", stuckTask.ID, aliceBoard.Stuck)
	}
	// Check that otherRoom card never leaked into any section.
	for _, list := range [][]store.OpenItem{aliceBoard.WaitsForYou, aliceBoard.Stuck, aliceBoard.Working, aliceBoard.FinishedWeek} {
		for _, it := range list {
			if it.RoomID != room.ID {
				t.Fatalf("cross-room leak in chair board: got room %s, want %s (%+v)", it.RoomID, room.ID, it)
			}
		}
	}

	// Bob sees ONLY checkTask in WaitsForYou, NEVER Alice's card in WaitsForYou (Alice's card stays visible in Working).
	var bobBoard store.OpenBoard
	r = doSceneHTTP(t, srv, "GET", chairPath, tokens["bob"], "", "", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("bob GET chair: want 200, got %d", r.StatusCode)
	}
	if err := json.NewDecoder(r.Body).Decode(&bobBoard); err != nil {
		r.Body.Close()
		t.Fatal(err)
	}
	r.Body.Close()
	if len(bobBoard.WaitsForYou) != 1 || bobBoard.WaitsForYou[0].ID != checkTask.ID {
		t.Fatalf("bob WaitsForYou want [%s], got %+v", checkTask.ID, bobBoard.WaitsForYou)
	}
	if bobBoard.WaitingCount != 1 {
		t.Fatalf("bob WaitingCount want 1, got %d", bobBoard.WaitingCount)
	}
	foundAliceCardInWorking := false
	for _, it := range bobBoard.Working {
		if it.ID == aliceCard.ID {
			foundAliceCardInWorking = true
		}
	}
	if !foundAliceCardInWorking {
		t.Fatalf("bob should still see Alice's open card in channel Working, got %+v", bobBoard.Working)
	}

	// --- Rule 9 check on shared scene snapshot: neither Bob nor Helper receives any waiting count ---
	for _, caller := range []struct {
		name string
		tok  string
		key  string
	}{
		{"bob", tokens["bob"], ""},
		{"helper", "", helperKey},
	} {
		r = doSceneHTTP(t, srv, "GET", "/api/rooms/"+room.ID+"/scene", caller.tok, caller.key, "", nil)
		rawBytes, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("%s GET scene: %d", caller.name, r.StatusCode)
		}
		raw := string(rawBytes)
		for _, forbidden := range []string{"waitsForYou", "waitingCount", "Approve rudder angle"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("GET /scene leaked %q to %s: %s", forbidden, caller.name, raw)
			}
		}
	}
}
