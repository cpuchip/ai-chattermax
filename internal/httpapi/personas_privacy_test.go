package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestPersonasAndRegistryFilterPrivateRooms(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run personas privacy API integration test")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire migration conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }
	owner, err := st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	guest, err := st.UpsertUserBySubject(ctx, uniq("dev:guest"), "Guest", "", "")
	if err != nil {
		t.Fatalf("guest: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-priv"), "Private Room Test", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, guest.ID, "member")

	pubRoom, err := st.CreateRoom(ctx, sv.ID, uniq("pub"), "Public", "public", "", owner.ID)
	if err != nil {
		t.Fatalf("public room: %v", err)
	}
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("priv"), "Secret", "private", "", owner.ID)
	if err != nil {
		t.Fatalf("private room: %v", err)
	}
	_ = st.AddRoomMember(ctx, privRoom.ID, owner.ID, "member")

	quill, err := st.CreatePersona(ctx, sv.ID, owner.ID, uniq("quill"), "Quill", "", "bot")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, quill.ID, pubRoom.ID, owner.ID); err != nil {
		t.Fatalf("grant public: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, quill.ID, privRoom.ID, owner.ID); err != nil {
		t.Fatalf("grant private: %v", err)
	}

	ownerTok, _ := st.CreateSession(ctx, owner.ID)
	guestTok, _ := st.CreateSession(ctx, guest.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	handler := authSvc.Required(protected)

	getJSON := func(target, tok string, dst any) {
		t.Helper()
		req := httptest.NewRequest("GET", target, nil)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatalf("GET %s status=%d body=%s", target, rr.Code, rr.Body.String())
		}
		if err := json.Unmarshal(rr.Body.Bytes(), dst); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
	}

	// Owner (member of privRoom) sees both public and private roomIds.
	var ownerPersonas []store.Persona
	getJSON("/api/servers/"+sv.ID+"/personas", ownerTok, &ownerPersonas)
	if len(ownerPersonas) != 1 || !slices.Contains(ownerPersonas[0].RoomIDs, pubRoom.ID) || !slices.Contains(ownerPersonas[0].RoomIDs, privRoom.ID) {
		t.Fatalf("owner /personas roomIds = %v, want both %s and %s", ownerPersonas, pubRoom.ID, privRoom.ID)
	}

	// Guest (outside privRoom) sees ONLY pubRoom, never privRoom, in BOTH /personas and /registry.
	var guestPersonas []store.Persona
	getJSON("/api/servers/"+sv.ID+"/personas", guestTok, &guestPersonas)
	if len(guestPersonas) != 1 || !slices.Contains(guestPersonas[0].RoomIDs, pubRoom.ID) || slices.Contains(guestPersonas[0].RoomIDs, privRoom.ID) {
		t.Fatalf("guest /personas leaked private room: roomIds = %v (priv=%s)", guestPersonas[0].RoomIDs, privRoom.ID)
	}

	var guestReg []registryMember
	getJSON("/api/servers/"+sv.ID+"/registry", guestTok, &guestReg)
	var found bool
	for _, rm := range guestReg {
		for _, p := range rm.Personas {
			if p.ID == quill.ID {
				found = true
				if slices.Contains(p.RoomIDs, privRoom.ID) {
					t.Fatalf("guest /registry leaked private room: roomIds = %v (priv=%s)", p.RoomIDs, privRoom.ID)
				}
				if !slices.Contains(p.RoomIDs, pubRoom.ID) {
					t.Fatalf("guest /registry missing public room %s: roomIds = %v", pubRoom.ID, p.RoomIDs)
				}
			}
		}
	}
	if !found {
		t.Fatalf("guest /registry did not include persona %s", quill.ID)
	}
}

func TestListPersonaGrantsMasksHiddenPrivateRooms(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run persona grants access test")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer pool.Close()

	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire migration conn: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7384001)`); err != nil {
		conn.Release()
		t.Fatalf("advisory lock: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
			conn.Release()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384001)`)
	conn.Release()

	st := store.New(pool)
	uniq := func(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }
	owner, err := st.UpsertUserBySubject(ctx, uniq("dev:owner"), "Owner", "", "")
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	member, err := st.UpsertUserBySubject(ctx, uniq("dev:member"), "Member", "", "")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-grants"), "Grants Access Test", owner.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	_ = st.AddServerMember(ctx, sv.ID, member.ID, "member")

	pubRoom, err := st.CreateRoom(ctx, sv.ID, uniq("pub"), "Public Hall", "public", "open topic", owner.ID)
	if err != nil {
		t.Fatalf("public room: %v", err)
	}
	// Private room whose only member is `member` (the server owner is NOT in room_members).
	privRoom, err := st.CreateRoom(ctx, sv.ID, uniq("priv-vault"), "Vault Plan", "private", "locked topic", member.ID)
	if err != nil {
		t.Fatalf("private room: %v", err)
	}
	_ = st.AddRoomMember(ctx, privRoom.ID, member.ID, "moderator")

	// Persona owned by `member`, granted to both pubRoom and privRoom.
	bot, err := st.CreatePersona(ctx, sv.ID, member.ID, uniq("bot"), "Scout", "", "claude")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, bot.ID, pubRoom.ID, member.ID); err != nil {
		t.Fatalf("grant pub: %v", err)
	}
	if err := st.GrantPersonaRoom(ctx, bot.ID, privRoom.ID, member.ID); err != nil {
		t.Fatalf("grant priv: %v", err)
	}

	ownerTok, _ := st.CreateSession(ctx, owner.ID)
	memberTok, _ := st.CreateSession(ctx, member.ID)

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	handler := authSvc.Required(protected)

	getGrants := func(tok string) []store.Room {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/personas/"+bot.ID+"/grants", nil)
		req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: tok})
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET grants status=%d body=%s", rr.Code, rr.Body.String())
		}
		var out []store.Room
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode grants: %v", err)
		}
		return out
	}

	// Member (in privRoom) sees real names/slugs/topics for both rooms.
	mGrants := getGrants(memberTok)
	if len(mGrants) != 2 {
		t.Fatalf("member grants len = %d, want 2", len(mGrants))
	}
	byID := func(list []store.Room) map[string]store.Room {
		m := map[string]store.Room{}
		for _, r := range list {
			m[r.ID] = r
		}
		return m
	}
	mMap := byID(mGrants)
	if mMap[privRoom.ID].Name != "Vault Plan" || mMap[privRoom.ID].Slug == "" || mMap[privRoom.ID].Topic != "locked topic" {
		t.Fatalf("member should see full private room details, got %+v", mMap[privRoom.ID])
	}

	// Server owner (NOT in privRoom, does not own bot) does NOT learn of privRoom
	// at all (not even masked); only pubRoom is returned.
	oGrants := getGrants(ownerTok)
	if len(oGrants) != 1 || oGrants[0].ID != pubRoom.ID {
		t.Fatalf("owner grants = %+v, want only pubRoom", oGrants)
	}
	if oGrants[0].Name != "Public Hall" || oGrants[0].Slug == "" {
		t.Fatalf("owner should see full public room, got %+v", oGrants[0])
	}

	// Server owner who is outside privRoom and does not own bot cannot revoke
	// another person's agent from a locked room (404), whereas bot's own owner
	// keeps seeing it masked when outside and can always withdraw their own agent (204).
	delOwnerReq := httptest.NewRequest(http.MethodDelete, "/api/personas/"+bot.ID+"/grants/"+privRoom.ID, nil)
	delOwnerReq.AddCookie(&http.Cookie{Name: "chattermax_session", Value: ownerTok})
	delOwnerRR := httptest.NewRecorder()
	handler.ServeHTTP(delOwnerRR, delOwnerReq)
	if delOwnerRR.Code != http.StatusNotFound {
		t.Fatalf("DELETE locked grant by non-owner outside room status=%d want 404 body=%s", delOwnerRR.Code, delOwnerRR.Body.String())
	}

	// Remove member from privRoom: as bot's own owner they STILL see privRoom masked
	// as "a room you can't see" (empty slug/topic) and CAN withdraw their own agent (204).
	if _, err := pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, privRoom.ID, member.ID); err != nil {
		t.Fatalf("remove member from privRoom: %v", err)
	}
	mOutside := byID(getGrants(memberTok))
	hidden := mOutside[privRoom.ID]
	if hidden.Name != "a room you can't see" || hidden.Slug != "" || hidden.Topic != "" {
		t.Fatalf("agent owner outside privRoom should see masked grant, got %+v", hidden)
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/personas/"+bot.ID+"/grants/"+privRoom.ID, nil)
	delReq.AddCookie(&http.Cookie{Name: "chattermax_session", Value: memberTok})
	delRR := httptest.NewRecorder()
	handler.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE own agent masked grant status=%d body=%s", delRR.Code, delRR.Body.String())
	}
	if after := getGrants(memberTok); len(after) != 1 || after[0].ID != pubRoom.ID {
		t.Fatalf("grants after revoke = %+v, want only pubRoom", after)
	}
}
