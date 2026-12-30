package call

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestParticipantTokenSignAndVerify(t *testing.T) {
	now := time.Unix(1798673000, 0)
	key := "call-key-1"
	secret := "super-secret-value-that-must-not-leak-0123456789"

	tok, err := ParticipantToken(key, secret, "call-room-1", "u-alice", "Alice", "jti-123", 3*time.Minute, now)
	if err != nil {
		t.Fatalf("ParticipantToken: %v", err)
	}

	claims, err := VerifyToken(tok, key, secret, now)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	if claims.Iss != key || claims.Sub != "u-alice" || claims.Name != "Alice" || claims.JTI != "jti-123" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.Video.Room != "call-room-1" || !claims.Video.RoomJoin {
		t.Fatalf("unexpected video grant: %+v", claims.Video)
	}
	if claims.Video.CanPublishData == nil || *claims.Video.CanPublishData {
		t.Fatalf("expected canPublishData=false, got %+v", claims.Video.CanPublishData)
	}
	if claims.Video.CanUpdateOwnMetadata == nil || *claims.Video.CanUpdateOwnMetadata {
		t.Fatalf("expected canUpdateOwnMetadata=false, got %+v", claims.Video.CanUpdateOwnMetadata)
	}
	if len(claims.Video.CanPublishSources) != 2 || claims.Video.CanPublishSources[0] != "microphone" || claims.Video.CanPublishSources[1] != "camera" {
		t.Fatalf("expected microphone+camera only at join (no screen_share), got %v", claims.Video.CanPublishSources)
	}

	// Wrong secret rejected, and secret never leaks into error string.
	_, err = VerifyToken(tok, key, "wrong-secret-0123456789", now)
	if err == nil {
		t.Fatalf("expected wrong secret to fail")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "wrong-secret") {
		t.Fatalf("error leaked secret: %v", err)
	}

	// Wrong issuer rejected.
	if _, err := VerifyToken(tok, "other-key", secret, now); err == nil {
		t.Fatalf("expected wrong issuer to fail")
	}

	// Expired token rejected.
	if _, err := VerifyToken(tok, key, secret, now.Add(4*time.Minute)); err != ErrExpiredToken {
		t.Fatalf("expected ErrExpiredToken, got %v", err)
	}

	// Tampered payload rejected.
	parts := strings.Split(tok, ".")
	badPay := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"call-key-1","sub":"u-bob","exp":1898673000}`))
	if _, err := VerifyToken(parts[0]+"."+badPay+"."+parts[2], key, secret, now); err == nil {
		t.Fatalf("expected tampered payload to fail")
	}

	// alg:none rejected.
	noneHdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	if _, err := VerifyToken(noneHdr+"."+parts[1]+"."+parts[2], key, secret, now); err == nil {
		t.Fatalf("expected alg:none to fail")
	}
}
