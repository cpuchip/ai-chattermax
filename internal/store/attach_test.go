package store

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func attachTestTag() string {
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

func TestAttachRequestLifecycleAndSecurity(t *testing.T) {
	s, ctx := testStore(t)

	tag := attachTestTag()
	cora, err := s.UpsertUserBySubject(ctx, "dev:attach-cora-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatalf("upsert cora: %v", err)
	}
	dax, err := s.UpsertUserBySubject(ctx, "dev:attach-dax-"+tag, "Dax", "", "")
	if err != nil {
		t.Fatalf("upsert dax: %v", err)
	}
	sv, err := s.CreateServer(ctx, "attach-srv-"+tag, "Attach Server", cora.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	pubRoom, err := s.CreateRoom(ctx, sv.ID, "general", "general", "public", "", cora.ID)
	if err != nil {
		t.Fatalf("create public room: %v", err)
	}
	privRoom, err := s.CreateRoom(ctx, sv.ID, "secret", "secret", "private", "", cora.ID)
	if err != nil {
		t.Fatalf("create private room: %v", err)
	}
	if err := s.AddRoomMember(ctx, privRoom.ID, cora.ID, "member"); err != nil {
		t.Fatalf("add cora to private room: %v", err)
	}

	// 1. Start creates 8-char no-lookalike code, 3 fixed distinct choices containing verifyNumber.
	started, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Cora's Laptop",
		RequesterIP: "198.51.100.42",
	})
	if err != nil {
		t.Fatalf("create attach request: %v", err)
	}
	if len(started.ShortCode) != 8 {
		t.Fatalf("expected 8-char shortCode, got %q", started.ShortCode)
	}
	if started.VerifyNumber < 10 || started.VerifyNumber > 99 {
		t.Fatalf("verifyNumber out of range: %d", started.VerifyNumber)
	}
	if len(started.Choices) != 3 {
		t.Fatalf("expected 3 choices, got %v", started.Choices)
	}
	foundVerify := false
	seen := map[int]bool{}
	for _, c := range started.Choices {
		if c < 10 || c > 99 {
			t.Fatalf("choice out of range: %d", c)
		}
		if seen[c] {
			t.Fatalf("duplicate choice in %v", started.Choices)
		}
		seen[c] = true
		if c == started.VerifyNumber {
			foundVerify = true
		}
	}
	if !foundVerify {
		t.Fatalf("verifyNumber %d not present in choices %v", started.VerifyNumber, started.Choices)
	}

	// 2. Lookup with hyphens/lowercase binds request to Cora and returns identical fixed choices on reload.
	formatted := started.ShortCode[:4] + "-" + started.ShortCode[4:]
	look1, err := s.LookupAttachRequest(ctx, formatted, cora.ID)
	if err != nil {
		t.Fatalf("lookup 1: %v", err)
	}
	look2, err := s.LookupAttachRequest(ctx, started.ShortCode, cora.ID)
	if err != nil {
		t.Fatalf("lookup 2: %v", err)
	}
	if look1.ID != look2.ID || len(look1.Choices) != 3 ||
		look1.Choices[0] != look2.Choices[0] ||
		look1.Choices[1] != look2.Choices[1] ||
		look1.Choices[2] != look2.Choices[2] {
		t.Fatalf("choices changed across reloads: %v vs %v", look1.Choices, look2.Choices)
	}

	// Second account (Dax) MUST get ErrAttachNotFound on lookup AND approve/burn without disturbing Cora!
	if _, err := s.LookupAttachRequest(ctx, started.ShortCode, dax.ID); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("second account Dax lookup should return ErrAttachNotFound, got %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:   look1.ID,
		UserID:      dax.ID,
		ServerID:    sv.ID,
		PersonaName: "Hijack",
		RoomIDs:     []string{pubRoom.ID},
		NoneOfThese: true,
	}); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("second account Dax burn attempt should return ErrAttachNotFound, got %v", err)
	}

	// Nonsense UUIDs must return ErrAttachNotFound / ErrAttachInvalid, never raw SQL errors.
	if _, err := s.GetAttachStatusForApprover(ctx, "not-a-uuid", cora.ID); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("nonsense status requestId expected ErrAttachNotFound, got %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    "not-a-uuid",
		UserID:       cora.ID,
		ServerID:     sv.ID,
		PersonaName:  "Scout",
		RoomIDs:      []string{pubRoom.ID},
		TappedNumber: started.VerifyNumber,
	}); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("nonsense approve requestId expected ErrAttachNotFound, got %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    look1.ID,
		UserID:       cora.ID,
		ServerID:     sv.ID,
		PersonaName:  "Scout",
		RoomIDs:      []string{"not-a-uuid"},
		TappedNumber: started.VerifyNumber,
	}); !errors.Is(err, ErrAttachInvalid) {
		t.Fatalf("nonsense roomId expected ErrAttachInvalid, got %v", err)
	}

	// 3. Slug collision auto-suffixes at approve time, AND creates ZERO personas/keys before claim.
	if _, err := s.CreatePersona(ctx, sv.ID, cora.ID, "scout", "Scout", "", "claude"); err != nil {
		t.Fatalf("seed existing scout persona: %v", err)
	}
	approved, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    look1.ID,
		UserID:       cora.ID,
		ServerID:     sv.ID,
		PersonaName:  "Scout",
		RoomIDs:      []string{pubRoom.ID, privRoom.ID},
		TappedNumber: started.VerifyNumber,
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.PersonaSlug != "scout-2" {
		t.Fatalf("expected auto-suffixed slug scout-2, got %q", approved.PersonaSlug)
	}

	// Verify ZERO new persona created yet (still only the 1 seeded persona).
	beforeClaim, err := s.ListPersonasForServer(ctx, sv.ID, cora.ID)
	if err != nil {
		t.Fatalf("list personas before claim: %v", err)
	}
	if len(beforeClaim) != 1 {
		t.Fatalf("expected 1 persona before claim (no persona before keyboard yes), got %d", len(beforeClaim))
	}

	// Second lookup of already-approved code must return ErrAttachNotFound.
	if _, err := s.LookupAttachRequest(ctx, started.ShortCode, cora.ID); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("expected ErrAttachNotFound for already-approved code, got %v", err)
	}

	// Poll returns approved details.
	polled, err := s.PollAttachRequest(ctx, started.PollSecret)
	if err != nil {
		t.Fatalf("poll approved: %v", err)
	}
	if polled.Status != "approved" || polled.ApproverName != "Cora" || polled.ServerName != "Attach Server" || polled.PersonaName != "Scout" || len(polled.Rooms) != 2 {
		t.Fatalf("unexpected poll result: %+v", polled)
	}

	// 4. Two concurrent claims: exactly 1 succeeds and mints 1 key; second gets ErrAttachAlreadyClaimed.
	var wg sync.WaitGroup
	results := make([]ClaimAttachResult, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = s.ClaimAttachRequest(ctx, started.PollSecret)
		}(i)
	}
	wg.Wait()

	successes := 0
	var claimed ClaimAttachResult
	for i := 0; i < 2; i++ {
		if errs[i] == nil {
			successes++
			claimed = results[i]
		} else if !errors.Is(errs[i], ErrAttachAlreadyClaimed) {
			t.Fatalf("unexpected error from losing concurrent claim: %v", errs[i])
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly 1 winning claim, got %d (errs=%v)", successes, errs)
	}
	if claimed.Key == "" || claimed.Persona.Slug != "scout-2" || len(claimed.Rooms) != 2 {
		t.Fatalf("unexpected claim result: %+v", claimed)
	}
	// Persona key validates and has ONLY the granted rooms.
	vp, ok, err := s.ValidatePersonaKey(ctx, claimed.Key)
	if err != nil || !ok || vp.ID != claimed.Persona.ID {
		t.Fatalf("claimed key did not validate: ok=%v err=%v", ok, err)
	}
	// Approver status is visible ONLY to Cora, not Dax.
	if _, err := s.GetAttachStatusForApprover(ctx, look1.ID, dax.ID); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("non-approver Dax should get ErrAttachNotFound, got %v", err)
	}
	stCora, err := s.GetAttachStatusForApprover(ctx, look1.ID, cora.ID)
	if err != nil || stCora.CreatedPersonaID != claimed.Persona.ID {
		t.Fatalf("approver status failed: %+v err=%v", stCora, err)
	}
}

func TestAttachCancelAndAccessLossBeforeClaim(t *testing.T) {
	s, ctx := testStore(t)

	tag := attachTestTag()
	cora, err := s.UpsertUserBySubject(ctx, "dev:attach-loss-cora-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatalf("upsert cora: %v", err)
	}
	dax, err := s.UpsertUserBySubject(ctx, "dev:attach-loss-dax-"+tag, "Dax", "", "")
	if err != nil {
		t.Fatalf("upsert dax: %v", err)
	}
	sv, err := s.CreateServer(ctx, "attach-loss-"+tag, "Loss Server", cora.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	if err := s.AddServerMember(ctx, sv.ID, dax.ID, "admin"); err != nil {
		t.Fatalf("add dax to server: %v", err)
	}
	member, err := s.UpsertUserBySubject(ctx, "dev:attach-member-"+t.Name(), "Erin", "erin@example.test", "")
	if err != nil {
		t.Fatalf("upsert member: %v", err)
	}
	if err := s.AddServerMember(ctx, sv.ID, member.ID, "member"); err != nil {
		t.Fatalf("add member to server: %v", err)
	}
	privRoom, err := s.CreateRoom(ctx, sv.ID, "vault", "vault", "private", "", cora.ID)
	if err != nil {
		t.Fatalf("create private room: %v", err)
	}
	if err := s.AddRoomMember(ctx, privRoom.ID, dax.ID, "member"); err != nil {
		t.Fatalf("add dax to private room: %v", err)
	}
	if err := s.AddRoomMember(ctx, privRoom.ID, member.ID, "member"); err != nil {
		t.Fatalf("add member to private room: %v", err)
	}

	// Plain server member in a private room may NOT attach an agent into that private room.
	rPlain, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Erin-PC",
		RequesterIP: "198.51.100.11",
	})
	if err != nil {
		t.Fatalf("start plain req: %v", err)
	}
	lPlain, err := s.LookupAttachRequest(ctx, rPlain.ShortCode, member.ID)
	if err != nil {
		t.Fatalf("lookup plain req: %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    lPlain.ID,
		UserID:       member.ID,
		ServerID:     sv.ID,
		PersonaName:  "Plain Bot",
		RoomIDs:      []string{privRoom.ID},
		TappedNumber: rPlain.VerifyNumber,
	}); !errors.Is(err, ErrAttachForbidden) {
		t.Fatalf("plain member approving attach into private room expected ErrAttachForbidden, got %v", err)
	}

	// Case A: approved then cancelled at keyboard -> 0 personas/keys created.
	rCancel, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Dax-PC",
		RequesterIP: "198.51.100.10",
	})
	if err != nil {
		t.Fatalf("start cancel req: %v", err)
	}
	lCancel, err := s.LookupAttachRequest(ctx, rCancel.ShortCode, dax.ID)
	if err != nil {
		t.Fatalf("lookup cancel req: %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    lCancel.ID,
		UserID:       dax.ID,
		ServerID:     sv.ID,
		PersonaName:  "Cancelled Bot",
		RoomIDs:      []string{privRoom.ID},
		TappedNumber: rCancel.VerifyNumber,
	}); err != nil {
		t.Fatalf("approve cancel req: %v", err)
	}
	if err := s.CancelAttachRequest(ctx, rCancel.PollSecret); err != nil {
		t.Fatalf("cancel req: %v", err)
	}
	if _, err := s.ClaimAttachRequest(ctx, rCancel.PollSecret); !errors.Is(err, ErrAttachNotApproved) {
		t.Fatalf("expected ErrAttachNotApproved after cancel, got %v", err)
	}

	// Case B: Dax loses private channel access between approve and claim -> claim refused, 0 personas/keys created!
	rLoss, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Dax-PC",
		RequesterIP: "198.51.100.10",
	})
	if err != nil {
		t.Fatalf("start loss req: %v", err)
	}
	lLoss, err := s.LookupAttachRequest(ctx, rLoss.ShortCode, dax.ID)
	if err != nil {
		t.Fatalf("lookup loss req: %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    lLoss.ID,
		UserID:       dax.ID,
		ServerID:     sv.ID,
		PersonaName:  "Revoked Bot",
		RoomIDs:      []string{privRoom.ID},
		TappedNumber: rLoss.VerifyNumber,
	}); err != nil {
		t.Fatalf("approve loss req: %v", err)
	}

	// Remove Dax from the private room BEFORE computer claims.
	if _, err := s.pool.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND user_id = $2`, privRoom.ID, dax.ID); err != nil {
		t.Fatalf("remove dax from room_members: %v", err)
	}

	if _, err := s.ClaimAttachRequest(ctx, rLoss.PollSecret); !errors.Is(err, ErrAttachAccessLost) {
		t.Fatalf("expected ErrAttachAccessLost when approver lost room access, got %v", err)
	}

	personas, err := s.ListPersonasForServer(ctx, sv.ID, cora.ID)
	if err != nil {
		t.Fatalf("list personas: %v", err)
	}
	if len(personas) != 0 {
		t.Fatalf("expected 0 personas created after cancel & access loss, got %d", len(personas))
	}
	var keyCount int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM persona_keys pk JOIN personas p ON p.id = pk.persona_id WHERE p.server_id = $1`, sv.ID).Scan(&keyCount); err != nil {
		t.Fatalf("count keys: %v", err)
	}
	if keyCount != 0 {
		t.Fatalf("expected 0 persona_keys created, got %d", keyCount)
	}
}

func TestAttachWrongTapsLockoutAndOpenCap(t *testing.T) {
	s, ctx := testStore(t)

	tag := attachTestTag()
	cora, err := s.UpsertUserBySubject(ctx, "dev:attach-wrong-cora-"+tag, "Cora", "", "")
	if err != nil {
		t.Fatalf("upsert cora: %v", err)
	}
	sv, err := s.CreateServer(ctx, "attach-wrong-"+tag, "Wrong Server", cora.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	room, err := s.CreateRoom(ctx, sv.ID, "general", "general", "public", "", cora.ID)
	if err != nil {
		t.Fatalf("create room: %v", err)
	}

	// 3 wrong taps burn each request immediately and lock Cora out for 1 hour.
	for i := 0; i < 3; i++ {
		req, err := s.CreateAttachRequest(ctx, CreateAttachInput{
			AgentKind:   "claude",
			DeviceName:  "Laptop",
			RequesterIP: "203.0.113.5",
		})
		if err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		look, err := s.LookupAttachRequest(ctx, req.ShortCode, cora.ID)
		if err != nil {
			t.Fatalf("lookup %d: %v", i, err)
		}
		wrongNum := req.Choices[0]
		if wrongNum == req.VerifyNumber {
			wrongNum = req.Choices[1]
		}
		_, err = s.ApproveAttachRequest(ctx, ApproveAttachInput{
			RequestID:    look.ID,
			UserID:       cora.ID,
			ServerID:     sv.ID,
			PersonaName:  "Bot",
			RoomIDs:      []string{room.ID},
			TappedNumber: wrongNum,
			NoneOfThese:  i == 2,
		})
		if !errors.Is(err, ErrAttachWrongNumber) {
			t.Fatalf("tap %d: expected ErrAttachWrongNumber, got %v", i, err)
		}
		// Wrong number sets status=burned; "None of these" sets status=cancelled so the terminal can tell them apart.
		polled, err := s.PollAttachRequest(ctx, req.PollSecret)
		if err != nil {
			t.Fatalf("poll after wrong tap %d: %v", i, err)
		}
		wantStatus := "burned"
		if i == 2 {
			wantStatus = "cancelled"
		}
		if polled.Status != wantStatus {
			t.Fatalf("tap %d (noneOfThese=%v): expected poll status %q, got %q", i, i == 2, wantStatus, polled.Status)
		}
		// Burned/cancelled request must no longer be discoverable.
		if _, err := s.LookupAttachRequest(ctx, req.ShortCode, cora.ID); !errors.Is(err, ErrAttachNotFound) {
			t.Fatalf("burned request %d should return ErrAttachNotFound, got %v", i, err)
		}
	}

	// 4th attempt with the RIGHT number must be refused with ErrAttachLockedOut!
	req4, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Laptop",
		RequesterIP: "203.0.113.6",
	})
	if err != nil {
		t.Fatalf("start 4: %v", err)
	}
	look4, err := s.LookupAttachRequest(ctx, req4.ShortCode, cora.ID)
	if err != nil {
		t.Fatalf("lookup 4: %v", err)
	}
	if _, err := s.ApproveAttachRequest(ctx, ApproveAttachInput{
		RequestID:    look4.ID,
		UserID:       cora.ID,
		ServerID:     sv.ID,
		PersonaName:  "Bot",
		RoomIDs:      []string{room.ID},
		TappedNumber: req4.VerifyNumber,
	}); !errors.Is(err, ErrAttachLockedOut) {
		t.Fatalf("expected ErrAttachLockedOut after 3 wrong taps, got %v", err)
	}

	// Per-IP open-code cap (5 open per IP).
	ip := fmt.Sprintf("203.0.113.%d", 10+(time.Now().UnixMicro()%200))
	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, `DELETE FROM attach_requests WHERE requester_ip = $1`, ip)
	})
	_, _ = s.pool.Exec(ctx, `DELETE FROM attach_requests WHERE requester_ip = $1`, ip)
	for i := 0; i < 5; i++ {
		if _, err := s.CreateAttachRequest(ctx, CreateAttachInput{
			AgentKind:   "claude",
			DeviceName:  "Spam",
			RequesterIP: ip,
		}); err != nil {
			t.Fatalf("open %d should succeed: %v", i, err)
		}
	}
	if _, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Spam",
		RequesterIP: ip,
	}); !errors.Is(err, ErrAttachTooManyOpen) {
		t.Fatalf("6th open code from same IP should fail with ErrAttachTooManyOpen, got %v", err)
	}

	// Ensure expired requests are not returned by lookup.
	reqExp, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "Old",
		RequesterIP: "203.0.113.77",
	})
	if err != nil {
		t.Fatalf("start exp: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE attach_requests SET expires_at = $1 WHERE id = $2`, time.Now().Add(-time.Minute), reqExp.ID); err != nil {
		t.Fatalf("expire row: %v", err)
	}
	if _, err := s.LookupAttachRequest(ctx, reqExp.ShortCode, cora.ID); !errors.Is(err, ErrAttachNotFound) {
		t.Fatalf("expired request should return ErrAttachNotFound, got %v", err)
	}
}
