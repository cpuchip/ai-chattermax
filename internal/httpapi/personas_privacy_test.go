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
