package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestGoogleAuthAndInvitesStore(t *testing.T) {
	st, ctx := testStore(t)

	// Setup an owner and a server.
	owner, err := st.UpsertUserBySubject(ctx, uniq("becoming:owner"), "Owner", "owner@example.test", "")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	sv, err := st.CreateServer(ctx, uniq("srv-inv"), "Invite Server", owner.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	// 1. Create invite, verify raw token is not returned on ListOpenInvites, and cancel works.
	inv1, raw1, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil || raw1 == "" || inv1.ID == "" {
		t.Fatalf("CreateInvite: inv=%+v rawLen=%d err=%v", inv1, len(raw1), err)
	}
	openList, err := st.ListOpenInvites(ctx, sv.ID)
	if err != nil || len(openList) != 1 || openList[0].ID != inv1.ID {
		t.Fatalf("ListOpenInvites: len=%d err=%v", len(openList), err)
	}
	if _, valid, err := st.InviteStatusByHash(ctx, HashInviteToken(raw1)); err != nil || !valid {
		t.Fatalf("InviteStatusByHash should be valid before revoke: valid=%v err=%v", valid, err)
	}
	if ok, err := st.RevokeInvite(ctx, sv.ID, inv1.ID); err != nil || !ok {
		t.Fatalf("RevokeInvite: ok=%v err=%v", ok, err)
	}
	if _, valid, err := st.InviteStatusByHash(ctx, HashInviteToken(raw1)); err != nil || valid {
		t.Fatalf("revoked invite must not be valid: valid=%v err=%v", valid, err)
	}

	// 2. Failed user insert inside tx leaves the invite usable (atomic rollback).
	_, rawRollback, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite rollback: %v", err)
	}
	boom := errors.New("simulated insert failure")
	_, err = st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:             uniq("sub-rb"),
		Email:           "rollback@example.test",
		DisplayName:     "Rollback User",
		InviteTokenHash: HashInviteToken(rawRollback),
		TestBeforeInsertUser: func(context.Context) error {
			return boom
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected simulated failure, got %v", err)
	}
	if _, valid, err := st.InviteStatusByHash(ctx, HashInviteToken(rawRollback)); err != nil || !valid {
		t.Fatalf("invite must stay usable after failed insert rollback: valid=%v err=%v", valid, err)
	}

	// Now redeem that same invite cleanly.
	resOK, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:             uniq("sub-rb-ok"),
		Email:           "rollback@example.test",
		DisplayName:     "Rollback User",
		InviteTokenHash: HashInviteToken(rawRollback),
	})
	if err != nil || !resOK.Created || !resOK.InviteConsumed || resOK.JoinedServerID != sv.ID {
		t.Fatalf("redeem after rollback: res=%+v err=%v", resOK, err)
	}

	// 3. Two concurrent redemptions racing on ONE invite: strictly 1 succeeds, 1 gets ErrInviteInvalid.
	_, rawRace, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite race: %v", err)
	}
	raceHash := HashInviteToken(rawRace)
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	results := make([]GoogleLoginResult, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = st.ResolveGoogleLogin(ctx, GoogleLoginInput{
				Sub:             uniq(fmt.Sprintf("sub-race-%d", idx)),
				Email:           uniq(fmt.Sprintf("racer-%d", idx)) + "@example.test",
				DisplayName:     fmt.Sprintf("Racer %d", idx),
				InviteTokenHash: raceHash,
			})
		}(i)
	}
	close(start)
	wg.Wait()
	succeeded := 0
	refused := 0
	for i := 0; i < 2; i++ {
		if errs[i] == nil && results[i].Created {
			succeeded++
		} else if errors.Is(errs[i], ErrInviteInvalid) {
			refused++
		} else {
			t.Fatalf("unexpected race outcome[%d]: res=%+v err=%v", i, results[i], errs[i])
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("race on one invite: expected 1 success + 1 ErrInviteInvalid, got %d success + %d refused", succeeded, refused)
	}

	// 4. Existing becoming:<id> user:
	//    (a) unlisted email is NOT auto-linked; returns UnlistedBecomingID, refuses without invite, creates NEW user with invite.
	unlistedEmail := uniq("unlisted") + "@example.test"
	oldUnlisted, err := st.UpsertUserBySubject(ctx, uniq("becoming:unlisted"), "Old Unlisted", unlistedEmail, "")
	if err != nil {
		t.Fatalf("create unlisted becoming: %v", err)
	}
	resUnlistedNoInv, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:               uniq("sub-unlisted"),
		Email:             unlistedEmail,
		DisplayName:       "New Unlisted",
		AllowBecomingLink: map[string]bool{}, // empty by default
	})
	if !errors.Is(err, ErrInviteRequired) || resUnlistedNoInv.UnlistedBecomingID != oldUnlisted.ID {
		t.Fatalf("unlisted becoming without invite: res=%+v err=%v", resUnlistedNoInv, err)
	}
	_, rawUnlisted, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite unlisted: %v", err)
	}
	resUnlistedWithInv, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:               uniq("sub-unlisted-inv"),
		Email:             unlistedEmail,
		DisplayName:       "New Unlisted",
		InviteTokenHash:   HashInviteToken(rawUnlisted),
		AllowBecomingLink: map[string]bool{},
	})
	if err != nil || !resUnlistedWithInv.Created || resUnlistedWithInv.User.ID == oldUnlisted.ID || resUnlistedWithInv.UnlistedBecomingID != oldUnlisted.ID {
		t.Fatalf("unlisted becoming with invite must create brand-new account: old=%s res=%+v err=%v", oldUnlisted.ID, resUnlistedWithInv, err)
	}

	//    (b) listed email links ONCE to becoming:<id>, and a SECOND Google sub with that same email CANNOT take it over.
	listedEmail := uniq("listed") + "@example.test"
	oldListed, err := st.UpsertUserBySubject(ctx, uniq("becoming:listed"), "Old Listed", listedEmail, "")
	if err != nil {
		t.Fatalf("create listed becoming: %v", err)
	}
	sub1 := uniq("sub-first")
	resLink, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:               sub1,
		Email:             listedEmail,
		DisplayName:       "Old Listed",
		AllowBecomingLink: map[string]bool{listedEmail: true},
	})
	if err != nil || !resLink.LinkedBecoming || resLink.User.ID != oldListed.ID {
		t.Fatalf("listed becoming link failed: old=%s res=%+v err=%v", oldListed.ID, resLink, err)
	}
	// Second Google account (sub2) with the SAME email (even while still in AllowBecomingLink!) MUST NOT take over oldListed.
	sub2 := uniq("sub-second")
	_, err = st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:               sub2,
		Email:             listedEmail,
		DisplayName:       "Attacker",
		AllowBecomingLink: map[string]bool{listedEmail: true},
	})
	if !errors.Is(err, ErrInviteRequired) {
		t.Fatalf("second Google sub with already-linked email must be refused (ErrInviteRequired), got %v", err)
	}

	// 5. Existing user opening an invite:
	//    - Not yet a member -> consumes invite atomically and joins server.
	//    - Already a member -> leaves invite UNUSED and signs in.
	_, rawExistJoin, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite existJoin: %v", err)
	}
	resJoin, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:             sub1,
		Email:           listedEmail,
		DisplayName:     "Old Listed",
		InviteTokenHash: HashInviteToken(rawExistJoin),
	})
	if err != nil || !resJoin.InviteConsumed || resJoin.JoinedServerID != sv.ID || resJoin.User.ID != oldListed.ID {
		t.Fatalf("existing non-member must consume invite and join: res=%+v err=%v", resJoin, err)
	}
	if _, ok, _ := st.ServerRole(ctx, sv.ID, oldListed.ID); !ok {
		t.Fatal("existing user should now be a member of invited server")
	}

	// Already a member -> opening another invite leaves it UNUSED!
	_, rawAlreadyMem, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite alreadyMem: %v", err)
	}
	resAlready, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:             sub1,
		Email:           listedEmail,
		DisplayName:     "Old Listed",
		InviteTokenHash: HashInviteToken(rawAlreadyMem),
	})
	if err != nil || resAlready.InviteConsumed || resAlready.User.ID != oldListed.ID {
		t.Fatalf("existing member must leave invite unused: res=%+v err=%v", resAlready, err)
	}
	if _, valid, err := st.InviteStatusByHash(ctx, HashInviteToken(rawAlreadyMem)); err != nil || !valid {
		t.Fatalf("invite opened by existing member must stay valid/unused: valid=%v err=%v", valid, err)
	}

	// 6. Expired invite is refused (ErrInviteInvalid) and shows invalid on read-only status check.
	expInv, rawExp, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite expired: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `UPDATE invites SET expires_at = now() - interval '1 second' WHERE id = $1`, expInv.ID); err != nil {
		t.Fatalf("expire invite: %v", err)
	}
	if _, valid, err := st.InviteStatusByHash(ctx, HashInviteToken(rawExp)); err != nil || valid {
		t.Fatalf("expired invite must not be valid: valid=%v err=%v", valid, err)
	}
	if _, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:             uniq("sub-exp-inv"),
		Email:           uniq("exp") + "@example.test",
		DisplayName:     "Late Comer",
		InviteTokenHash: HashInviteToken(rawExp),
	}); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expired invite must fail with ErrInviteInvalid, got %v", err)
	}

	// 7. Two old becoming accounts sharing the same UNLISTED email: MUST NOT fail as ambiguous;
	//    must proceed to the invite step and create a brand-new account.
	dupUnlistedEmail := uniq("dup-unlisted") + "@example.test"
	oldDup1, err := st.UpsertUserBySubject(ctx, uniq("becoming:dup1"), "Dup One", dupUnlistedEmail, "")
	if err != nil {
		t.Fatalf("seed dup1: %v", err)
	}
	oldDup2, err := st.UpsertUserBySubject(ctx, uniq("becoming:dup2"), "Dup Two", dupUnlistedEmail, "")
	if err != nil {
		t.Fatalf("seed dup2: %v", err)
	}
	_, rawDupInv, err := st.CreateInvite(ctx, sv.ID, owner.ID, time.Hour)
	if err != nil {
		t.Fatalf("CreateInvite dup: %v", err)
	}
	resDupUnlisted, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:               uniq("sub-dup-unlisted"),
		Email:             dupUnlistedEmail,
		DisplayName:       "Fresh User",
		InviteTokenHash:   HashInviteToken(rawDupInv),
		AllowBecomingLink: map[string]bool{}, // unlisted!
	})
	if err != nil || !resDupUnlisted.Created || resDupUnlisted.User.ID == oldDup1.ID || resDupUnlisted.User.ID == oldDup2.ID {
		t.Fatalf("two old accounts with unlisted email must proceed to invite and create new user: res=%+v err=%v", resDupUnlisted, err)
	}
	// When the duplicate email IS listed, it must still refuse as ErrAmbiguousBecomingEmail.
	if _, err := st.ResolveGoogleLogin(ctx, GoogleLoginInput{
		Sub:               uniq("sub-dup-listed"),
		Email:             dupUnlistedEmail,
		DisplayName:       "Ambiguous Listed",
		AllowBecomingLink: map[string]bool{dupUnlistedEmail: true},
	}); !errors.Is(err, ErrAmbiguousBecomingEmail) {
		t.Fatalf("two old accounts with listed email must return ErrAmbiguousBecomingEmail, got %v", err)
	}
}
