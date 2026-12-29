package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func openSmallMendStore(t *testing.T) (*store.Store, func()) {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run postgres integration tests")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	files, _ := filepath.Glob("../../migrations/*.sql")
	sort.Strings(files)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		pool.Close()
		t.Fatalf("acquire: %v", err)
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_lock(7384781)`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384781)`)
			conn.Release()
			pool.Close()
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(b)); err != nil {
			_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384781)`)
			conn.Release()
			pool.Close()
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(7384781)`)
	conn.Release()
	return store.New(pool), func() { pool.Close() }
}

func TestPausedPersonaCannotUpdateProfile(t *testing.T) {
	st, closeDB := openSmallMendStore(t)
	defer closeDB()
	ctx := context.Background()

	suf := fmt.Sprintf("pp%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, suf+"-alice", "Alice", suf+"-alice@example.test", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	sv, err := st.CreateServer(ctx, suf+"-sv", "Barn", alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, suf+"-bot", "Helper", "", "external")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	key, err := st.MintPersonaKey(ctx, p.ID, "k")
	if err != nil {
		t.Fatalf("mint key: %v", err)
	}
	if _, err := st.SetPersonaPausedByUser(ctx, p.ID, alice.ID, alice.DisplayName, true, true); err != nil {
		t.Fatalf("pause: %v", err)
	}

	api := New(st, "google", dnd.New("", ""))
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/persona/profile", api.PersonaProfileHandler)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/persona/profile", strings.NewReader(`{"displayName":"NewName"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PATCH /api/persona/profile while paused: got %d (%s), want 403", resp.StatusCode, string(raw))
	}

	// Unpause -> profile update succeeds.
	if _, err := st.SetPersonaPausedByUser(ctx, p.ID, alice.ID, alice.DisplayName, true, false); err != nil {
		t.Fatalf("unpause: %v", err)
	}
	req2, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/persona/profile", strings.NewReader(`{"displayName":"NewName"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+key)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("patch2: %v", err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/persona/profile after unpause: got %d (%s), want 200", resp2.StatusCode, string(raw2))
	}
}
