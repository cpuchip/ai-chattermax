package gateway

import (
	"strings"
	"testing"
	"time"
)

func newTestPersonaClient(id, name string) *Client {
	return &Client{
		send: make(chan []byte, 16),
		who:  Participant{ID: id, Name: name, Kind: "persona"},
		subs: make(map[string]bool),
	}
}

func TestCleanStatusNoteAndValidation(t *testing.T) {
	if !ValidPersonaStatus("working") || !ValidPersonaStatus("free") || !ValidPersonaStatus("") {
		t.Fatal("expected working, free, and empty to be valid")
	}
	if ValidPersonaStatus("waits for you") || ValidPersonaStatus("thinking") || ValidPersonaStatus("not here") {
		t.Fatal("spoofed/unsupported statuses must be rejected")
	}
	got := CleanStatusNote("<b>building</b>\u202e\x00   shot 4\nnext")
	if strings.ContainsAny(got, "<>\x00\n\u202e") {
		t.Fatalf("cleaned note still contains unsafe chars: %q", got)
	}
	// 60 Unicode character cap (multi-byte runes must not split).
	long := strings.Repeat("🦊", 80)
	capped := CleanStatusNote(long)
	if len([]rune(capped)) != 60 {
		t.Fatalf("rune len = %d, want 60", len([]rune(capped)))
	}
}

func TestHubPersonaStatusTTLMultiConnAndPrivateNote(t *testing.T) {
	now := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	h := NewHub()
	h.nowFn = func() time.Time { return now }

	p1 := newTestPersonaClient("p1", "Lead")
	p1b := newTestPersonaClient("p1", "Lead") // second socket / reconnect
	hPub := newTestClient("hPub")
	hPriv := newTestClient("hPriv")
	otherAgent := newTestPersonaClient("p2", "Helper")

	for _, c := range []*Client{p1, p1b, hPub, hPriv, otherAgent} {
		h.register(c)
	}
	h.subscribe(p1, "r-pub")
	h.subscribe(p1, "r-priv")
	h.subscribe(p1b, "r-pub")
	h.subscribe(hPub, "r-pub")
	h.subscribe(hPriv, "r-priv")
	h.subscribe(otherAgent, "r-priv")

	// Set working with a note scoped to r-priv only.
	h.setPersonaStatus("p1", "working", "r-priv", "fixing private scene")

	// r-priv human sees working + note; r-pub human sees working with NO note.
	privRoster := h.rosterFor("r-priv", "human")
	pubRoster := h.rosterFor("r-pub", "human")
	agentRoster := h.rosterFor("r-priv", "persona")

	find := func(list []Participant, id string) Participant {
		for _, p := range list {
			if p.ID == id {
				return p
			}
		}
		t.Fatalf("participant %s not found in roster", id)
		return Participant{}
	}

	if got := find(privRoster, "p1"); got.Status != "working" || got.StatusNote != "fixing private scene" {
		t.Fatalf("r-priv human got %+v, want working + note", got)
	}
	if got := find(pubRoster, "p1"); got.Status != "working" || got.StatusNote != "" {
		t.Fatalf("r-pub human leaked private note: %+v", got)
	}
	// Other agents NEVER receive status notes (lepton #3).
	if got := find(agentRoster, "p1"); got.Status != "working" || got.StatusNote != "" {
		t.Fatalf("persona roster should never include note: %+v", got)
	}

	// Disconnecting ONE of two sockets must NOT clear working (lepton #4).
	h.unregister(p1)
	if got := find(h.rosterFor("r-pub", "human"), "p1"); got.Status != "working" {
		t.Fatalf("status cleared while second socket still live: %+v", got)
	}

	// Disconnecting the LAST socket clears status immediately.
	h.unregister(p1b)
	if st, note := h.personaStatus("p1", "r-priv"); st != "" || note != "" {
		t.Fatalf("expected status cleared after last disconnect, got %q %q", st, note)
	}

	// Re-connect and test 120s TTL expiry, single-note replacement, and StatusSince preservation.
	h.register(p1)
	h.subscribe(p1, "r-pub")
	h.subscribe(p1, "r-priv")
	h.setPersonaStatus("p1", "working", "r-pub", "reading plan")
	gotPub := find(h.rosterFor("r-pub", "human"), "p1")
	if gotPub.StatusNote != "reading plan" || gotPub.StatusSince == "" {
		t.Fatalf("expected note and StatusSince on working, got %+v", gotPub)
	}
	firstSince := gotPub.StatusSince

	// Moving to r-priv with a new note replaces r-pub's old note (one status, one note),
	// while keeping the original working start time.
	now = now.Add(60 * time.Second)
	h.setPersonaStatus("p1", "working", "r-priv", "fixing private scene")
	if got := find(h.rosterFor("r-pub", "human"), "p1"); got.StatusNote != "" || got.StatusSince != firstSince {
		t.Fatalf("r-pub should clear old note and keep StatusSince=%q, got %+v", firstSince, got)
	}
	if got := find(h.rosterFor("r-priv", "human"), "p1"); got.StatusNote != "fixing private scene" || got.StatusSince != firstSince {
		t.Fatalf("r-priv should show new note and StatusSince=%q, got %+v", firstSince, got)
	}

	now = now.Add(121 * time.Second)
	if got := find(h.rosterFor("r-pub", "human"), "p1"); got.Status != "" || got.StatusNote != "" || got.StatusSince != "" {
		t.Fatalf("expected expired working status to clear to empty, got %+v", got)
	}
}

func TestStatusRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	c := newTestPersonaClient("p1", "Lead")
	if !c.allowStatus("working", now) {
		t.Fatal("first status frame should be allowed")
	}
	if c.allowStatus("working", now.Add(2*time.Second)) {
		t.Fatal("second status frame within 5s should be throttled")
	}
	// Clear frames are ALWAYS allowed immediately.
	if !c.allowStatus("", now.Add(2*time.Second)) {
		t.Fatal("clear status frame must never be throttled")
	}
	if !c.allowStatus("free", now.Add(5*time.Second)) {
		t.Fatal("status frame after 5s should be allowed")
	}
}

func TestTypingRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	c := newTestClient("u1")
	if !c.allowTyping("r1", false, now) {
		t.Fatal("first typing frame should be allowed")
	}
	if c.allowTyping("r1", false, now.Add(1*time.Second)) {
		t.Fatal("second typing frame within 3s should be throttled")
	}
	// Stop frames are always allowed immediately.
	if !c.allowTyping("r1", true, now.Add(1*time.Second)) {
		t.Fatal("stop typing frame must never be throttled")
	}
	if !c.allowTyping("r1", false, now.Add(3*time.Second)) {
		t.Fatal("typing frame after 3s should be allowed")
	}
}
