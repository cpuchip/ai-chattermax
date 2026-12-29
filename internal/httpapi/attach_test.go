package httpapi_test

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
	"github.com/cpuchip/ai-chattermax/internal/dnd"
	"github.com/cpuchip/ai-chattermax/internal/gateway"
	"github.com/cpuchip/ai-chattermax/internal/httpapi"
	"github.com/cpuchip/ai-chattermax/internal/store"
	"github.com/gorilla/websocket"
)

func testStoreForHTTP(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("CHATTERMAX_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("CHATTERMAX_TEST_DSN or DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("db open: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, static.Migrations); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return store.New(pool)
}

func TestTrustedProxyClientIPAndRoughOrigin(t *testing.T) {
	// Untrusted peer (empty TRUSTED_PROXY_CIDRS): forged X-Forwarded-For is ignored completely.
	req := httptest.NewRequest(http.MethodPost, "/api/attach/start", nil)
	req.RemoteAddr = "198.51.100.25:54321"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	ip := httpapi.ClientIP(req, nil)
	if ip.String() != "198.51.100.25" {
		t.Fatalf("expected direct peer IP when no trusted proxies configured, got %s", ip.String())
	}
	if got := httpapi.MaskRoughOrigin(ip); got != "198.51.100.*" {
		t.Fatalf("expected masked IPv4 198.51.100.*, got %q", got)
	}

	// Trusted proxy CIDR: takes rightmost untrusted hop from X-Forwarded-For.
	trusted, err := httpapi.ParseTrustedProxyCIDRs("192.168.50.0/24, 172.20.0.0/16")
	if err != nil {
		t.Fatalf("parse cidrs: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/attach/start", nil)
	req2.RemoteAddr = "192.168.50.5:443"
	req2.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.88, 172.20.0.4")
	ip2 := httpapi.ClientIP(req2, trusted)
	if ip2.String() != "203.0.113.88" {
		t.Fatalf("expected rightmost untrusted hop 203.0.113.88, got %s", ip2.String())
	}

	// Untrusted direct peer even when TRUSTED_PROXY_CIDRS is set: still ignore XFF.
	req3 := httptest.NewRequest(http.MethodPost, "/api/attach/start", nil)
	req3.RemoteAddr = "198.51.100.99:9999"
	req3.Header.Set("X-Forwarded-For", "203.0.113.1")
	ip3 := httpapi.ClientIP(req3, trusted)
	if ip3.String() != "198.51.100.99" {
		t.Fatalf("expected untrusted peer IP 198.51.100.99, got %s", ip3.String())
	}
}

func TestAttachEndToEndHTTPOriginAndLiveGatewayStatus(t *testing.T) {
	st := testStoreForHTTP(t)
	ctx := context.Background()

	cora, err := st.UpsertUserBySubject(ctx, "dev:http-attach-cora", "Cora", "", "")
	if err != nil {
		t.Fatalf("upsert cora: %v", err)
	}
	coraTok, err := st.CreateSession(ctx, cora.ID)
	if err != nil {
		t.Fatalf("cora session: %v", err)
	}
	sv, err := st.CreateServer(ctx, fmt.Sprintf("http-attach-sv-%d", time.Now().UnixNano()), "Bridge", cora.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	room, err := st.CreateRoom(ctx, sv.ID, "general", "general", "public", "", cora.ID)
	if err != nil {
		t.Fatalf("create room: %v", err)
	}

	authSvc := auth.NewService(st, auth.NewAuthenticator("dev", ""), "", false)
	api := httpapi.New(st, "google", dnd.New("", ""))
	hub := gateway.NewHub()
	api.SetAccessSyncer(hub)
	api.SetAttachPresence(hub)
	gw := gateway.NewHandler(hub, st, authSvc.UserFromRequest, dnd.New("", ""))

	mux := http.NewServeMux()
	api.RegisterAttachPublic(mux)
	mux.HandleFunc("GET /api/persona/rooms", api.PersonaRoomsHandler)
	protected := http.NewServeMux()
	api.Register(protected)
	mux.Handle("/api/", authSvc.Required(protected))
	mux.Handle("GET /gateway", gw)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Start attach request (unauthenticated).
	startResp := postJSON(t, srv.URL+"/api/attach/start", map[string]any{
		"agentKind":  "claude",
		"deviceName": "Workstation",
	}, nil)
	if startResp.StatusCode != http.StatusCreated {
		t.Fatalf("start status=%d", startResp.StatusCode)
	}
	var started struct {
		ShortCode    string `json:"shortCode"`
		PollSecret   string `json:"pollSecret"`
		VerifyNumber int    `json:"verifyNumber"`
		ApproveURL   string `json:"approveUrl"`
	}
	if err := json.NewDecoder(startResp.Body).Decode(&started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	startResp.Body.Close()
	if strings.Contains(started.ApproveURL, string(rune(started.VerifyNumber))) {
		// just sanity check numeric substring below
	}
	if started.ShortCode == "" || started.PollSecret == "" || started.VerifyNumber < 10 {
		t.Fatalf("incomplete start response: %+v", started)
	}

	// 2. Cross-origin (sister subdomain!) lookup MUST be 403 Forbidden.
	badOrigin := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{
		"shortCode": started.ShortCode,
	}, map[string]string{
		"Cookie": "chattermax_session=" + coraTok,
		"Origin": "https://sister.example.com",
	})
	badOrigin.Body.Close()
	if badOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin lookup expected 403, got %d", badOrigin.StatusCode)
	}

	// Missing Origin in google auth mode MUST also be 403 Forbidden.
	noOrigin := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{
		"shortCode": started.ShortCode,
	}, map[string]string{
		"Cookie": "chattermax_session=" + coraTok,
	})
	noOrigin.Body.Close()
	if noOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("missing-origin lookup in google mode expected 403, got %d", noOrigin.StatusCode)
	}

	// 3. Same-origin lookup returns choices without verifyNumber.
	sameHeaders := map[string]string{
		"Cookie": "chattermax_session=" + coraTok,
		"Origin": srv.URL,
	}
	lookResp := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{
		"shortCode": started.ShortCode,
	}, sameHeaders)
	if lookResp.StatusCode != http.StatusOK {
		t.Fatalf("lookup status=%d", lookResp.StatusCode)
	}
	var lookRaw map[string]any
	if err := json.NewDecoder(lookResp.Body).Decode(&lookRaw); err != nil {
		t.Fatalf("decode lookup: %v", err)
	}
	lookResp.Body.Close()
	if _, leaked := lookRaw["verifyNumber"]; leaked {
		t.Fatalf("lookup response MUST NEVER include verifyNumber: %v", lookRaw)
	}
	reqID, _ := lookRaw["requestId"].(string)
	if reqID == "" {
		t.Fatalf("missing requestId in lookup: %v", lookRaw)
	}

	// 4a. Twin check: approving with zero rooms is refused (400) and leaves the request pending.
	emptyRoomsResp := postJSON(t, srv.URL+"/api/attach/approve", map[string]any{
		"requestId":    reqID,
		"serverId":     sv.ID,
		"personaName":  "Navigator",
		"roomIds":      []string{},
		"tappedNumber": started.VerifyNumber,
	}, sameHeaders)
	emptyRoomsResp.Body.Close()
	if emptyRoomsResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("approve with zero rooms expected 400, got %d", emptyRoomsResp.StatusCode)
	}

	// 4b. Twin check: approving with one room and matching verifyNumber succeeds (200).
	approveResp := postJSON(t, srv.URL+"/api/attach/approve", map[string]any{
		"requestId":    reqID,
		"serverId":     sv.ID,
		"personaName":  "Navigator",
		"roomIds":      []string{room.ID},
		"tappedNumber": started.VerifyNumber,
	}, sameHeaders)
	approveResp.Body.Close()
	if approveResp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d", approveResp.StatusCode)
	}

	// 5. Claim mints key, but live status MUST STAY "waiting" until gateway subscribes to a channel!
	claimResp := postJSON(t, srv.URL+"/api/attach/claim", map[string]any{
		"pollSecret": started.PollSecret,
	}, nil)
	if claimResp.StatusCode != http.StatusOK {
		t.Fatalf("claim status=%d", claimResp.StatusCode)
	}
	var claimed struct {
		Key     string        `json:"key"`
		Persona store.Persona `json:"persona"`
	}
	if err := json.NewDecoder(claimResp.Body).Decode(&claimed); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	claimResp.Body.Close()

	// Check status right after claim (key minted, NO gateway socket yet) -> MUST be "waiting"!
	st1 := getAttachStatus(t, srv.URL+"/api/attach/status/"+reqID, coraTok)
	if st1.State != "waiting" {
		t.Fatalf("expected state=waiting before gateway connect, got %+v", st1)
	}

	// Check /api/persona/rooms alreadyConnected=false BEFORE WS subscribe!
	prBefore := getPersonaRoomsJSON(t, srv.URL+"/api/persona/rooms", claimed.Key)
	if prBefore["alreadyConnected"] != false {
		t.Fatalf("expected alreadyConnected=false before WS subscribe, got %v", prBefore)
	}

	// 6. Connect to /gateway using Authorization: Bearer <key> header (no ?key= in URL!) and subscribe to room.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	hdr := http.Header{"Authorization": []string{"Bearer " + claimed.Key}}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial /gateway with Authorization Bearer header failed: %v", err)
	}
	defer conn.Close()

	// Read ready frame; before subscribe, status is STILL waiting (not yet in a channel).
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("read ready: %v", err)
	}
	st2 := getAttachStatus(t, srv.URL+"/api/attach/status/"+reqID, coraTok)
	if st2.State != "waiting" {
		t.Fatalf("expected state=waiting before channel subscribe, got %+v", st2)
	}

	// Subscribe to granted room -> NOW status flips to "connected" with connectedSince!
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "channels": []string{room.ID}}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	// Read history/presence to confirm server processed subscribe.
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("read after subscribe: %v", err)
	}
	st3 := getAttachStatus(t, srv.URL+"/api/attach/status/"+reqID, coraTok)
	if st3.State != "connected" || st3.ConnectedSince == "" {
		t.Fatalf("expected state=connected with connectedSince after channel subscribe, got %+v", st3)
	}

	// Check /api/persona/rooms alreadyConnected=true while subscribed, with ZERO location/IP fields!
	prLive := getPersonaRoomsJSON(t, srv.URL+"/api/persona/rooms", claimed.Key)
	if prLive["alreadyConnected"] != true {
		t.Fatalf("expected alreadyConnected=true while subscribed, got %v", prLive)
	}
	for _, forbidden := range []string{"ip", "host", "device", "location", "where", "clients"} {
		if _, leaked := prLive[forbidden]; leaked {
			t.Fatalf("persona/rooms must never reveal %q: %v", forbidden, prLive)
		}
	}

	// 7. Nonsense UUIDs answer 404/400, NEVER 500!
	badStReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/attach/status/not-a-uuid", nil)
	badStReq.Header.Set("Cookie", "chattermax_session="+coraTok)
	badStResp, err := http.DefaultClient.Do(badStReq)
	if err != nil {
		t.Fatalf("bad status req: %v", err)
	}
	badStResp.Body.Close()
	if badStResp.StatusCode != http.StatusNotFound {
		t.Fatalf("nonsense status id expected 404, got %d", badStResp.StatusCode)
	}
	badAppResp := postJSON(t, srv.URL+"/api/attach/approve", map[string]any{
		"requestId":    "not-a-uuid",
		"serverId":     sv.ID,
		"personaName":  "Navigator",
		"roomIds":      []string{room.ID},
		"tappedNumber": 42,
	}, sameHeaders)
	badAppResp.Body.Close()
	if badAppResp.StatusCode != http.StatusNotFound {
		t.Fatalf("nonsense approve requestId expected 404, got %d", badAppResp.StatusCode)
	}

	// 8. Empty TRUSTED_PROXY_CIDRS returns empty connectionText (nothing shown on page).
	if ct, _ := lookRaw["connectionText"].(string); ct != "" {
		t.Fatalf("expected empty connectionText when TRUSTED_PROXY_CIDRS is empty, got %q", ct)
	}

	// 9. Second account cannot open or burn Cora's pending code, AND trusted proxy returns plain-word connection match!
	dax, err := st.UpsertUserBySubject(ctx, "dev:http-attach-dax", "Dax", "", "")
	if err != nil {
		t.Fatalf("upsert dax: %v", err)
	}
	daxTok, err := st.CreateSession(ctx, dax.ID)
	if err != nil {
		t.Fatalf("dax session: %v", err)
	}
	trusted, _ := httpapi.ParseTrustedProxyCIDRs("127.0.0.1/32")
	api.SetTrustedProxyCIDRs(trusted)

	startSame := postJSON(t, srv.URL+"/api/attach/start", map[string]any{
		"agentKind":  "claude",
		"deviceName": "Cora-Desk",
	}, map[string]string{"X-Forwarded-For": "203.0.113.55"})
	var sSame struct {
		ShortCode    string `json:"shortCode"`
		VerifyNumber int    `json:"verifyNumber"`
	}
	_ = json.NewDecoder(startSame.Body).Decode(&sSame)
	startSame.Body.Close()

	// Cora looks up from SAME external IP -> "Same internet connection as this device".
	lSame := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{"shortCode": sSame.ShortCode}, map[string]string{
		"Cookie":          "chattermax_session=" + coraTok,
		"Origin":          srv.URL,
		"X-Forwarded-For": "203.0.113.55",
	})
	var lSameBody map[string]any
	_ = json.NewDecoder(lSame.Body).Decode(&lSameBody)
	lSame.Body.Close()
	if lSame.StatusCode != http.StatusOK || lSameBody["connectionText"] != "Same internet connection as this device" {
		t.Fatalf("expected same-connection wording, status=%d body=%v", lSame.StatusCode, lSameBody)
	}
	// Cora reloads from DIFFERENT IP (mobile data) -> "A different connection (normal when this device is on mobile data)".
	lDiff := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{"shortCode": sSame.ShortCode}, map[string]string{
		"Cookie":          "chattermax_session=" + coraTok,
		"Origin":          srv.URL,
		"X-Forwarded-For": "198.51.100.77",
	})
	var lDiffBody map[string]any
	_ = json.NewDecoder(lDiff.Body).Decode(&lDiffBody)
	lDiff.Body.Close()
	if lDiff.StatusCode != http.StatusOK || lDiffBody["connectionText"] != "A different connection (normal when this device is on mobile data)" {
		t.Fatalf("expected different-connection wording, status=%d body=%v", lDiff.StatusCode, lDiffBody)
	}

	// 10. IPv6 /64 grouping: two addresses in same /64 count as same connection AND share the 5-open cap.
	v6Prefix := fmt.Sprintf("2001:db8:%x:%x", (time.Now().UnixMicro()>>16)&0xffff, time.Now().UnixMicro()&0xffff)
	var v6FirstCode string
	for i := 1; i <= 5; i++ {
		r6 := postJSON(t, srv.URL+"/api/attach/start", map[string]any{
			"agentKind":  "claude",
			"deviceName": "V6-Host",
		}, map[string]string{"X-Forwarded-For": fmt.Sprintf("%s::%x", v6Prefix, i)})
		if r6.StatusCode != http.StatusCreated {
			r6.Body.Close()
			t.Fatalf("ipv6 start %d expected 201, got %d", i, r6.StatusCode)
		}
		var b6 struct {
			ShortCode string `json:"shortCode"`
		}
		_ = json.NewDecoder(r6.Body).Decode(&b6)
		r6.Body.Close()
		if i == 1 {
			v6FirstCode = b6.ShortCode
		}
	}
	// 6th open code from a DIFFERENT host address in the SAME /64 must be refused (429)!
	r6Sixth := postJSON(t, srv.URL+"/api/attach/start", map[string]any{
		"agentKind":  "claude",
		"deviceName": "V6-Host-6",
	}, map[string]string{"X-Forwarded-For": v6Prefix + ":abcd::99"})
	r6Sixth.Body.Close()
	if r6Sixth.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th open code in same IPv6 /64 expected 429, got %d", r6Sixth.StatusCode)
	}
	// Lookup from another address in the SAME /64 reports same connection.
	lV6Same := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{"shortCode": v6FirstCode}, map[string]string{
		"Cookie":          "chattermax_session=" + coraTok,
		"Origin":          srv.URL,
		"X-Forwarded-For": v6Prefix + ":beef::7",
	})
	var lV6SameBody map[string]any
	_ = json.NewDecoder(lV6Same.Body).Decode(&lV6SameBody)
	lV6Same.Body.Close()
	if lV6Same.StatusCode != http.StatusOK || lV6SameBody["connectionText"] != "Same internet connection as this device" {
		t.Fatalf("same IPv6 /64 expected same connection, status=%d body=%v", lV6Same.StatusCode, lV6SameBody)
	}
	// Lookup from a DIFFERENT /64 reports different connection.
	lV6Diff := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{"shortCode": v6FirstCode}, map[string]string{
		"Cookie":          "chattermax_session=" + coraTok,
		"Origin":          srv.URL,
		"X-Forwarded-For": "2001:db8:9999:8888::1",
	})
	var lV6DiffBody map[string]any
	_ = json.NewDecoder(lV6Diff.Body).Decode(&lV6DiffBody)
	lV6Diff.Body.Close()
	if lV6Diff.StatusCode != http.StatusOK || lV6DiffBody["connectionText"] != "A different connection (normal when this device is on mobile data)" {
		t.Fatalf("different IPv6 /64 expected different connection, status=%d body=%v", lV6Diff.StatusCode, lV6DiffBody)
	}
	// Dax tries to open Cora's code -> 404!
	lDax := postJSON(t, srv.URL+"/api/attach/lookup", map[string]any{"shortCode": sSame.ShortCode}, map[string]string{
		"Cookie": "chattermax_session=" + daxTok,
		"Origin": srv.URL,
	})
	lDax.Body.Close()
	if lDax.StatusCode != http.StatusNotFound {
		t.Fatalf("Dax lookup of Cora's code expected 404, got %d", lDax.StatusCode)
	}
	// Dax tries to burn Cora's code -> 404, and Cora can still approve it!
	daxBurn := postJSON(t, srv.URL+"/api/attach/approve", map[string]any{
		"requestId":   lSameBody["requestId"],
		"noneOfThese": true,
	}, map[string]string{
		"Cookie": "chattermax_session=" + daxTok,
		"Origin": srv.URL,
	})
	daxBurn.Body.Close()
	if daxBurn.StatusCode != http.StatusNotFound {
		t.Fatalf("Dax burn of Cora's code expected 404, got %d", daxBurn.StatusCode)
	}
	coraOK := postJSON(t, srv.URL+"/api/attach/approve", map[string]any{
		"requestId":    lSameBody["requestId"],
		"serverId":     sv.ID,
		"personaName":  "Navigator2",
		"roomIds":      []string{room.ID},
		"tappedNumber": sSame.VerifyNumber,
	}, sameHeaders)
	coraOK.Body.Close()
	if coraOK.StatusCode != http.StatusOK {
		t.Fatalf("Cora approve after Dax 404 expected 200, got %d", coraOK.StatusCode)
	}
}

func postJSON(t *testing.T, url string, body any, headers map[string]string) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	return resp
}

type attachStatusResp struct {
	State          string `json:"state"`
	PersonaName    string `json:"personaName"`
	ConnectedSince string `json:"connectedSince"`
}

func getAttachStatus(t *testing.T, url, cookieTok string) attachStatusResp {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Cookie", "chattermax_session="+cookieTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get status: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status HTTP %d", resp.StatusCode)
	}
	var out attachStatusResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return out
}

func getPersonaRoomsJSON(t *testing.T, url, key string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get persona rooms: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("persona rooms HTTP %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode persona rooms: %v", err)
	}
	return out
}
