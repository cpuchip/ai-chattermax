package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/dnd"
)

func TestDisabledPersonaCannotOpenDM(t *testing.T) {
	st, closeDB := openSmallMendStore(t)
	defer closeDB()
	ctx := context.Background()

	suf := fmt.Sprintf("dm%d", time.Now().UnixNano())
	alice, err := st.UpsertUserBySubject(ctx, suf+"-alice", "Alice", suf+"-alice@example.test", "")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	aliceTok, err := st.CreateSession(ctx, alice.ID)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	sv, err := st.CreateServer(ctx, suf+"-sv", "Barn", alice.ID)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	p, err := st.CreatePersona(ctx, sv.ID, alice.ID, suf+"-bot", "OldHelper", "", "external")
	if err != nil {
		t.Fatalf("persona: %v", err)
	}
	_ = st.SetPersonaDMEnabled(ctx, p.ID, true)
	if err := st.DisablePersona(ctx, p.ID); err != nil {
		t.Fatalf("disable: %v", err)
	}

	// Store layer must also refuse disabled personas.
	if _, err := st.OpenDMWithPersona(ctx, alice.ID, p.ID); err == nil {
		t.Errorf("store.OpenDMWithPersona with disabled persona: expected error, got nil")
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("google", ""), "", false)
	api := New(st, "google", dnd.New("", ""))
	protected := http.NewServeMux()
	api.Register(protected)
	root := http.NewServeMux()
	root.Handle("/api/", authSvc.Required(protected))
	srv := httptest.NewServer(root)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/dms", strings.NewReader(fmt.Sprintf(`{"kind":"user_persona","personaId":%q}`, p.ID)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	req.AddCookie(&http.Cookie{Name: "chattermax_session", Value: aliceTok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post dms: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /api/dms with disabled persona: got %d (%s), want 404", resp.StatusCode, string(raw))
	}
}
