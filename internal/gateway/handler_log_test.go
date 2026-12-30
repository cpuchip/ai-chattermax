package gateway

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/cpuchip/ai-chattermax/internal/db"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

func TestHandlerLogsQuoteChannelID(t *testing.T) {
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		t.Skip("set CHATTERMAX_TEST_DSN to run gateway log tests")
	}
	ctx := context.Background()
	badPool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// Closing badPool makes every store access check return a real DB error so
	// the error log lines fire without depending on Postgres error text.
	badPool.Close()

	hub := NewHub()
	h := NewHandler(hub, store.New(badPool), nil, nil)
	human := &store.User{ID: "u-alice", DisplayName: "Alice"}
	client := &Client{
		who:  Participant{Kind: "human", ID: human.ID, Name: human.DisplayName},
		send: make(chan []byte, 16),
	}

	var buf bytes.Buffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	}()

	evilChannel := "bad-room\nFORGED_LOG_ENTRY"
	h.handleSceneSit(client, clientFrame{Type: "scene.sit", Channel: evilChannel, Chair: "desk"}, human, nil)
	h.handleSceneStand(client, clientFrame{Type: "scene.stand", Channel: evilChannel}, human, nil)
	h.handleSceneAway(client, clientFrame{Type: "scene.away", Channel: evilChannel, Away: true}, human)
	h.handleSceneFocus(client, clientFrame{Type: "scene.focus", Channel: evilChannel}, human)

	logged := buf.String()
	for _, wantPrefix := range []string{
		"gateway scene.sit access check",
		"gateway scene.stand access check",
		"gateway scene.away access check",
		"gateway scene.focus access check",
	} {
		if !strings.Contains(logged, wantPrefix) {
			t.Fatalf("expected log line containing %q, got:\n%s", wantPrefix, logged)
		}
	}
	lines := strings.Split(strings.TrimSpace(logged), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 single-line log entries, got %d:\n%s", len(lines), logged)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "FORGED_LOG_ENTRY") {
			t.Fatalf("raw newline from client channel injected a forged log line:\n%s", logged)
		}
		if !strings.Contains(line, `"bad-room\nFORGED_LOG_ENTRY"`) {
			t.Fatalf("expected quoted channel id in log line, got: %s", line)
		}
	}
}
