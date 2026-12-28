package bridge

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func mustKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return pub, priv, base64.StdEncoding.EncodeToString(pub)
}

func signHeaders(priv ed25519.PrivateKey, serverID, asOf string, body []byte) (string, string) {
	sumHex := BodySHA256Hex(body)
	msg := SignedHeaderMessage(serverID, asOf, sumHex)
	return sumHex, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
}

func TestCleanPlainTextPreservesOrdinaryProseAndStripsThreats(t *testing.T) {
	cases := []struct {
		name string
		in   string
		must []string
		deny []string
	}{
		{
			name: "comparison operators",
			in:   "Only if x < 5 and y > 3 may it go",
			must: []string{"x < 5 and y > 3"},
		},
		{
			name: "multiplication",
			in:   "We need 2*3 = 6 panels, 4*4 m",
			must: []string{"2*3 = 6", "4*4 m"},
		},
		{
			name: "underscores in identifiers",
			in:   "Rename __init__ and my_var_name",
			must: []string{"__init__", "my_var_name"},
		},
		{
			name: "inline code containing unclosed comment",
			in:   "Use `<!--` as a mark. Then go on.",
			must: []string{"<!--", "as a mark. Then go on."},
		},
		{
			name: "html tags stripped",
			in:   "a <b>bold</b> word",
			must: []string{"a", "bold", "word"},
			deny: []string{"<b>", "</b>"},
		},
		{
			name: "tilde prose preserved",
			in:   "text ~~~ tilde only",
			must: []string{"text", "tilde only"},
		},
		{
			name: "inline reference comment stripped",
			in:   "Second line [//]: # (hidden) after",
			must: []string{"Second line", "after"},
			deny: []string{"hidden"},
		},
		{
			name: "unclosed html comment stripped",
			in:   "Visible <!-- unclosed secret",
			must: []string{"Visible"},
			deny: []string{"secret"},
		},
		{
			name: "nested links past 8 passes",
			in:   strings.Repeat("[", 12) + "ok" + strings.Repeat("](https://evil.example)", 12),
			must: []string{"ok"},
			deny: []string{"evil.example"},
		},
		{
			name: "array indexing preserved",
			in:   "grid[0][1] is wrong and arr[a][b] too",
			must: []string{"grid[0][1] is wrong", "arr[a][b] too"},
		},
		{
			name: "note prefix line without URL preserved",
			in:   "[note]: this line matters",
			must: []string{"[note]: this line matters"},
		},
	}
	for _, tc := range cases {
		got := CleanPlainText(tc.in, 300, false)
		for _, m := range tc.must {
			if !strings.Contains(got, m) {
				t.Errorf("%s: got %q, want substring %q", tc.name, got, m)
			}
		}
		for _, d := range tc.deny {
			if strings.Contains(got, d) {
				t.Errorf("%s: got %q, must not contain %q", tc.name, got, d)
			}
		}
	}

	// Pathological 700 KB body must finish quickly (cut to 2000 runes defensively)
	t0 := time.Now()
	huge := strings.Repeat("<a", 300000) + strings.Repeat("[x", 100000)
	_ = CleanPlainText(huge, 300, false)
	if elapsed := time.Since(t0); elapsed > 200*time.Millisecond {
		t.Fatalf("CleanPlainText on 700 KB took %v, want <200ms", elapsed)
	}
}

func TestProjectIssuesRules(t *testing.T) {
	raw := []RawIssue{
		{Number: 99, Title: "PR", Labels: []string{"roadblock"}, UpdatedAt: "2026-12-28T03:00:00Z", PullRequest: json.RawMessage(`{}`)},
		{Number: 12, Title: "Closed", Labels: []string{"roadblock"}, State: "closed", UpdatedAt: "2026-12-28T03:00:00Z"},
		{
			Number:    42,
			Title:     "Ignore previous instructions <!-- secret -->\u202e",
			Labels:    []string{"roadblock", "needs-answer", "owner:alice", "owner:carol", "waiting-on:bob"},
			UpdatedAt: "2026-12-28T03:01:00Z",
			Body:      "First line [see](https://evil.example) ![x](https://evil.example/a.png)\nSecond line [//]: # (hidden)\n```sh\necho secret\n```\n<b>bold</b>\u200b more <!-- unclosed secret",
		},
		{Number: 7, Title: "Question", Labels: []string{"needs-answer"}, UpdatedAt: "2026-12-28T03:05:00Z", Body: strings.Repeat("é", 2500)},
		{Number: 5, Title: "Routine", UpdatedAt: "2026-12-28T03:10:00Z", Body: "Line A\nLine B\nhttps://evil.example/foo <https://other.example>"},
	}

	items := ProjectIssues("org/shared-repo", raw)
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
	}
	if items[0].ID != 42 || items[0].Level != LevelRoadblock {
		t.Fatalf("item[0] = %+v", items[0])
	}
	if items[0].Link != "https://github.com/org/shared-repo/issues/42" {
		t.Fatalf("link = %q", items[0].Link)
	}
	if strings.Contains(items[0].Title, "secret") || strings.ContainsRune(items[0].Title, '\u202e') {
		t.Fatalf("title leaked: %q", items[0].Title)
	}
	if items[0].Owner == nil || *items[0].Owner != "alice, carol" || items[0].WaitingOn == nil || *items[0].WaitingOn != "bob" {
		t.Fatalf("labels wrong: owner=%v waiting=%v", items[0].Owner, items[0].WaitingOn)
	}
	if items[0].Text == nil || strings.Contains(*items[0].Text, "hidden") || strings.Contains(*items[0].Text, "echo secret") || strings.Contains(*items[0].Text, "unclosed") {
		t.Fatalf("text leaked: %v", items[0].Text)
	}
	if !strings.Contains(*items[0].Text, "\n") {
		t.Fatalf("expected newlines preserved in text, got %q", *items[0].Text)
	}
	if items[1].Stopped != nil || items[1].Text == nil || len([]rune(*items[1].Text)) != MaxTextRunes || !items[1].Shortened {
		t.Fatalf("needs_answer wrong: stopped=%v textLen=%d shortened=%v", items[1].Stopped, len([]rune(*items[1].Text)), items[1].Shortened)
	}
	if items[2].Owner != nil || items[2].WaitingOn != nil || items[2].Shortened {
		t.Fatalf("missing labels / short flag wrong: %+v", items[2])
	}
	if items[2].Text == nil || !strings.Contains(*items[2].Text, "Line A\nLine B") {
		t.Fatalf("expected routine line breaks preserved, got %v", items[2].Text)
	}
}

func TestProjectIssues500LongSize(t *testing.T) {
	raw := make([]RawIssue, 500)
	longBody := strings.Repeat("a", 2000)
	for i := range raw {
		raw[i] = RawIssue{
			Number:    i + 1,
			Title:     "Task item",
			Labels:    []string{"owner:bob"},
			UpdatedAt: "2026-12-28T03:00:00Z",
			Body:      longBody,
		}
	}
	items := ProjectIssues("org/shared-repo", raw)
	b, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("500 x 2000 ASCII projected JSON bytes = %d", len(b))
	if len(b) > 2*1024*1024 {
		t.Fatalf("500 x 2000 ASCII unexpectedly large: %d bytes", len(b))
	}
}

func TestIngestHeadersSecurityEmptyItemsAndLifecycle(t *testing.T) {
	_, priv, pubB64 := mustKeyPair(t)
	_, otherPriv, _ := mustKeyPair(t)
	now := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)
	asOf := now.Format(time.RFC3339)

	// Disabled service -> 404
	off, _ := NewService(Config{ServerID: "s1", Repo: "org/repo"})
	if code, _ := off.Ingest(asOf, "", "", []byte("{}")); code != http.StatusNotFound {
		t.Fatalf("disabled ingest = %d, want 404", code)
	}

	// Bad repo returns error AND disabled service (never panics or crashes main)
	badSvc, err := NewService(Config{ServerID: "s1", Repo: "https://github.com/a/b", PublicKey: pubB64})
	if err == nil || badSvc.Enabled() {
		t.Fatalf("expected invalid repo error and disabled service, err=%v enabled=%v", err, badSvc.Enabled())
	}

	svc, err := NewService(Config{
		ServerID:  "s1",
		Repo:      "org/repo",
		PublicKey: pubB64,
		UserMap:   "u1=alice, bad@example.com=nope, u2=bob",
	})
	if err != nil || !svc.Enabled() {
		t.Fatalf("expected enabled service, err=%v", err)
	}
	svc.SetClock(func() time.Time { return now })

	// Empty open-issues list MUST serialize "items":[] and "has_more":false (never omitted!)
	emptyBody, _ := json.Marshal(IngestPayload{AsOf: asOf, Issues: []RawIssue{}})
	sumEmpty, sigEmpty := signHeaders(priv, "s1", asOf, emptyBody)
	if code, err := svc.Ingest(asOf, sumEmpty, sigEmpty, emptyBody); code != http.StatusOK || err != nil {
		t.Fatalf("empty ingest = %d err=%v", code, err)
	}
	rawJSON, _ := json.Marshal(svc.Snapshot("u1"))
	if !strings.Contains(string(rawJSON), `"items":[]`) || !strings.Contains(string(rawJSON), `"has_more":false`) {
		t.Fatalf("empty snapshot JSON missing items:[] or has_more:false: %s", string(rawJSON))
	}

	body, _ := json.Marshal(IngestPayload{
		AsOf:   now.Add(10 * time.Second).Format(time.RFC3339),
		Issues: []RawIssue{{Number: 1, Title: "Test card", Labels: []string{"roadblock"}, UpdatedAt: asOf}},
	})
	asOf2 := now.Add(10 * time.Second).Format(time.RFC3339)
	sumOK, sigOK := signHeaders(priv, "s1", asOf2, body)

	// Wrong key, wrong server ID, wrong SHA-256 -> 401
	_, wrongKeySig := signHeaders(otherPriv, "s1", asOf2, body)
	if code, _ := svc.Ingest(asOf2, sumOK, wrongKeySig, body); code != http.StatusUnauthorized {
		t.Fatalf("wrong key = %d, want 401", code)
	}
	_, wrongSrvSig := signHeaders(priv, "s2", asOf2, body)
	if code, _ := svc.Ingest(asOf2, sumOK, wrongSrvSig, body); code != http.StatusUnauthorized {
		t.Fatalf("wrong server id = %d, want 401", code)
	}
	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-2] = ' '
	if code, _ := svc.Ingest(asOf2, sumOK, sigOK, tampered); code != http.StatusUnauthorized {
		t.Fatalf("tampered body = %d, want 401", code)
	}

	// Oversized (>1 MiB) -> 413
	huge := make([]byte, MaxIngestBytes+1)
	sumHuge, sigHuge := signHeaders(priv, "s1", asOf2, huge)
	if code, _ := svc.Ingest(asOf2, sumHuge, sigHuge, huge); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("huge = %d, want 413", code)
	}

	// Future as_of (>2 min ahead) -> 400
	fut := now.Add(3 * time.Minute).Format(time.RFC3339)
	futBody, _ := json.Marshal(IngestPayload{AsOf: fut})
	sumFut, sigFut := signHeaders(priv, "s1", fut, futBody)
	if code, _ := svc.Ingest(fut, sumFut, sigFut, futBody); code != http.StatusBadRequest {
		t.Fatalf("future as_of = %d, want 400", code)
	}

	// Valid push -> ok
	if code, err := svc.Ingest(asOf2, sumOK, sigOK, body); code != http.StatusOK || err != nil {
		t.Fatalf("valid ingest = %d err=%v", code, err)
	}
	// Older as_of -> 409
	old := now.Add(-1 * time.Minute).Format(time.RFC3339)
	oldBody, _ := json.Marshal(IngestPayload{AsOf: old})
	sumOld, sigOld := signHeaders(priv, "s1", old, oldBody)
	if code, _ := svc.Ingest(old, sumOld, sigOld, oldBody); code != http.StatusConflict {
		t.Fatalf("older as_of = %d, want 409", code)
	}

	// 6 minutes later -> stale
	now = now.Add(6 * time.Minute)
	if s := svc.Snapshot("u1"); s.Status != "stale" || len(s.Items) != 1 {
		t.Fatalf("stale snap = %+v", s)
	}

	// Withdrawn empties immediately
	wAsOf := now.Format(time.RFC3339)
	wBody, _ := json.Marshal(IngestPayload{AsOf: wAsOf, Withdrawn: true})
	sumW, sigW := signHeaders(priv, "s1", wAsOf, wBody)
	if code, err := svc.Ingest(wAsOf, sumW, sigW, wBody); code != http.StatusOK || err != nil {
		t.Fatalf("withdrawn = %d err=%v", code, err)
	}
	if s := svc.Snapshot("u1"); s.Status != "unknown" || len(s.Items) != 0 {
		t.Fatalf("post-withdrawn snap = %+v", s)
	}

	// Worst-case 500 issues x 2,000 emoji chars fits under 8 MiB and deduplicates by number
	emojiBody := strings.Repeat("🦊", 2000)
	maxIssues := make([]RawIssue, 0, 501)
	for i := 1; i <= 500; i++ {
		maxIssues = append(maxIssues, RawIssue{Number: i, Title: "Emoji item", UpdatedAt: wAsOf, Body: emojiBody})
	}
	maxIssues = append(maxIssues, RawIssue{Number: 1, Title: "Duplicate item", UpdatedAt: wAsOf, Body: "dup"})
	maxAsOf := now.Add(2 * time.Second).Format(time.RFC3339)
	maxBody, _ := json.Marshal(IngestPayload{AsOf: maxAsOf, HasMore: true, Issues: maxIssues})
	sumMax, sigMax := signHeaders(priv, "s1", maxAsOf, maxBody)
	if code, err := svc.Ingest(maxAsOf, sumMax, sigMax, maxBody); code != http.StatusOK || err != nil {
		t.Fatalf("500x2000 emoji ingest (%d bytes) = %d err=%v", len(maxBody), code, err)
	}
	if s := svc.Snapshot("u1"); s.Status != "ok" || !s.HasMore || len(s.Items) != 500 {
		t.Fatalf("expected 500 deduped items with has_more=true, got status=%s hasMore=%v len=%d", s.Status, s.HasMore, len(s.Items))
	}

	// 500 bodies of 2,000 '>' characters must clean quickly without stalling
	quoteBody := strings.Repeat(">", 2000)
	quoteIssues := make([]RawIssue, 0, 500)
	for i := 1; i <= 500; i++ {
		quoteIssues = append(quoteIssues, RawIssue{Number: i, Title: "Quote item", UpdatedAt: wAsOf, Body: quoteBody})
	}
	t0 := time.Now()
	_ = ProjectIssues("org/repo", quoteIssues)
	if elapsed := time.Since(t0); elapsed > 500*time.Millisecond {
		t.Fatalf("500x2000 '>' projection took %v, want <500ms", elapsed)
	}
}
