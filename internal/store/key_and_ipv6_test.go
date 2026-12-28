package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestPersonaKeyRequiresServerMembership(t *testing.T) {
	s, ctx := testStore(t)

	u, err := s.UpsertUserBySubject(ctx, uniq("dev:alice"), "Alice", "", "")
	if err != nil {
		t.Fatalf("ensure user: %v", err)
	}
	sv, err := s.CreateServer(ctx, uniq("garden"), "Garden", u.ID)
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	p, err := s.CreatePersona(ctx, sv.ID, u.ID, uniq("cora"), "Cora", "", "")
	if err != nil {
		t.Fatalf("create persona: %v", err)
	}
	raw, err := s.MintPersonaKey(ctx, p.ID, "main")
	if err != nil {
		t.Fatalf("issue key: %v", err)
	}

	got, kid, ok, err := s.ValidatePersonaKeyWithID(ctx, raw)
	if err != nil || !ok || got.ID != p.ID || kid == "" {
		t.Fatalf("expected valid key while owner is a member, got ok=%v kid=%q err=%v", ok, kid, err)
	}
	active, err := s.IsPersonaKeyActive(ctx, p.ID, kid)
	if err != nil || !active {
		t.Fatalf("expected IsPersonaKeyActive=true while owner is a member, got active=%v err=%v", active, err)
	}

	if _, err := s.pool.Exec(ctx, `DELETE FROM server_members WHERE server_id = $1 AND user_id = $2`, sv.ID, u.ID); err != nil {
		t.Fatalf("remove member: %v", err)
	}

	_, _, ok, err = s.ValidatePersonaKeyWithID(ctx, raw)
	if err != nil || ok {
		t.Fatalf("expected ValidatePersonaKeyWithID=false after owner leaves server, got ok=%v err=%v", ok, err)
	}
	active, err = s.IsPersonaKeyActive(ctx, p.ID, kid)
	if err != nil || active {
		t.Fatalf("expected IsPersonaKeyActive=false after owner leaves server, got active=%v err=%v", active, err)
	}
}

func TestValidatePersonaKeyReturnsErrorOnDBFault(t *testing.T) {
	s, _ := testStore(t)

	// Unknown key with live context: ok=false, err=nil.
	_, _, ok, err := s.ValidatePersonaKeyWithID(context.Background(), "cmk_does_not_exist")
	if err != nil || ok {
		t.Fatalf("unknown key should return (false, nil), got (%v, %v)", ok, err)
	}

	// Cancelled context (database fault): ok=false, err!=nil.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, ok, err = s.ValidatePersonaKeyWithID(ctx, "cmk_does_not_exist")
	if ok || err == nil {
		t.Fatalf("DB/context fault must return non-nil error (not unknown key), got ok=%v err=%v", ok, err)
	}
}

func TestAttachOpenCapGroupsIPv6By64(t *testing.T) {
	s, ctx := testStore(t)
	if _, err := s.pool.Exec(ctx, `DELETE FROM attach_requests WHERE requester_ip LIKE '2001:db8:cafe:%'`); err != nil {
		t.Fatalf("cleanup old v6 rows: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(context.Background(), `DELETE FROM attach_requests WHERE requester_ip LIKE '2001:db8:cafe:%'`)
	})

	for i := 1; i <= attachMaxOpenPerIP; i++ {
		_, err := s.CreateAttachRequest(ctx, CreateAttachInput{
			AgentKind:   "claude",
			DeviceName:  fmt.Sprintf("v6-host-%d", i),
			RequesterIP: fmt.Sprintf("2001:db8:cafe:1::%d", i),
		})
		if err != nil {
			t.Fatalf("create #%d in same /64 failed unexpectedly: %v", i, err)
		}
	}

	// Sixth open request from another interface ID in the same /64 must be capped.
	_, err := s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "v6-host-6",
		RequesterIP: "2001:db8:cafe:1::9999",
	})
	if !errors.Is(err, ErrAttachTooManyOpen) {
		t.Fatalf("expected ErrAttachTooManyOpen on 6th open code in same IPv6 /64, got %v", err)
	}

	// A different /64 is unaffected.
	_, err = s.CreateAttachRequest(ctx, CreateAttachInput{
		AgentKind:   "claude",
		DeviceName:  "v6-other-64",
		RequesterIP: "2001:db8:cafe:2::1",
	})
	if err != nil {
		t.Fatalf("different IPv6 /64 should succeed, got %v", err)
	}
}
