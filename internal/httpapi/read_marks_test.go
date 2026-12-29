package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func setupReadMarkTestDB(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run room read marks tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(pool.Close)

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("lock: %v", err)
	}
	for _, f := range files {
		sqlBytes, rerr := os.ReadFile(f)
		if rerr != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, rerr)
		}
		if _, err := conn.Exec(ctx, string(sqlBytes)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()
	return store.New(pool), ctx
}

func TestRoomReadMarksEndToEnd(t *testing.T) {
	st, ctx := setupReadMarkTestDB(t)
	suf := strconv.FormatInt(time.Now().UnixNano(), 36)

	alice, err := st.UpsertUserBySubject(ctx, "rm-alice-"+suf, "Alice "+suf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, "rm-bob-"+suf, "Bob "+suf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	cora, err := st.UpsertUserBySubject(ctx, "rm-cora-"+suf, "Cora "+suf, "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, "rm-sv-"+suf, "Unread Server "+suf, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, cora.ID, "member"); err != nil {
		t.Fatal(err)
	}
	pubA, err := st.CreateRoom(ctx, sv.ID, "rm-pub-a-"+suf, "General", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	pubB, err := st.CreateRoom(ctx, sv.ID, "rm-pub-b-"+suf, "Updates", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := st.CreateRoom(ctx, sv.ID, "rm-priv-"+suf, "Secret", "private", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, alice.ID, "moderator"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRoomMember(ctx, priv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	persona, err := st.CreatePersona(ctx, sv.ID, alice.ID, "helper-"+suf, "Helper", "", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.GrantPersonaRoom(ctx, persona.ID, pubB.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	rawPersonaKey, err := st.MintPersonaKey(ctx, persona.ID, "k1")
	if err != nil {
		t.Fatal(err)
	}

	aliceTok, _ := st.CreateSession(ctx, alice.ID)
	bobTok, _ := st.CreateSession(ctx, bob.ID)
	coraTok, _ := st.CreateSession(ctx, cora.ID)

	// Seed 10 historical messages in pubA and pubB before any read mark exists.
	var pubBMessages []store.Message
	for i := 0; i < 10; i++ {
		if _, err := st.InsertRoomUserMessage(ctx, pubA.ID, bob.ID, fmt.Sprintf("old A %d", i)); err != nil {
			t.Fatal(err)
		}
		m, err := st.InsertRoomUserMessage(ctx, pubB.ID, bob.ID, fmt.Sprintf("old B %d", i))
		if err != nil {
			t.Fatal(err)
		}
		pubBMessages = append(pubBMessages, m)
	}

	hub := gateway.NewHub()
	hub.SetRoomAccessChecker(func(c context.Context, roomID string, who gateway.Participant) (bool, error) {
		if who.Kind == "human" {
			return st.UserCanAccessRoom(c, roomID, who.ID)
		}
		return st.PersonaCanAccessRoom(c, who.ID, roomID)
	})
	hub.SetRoomAccessFilter(st.FilterRoomAccessibleUserIDs)

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := New(st, "dev", dnd.New("", ""))
	api.SetAccessSyncer(hub)
	api.SetMessageActionBroadcaster(hub)

	regMux := http.NewServeMux()
	api.Register(regMux)
	root := authSvc.Required(regMux)

	doReq := func(method, path, tok string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		}
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	getUnreadMap := func(tok string) map[string]store.RoomUnread {
		rec := doReq("GET", "/api/servers/"+sv.ID+"/unread", tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /unread = %d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Rooms []store.RoomUnread `json:"rooms"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode unread: %v", err)
		}
		m := make(map[string]store.RoomUnread, len(out.Rooms))
		for _, r := range out.Rooms {
			m[r.RoomID] = r
		}
		return m
	}

	// 1. First time WITHOUT old browser mark: nobody starts with historical unread counts.
	uMap := getUnreadMap(aliceTok)
	if uMap[pubA.ID].HasMark || uMap[pubA.ID].UnreadCount != 0 {
		t.Fatalf("first time pubA expected hasMark=false unread=0, got %+v", uMap[pubA.ID])
	}
	if uMap[pubB.ID].HasMark || uMap[pubB.ID].UnreadCount != 0 {
		t.Fatalf("first time pubB expected hasMark=false unread=0, got %+v", uMap[pubB.ID])
	}

	// 2. First time WITH legacy browser mark on pubB (at index 6 -> 3 newer remain) and none on pubA (seeds to latest -> 0).
	initRec := doReq("POST", "/api/servers/"+sv.ID+"/read-marks/init", aliceTok, map[string]any{
		"legacyMarks": map[string]string{
			pubB.ID: pubBMessages[6].ID,
		},
	})
	if initRec.Code != http.StatusOK {
		t.Fatalf("POST /read-marks/init = %d body=%s", initRec.Code, initRec.Body.String())
	}
	uMap = getUnreadMap(aliceTok)
	if !uMap[pubA.ID].HasMark || uMap[pubA.ID].UnreadCount != 0 {
		t.Fatalf("after init without legacy mark pubA expected hasMark=true unread=0, got %+v", uMap[pubA.ID])
	}
	if !uMap[pubB.ID].HasMark || uMap[pubB.ID].UnreadCount != 3 || uMap[pubB.ID].LastReadNum != pubBMessages[6].Num {
		t.Fatalf("after init with legacy mark pubB expected unread=3 lastReadNum=%d, got %+v", pubBMessages[6].Num, uMap[pubB.ID])
	}
	// Calling init again with an older browser mark must NOT overwrite the existing server mark.
	_ = doReq("POST", "/api/servers/"+sv.ID+"/read-marks/init", aliceTok, map[string]any{
		"legacyMarks": map[string]string{
			pubB.ID: pubBMessages[0].ID,
		},
	})
	uMap = getUnreadMap(aliceTok)
	if uMap[pubB.ID].LastReadNum != pubBMessages[6].Num || uMap[pubB.ID].UnreadCount != 3 {
		t.Fatalf("repeat init must not rewind mark, got %+v", uMap[pubB.ID])
	}

	// 3. Own message, system notice, deleted message, and thread reply are NOT counted; agent message IS counted.
	if _, err := st.InsertRoomUserMessage(ctx, pubA.ID, alice.ID, "my own message"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertRoomSystemNotice(ctx, pubA.ID, bob.ID, "system line"); err != nil {
		t.Fatal(err)
	}
	bobMsgA, err := st.InsertRoomUserMessage(ctx, pubA.ID, bob.ID, "bob countable 1")
	if err != nil {
		t.Fatal(err)
	}
	bobDelA, err := st.InsertRoomUserMessage(ctx, pubA.ID, bob.ID, "bob to delete")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertRoomUserMessageInThreadSpokenAboutCard(ctx, pubA.ID, bob.ID, "thread reply", &bobMsgA.ID, &bobMsgA.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	agentMsgB, err := st.InsertRoomPersonaMessage(ctx, pubB.ID, persona.ID, nil, "agent speaks in B")
	if err != nil {
		t.Fatal(err)
	}
	_ = agentMsgB

	uMap = getUnreadMap(aliceTok)
	if uMap[pubA.ID].UnreadCount != 2 {
		t.Fatalf("pubA expected 2 unread (own, system, thread excluded), got %+v", uMap[pubA.ID])
	}
	if uMap[pubB.ID].UnreadCount != 4 {
		t.Fatalf("pubB expected 4 unread (3 + 1 agent message), got %+v", uMap[pubB.ID])
	}

	// Delete bobDelA via HTTP API -> count drops to 1.
	delRec := doReq("DELETE", "/api/rooms/"+pubA.ID+"/messages/"+bobDelA.ID, bobTok, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE message = %d body=%s", delRec.Code, delRec.Body.String())
	}
	uMap = getUnreadMap(aliceTok)
	if uMap[pubA.ID].UnreadCount != 1 {
		t.Fatalf("pubA after delete expected 1 unread, got %+v", uMap[pubA.ID])
	}

	// 4. Marks in the wrong order: advancing to newest then sending stale older mark never moves backward.
	putNew := doReq("PUT", "/api/rooms/"+pubB.ID+"/read", aliceTok, map[string]any{
		"messageId":  agentMsgB.ID,
		"messageNum": agentMsgB.Num,
	})
	if putNew.Code != http.StatusOK {
		t.Fatalf("PUT read newest = %d body=%s", putNew.Code, putNew.Body.String())
	}
	putStale := doReq("PUT", "/api/rooms/"+pubB.ID+"/read", aliceTok, map[string]any{
		"messageId":  pubBMessages[2].ID,
		"messageNum": pubBMessages[2].Num,
	})
	if putStale.Code != http.StatusOK {
		t.Fatalf("PUT read stale = %d body=%s", putStale.Code, putStale.Body.String())
	}
	uMap = getUnreadMap(aliceTok)
	if uMap[pubB.ID].LastReadNum != agentMsgB.Num || uMap[pubB.ID].UnreadCount != 0 {
		t.Fatalf("out-of-order mark rewound! got %+v want num=%d unread=0", uMap[pubB.ID], agentMsgB.Num)
	}

	// Cross-room messageId probe must fail closed (404).
	crossRec := doReq("PUT", "/api/rooms/"+pubA.ID+"/read", aliceTok, map[string]any{
		"messageId": agentMsgB.ID,
	})
	if crossRec.Code != http.StatusNotFound {
		t.Fatalf("cross-room messageId expected 404, got %d", crossRec.Code)
	}

	// 5. No access: Cora cannot see priv in unread or rooms, and PUT /read returns 404.
	coraUnread := getUnreadMap(coraTok)
	if _, ok := coraUnread[priv.ID]; ok {
		t.Fatalf("cora must not see private room in /unread: %+v", coraUnread[priv.ID])
	}
	coraPut := doReq("PUT", "/api/rooms/"+priv.ID+"/read", coraTok, map[string]any{})
	if coraPut.Code != http.StatusNotFound {
		t.Fatalf("cora PUT /read on private room expected 404, got %d", coraPut.Code)
	}

	// 6. Private room removed while Bob had a mark: Bob loses access and mark disappears.
	_ = doReq("POST", "/api/servers/"+sv.ID+"/read-marks/init", bobTok, map[string]any{})
	if _, err := st.InsertRoomUserMessage(ctx, priv.ID, alice.ID, "secret note 1"); err != nil {
		t.Fatal(err)
	}
	bobUnread := getUnreadMap(bobTok)
	if bobUnread[priv.ID].UnreadCount != 1 {
		t.Fatalf("bob in priv expected 1 unread before removal, got %+v", bobUnread[priv.ID])
	}
	rmRec := doReq("DELETE", "/api/rooms/"+priv.ID+"/members/"+bob.ID, aliceTok, nil)
	if rmRec.Code != http.StatusNoContent {
		t.Fatalf("remove bob from priv = %d body=%s", rmRec.Code, rmRec.Body.String())
	}
	bobUnreadAfter := getUnreadMap(bobTok)
	if _, ok := bobUnreadAfter[priv.ID]; ok {
		t.Fatalf("removed bob must not see priv in /unread: %+v", bobUnreadAfter[priv.ID])
	}
	if rec := doReq("PUT", "/api/rooms/"+priv.ID+"/read", bobTok, map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("removed bob PUT /read expected 404, got %d", rec.Code)
	}

	// 7. Agents get NO marks and NO numbers (persona key rejected on human unread routes; PersonaRoomsHandler has no unread fields).
	pReq := httptest.NewRequest("GET", "/api/servers/"+sv.ID+"/unread", nil)
	pReq.Header.Set("Authorization", "Bearer "+rawPersonaKey)
	pRec := httptest.NewRecorder()
	root.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusUnauthorized {
		t.Fatalf("persona key on /unread expected 401, got %d", pRec.Code)
	}
	prReq := httptest.NewRequest("GET", "/api/persona/rooms", nil)
	prReq.Header.Set("Authorization", "Bearer "+rawPersonaKey)
	prRec := httptest.NewRecorder()
	api.PersonaRoomsHandler(prRec, prReq)
	if prRec.Code != http.StatusOK {
		t.Fatalf("PersonaRoomsHandler = %d", prRec.Code)
	}
	if bytes.Contains(prRec.Body.Bytes(), []byte("unreadCount")) || bytes.Contains(prRec.Body.Bytes(), []byte("lastReadNum")) {
		t.Fatalf("PersonaRoomsHandler must never include read marks or unread counts: %s", prRec.Body.String())
	}

	// 8. 99, 100, and 101 unread cap check: stops counting at 100.
	// Advance Alice to current end of pubA first.
	_ = doReq("PUT", "/api/rooms/"+pubA.ID+"/read", aliceTok, map[string]any{"messageId": bobMsgA.ID})
	for i := 1; i <= 99; i++ {
		if _, err := st.InsertRoomUserMessage(ctx, pubA.ID, bob.ID, fmt.Sprintf("burst %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if got := getUnreadMap(aliceTok)[pubA.ID].UnreadCount; got != 99 {
		t.Fatalf("99 messages expected unreadCount=99, got %d", got)
	}
	if _, err := st.InsertRoomUserMessage(ctx, pubA.ID, bob.ID, "burst 100"); err != nil {
		t.Fatal(err)
	}
	if got := getUnreadMap(aliceTok)[pubA.ID].UnreadCount; got != 100 {
		t.Fatalf("100 messages expected unreadCount=100, got %d", got)
	}
	if _, err := st.InsertRoomUserMessage(ctx, pubA.ID, bob.ID, "burst 101"); err != nil {
		t.Fatal(err)
	}
	if got := getUnreadMap(aliceTok)[pubA.ID].UnreadCount; got != 100 {
		t.Fatalf("101 messages expected unreadCount capped at 100, got %d", got)
	}
}
