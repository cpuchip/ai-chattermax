// Package call implements channel voice, camera, and single-presenter
// screen/window calls backed by a private-network LiveKit server.
// Tickets (HS256 JWT) and the RoomService JSON control calls are implemented
// directly with the Go standard library (no external server SDK).
package call

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInvalidToken = errors.New("invalid call token")
	ErrExpiredToken = errors.New("expired call token")
)

// VideoGrant is the LiveKit "video" JWT claim subset used by channel calls.
type VideoGrant struct {
	Room                 string   `json:"room,omitempty"`
	RoomJoin             bool     `json:"roomJoin,omitempty"`
	RoomCreate           bool     `json:"roomCreate,omitempty"`
	RoomList             bool     `json:"roomList,omitempty"`
	RoomAdmin            bool     `json:"roomAdmin,omitempty"`
	CanPublish           *bool    `json:"canPublish,omitempty"`
	CanSubscribe         *bool    `json:"canSubscribe,omitempty"`
	CanPublishData       *bool    `json:"canPublishData,omitempty"`
	CanUpdateOwnMetadata *bool    `json:"canUpdateOwnMetadata,omitempty"`
	CanPublishSources    []string `json:"canPublishSources,omitempty"`
}

// Claims is the HS256 JWT payload signed for LiveKit participants and admin RPCs.
type Claims struct {
	Iss   string     `json:"iss"`
	Sub   string     `json:"sub,omitempty"`
	Name  string     `json:"name,omitempty"`
	JTI   string     `json:"jti,omitempty"`
	NBF   int64      `json:"nbf"`
	Exp   int64      `json:"exp"`
	Video VideoGrant `json:"video"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

func boolPtr(v bool) *bool { return &v }

// RandomID returns a cryptographically random hex token of n random bytes.
func RandomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// SignToken signs claims with HS256 using apiSecret.
func SignToken(apiKey, apiSecret string, claims Claims) (string, error) {
	if strings.TrimSpace(apiKey) == "" || strings.TrimSpace(apiSecret) == "" {
		return "", errors.New("call token signing credentials missing")
	}
	claims.Iss = apiKey
	headRaw, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	payRaw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	hEnc := base64.RawURLEncoding.EncodeToString(headRaw)
	pEnc := base64.RawURLEncoding.EncodeToString(payRaw)
	signingInput := hEnc + "." + pEnc
	mac := hmac.New(sha256.New, []byte(apiSecret))
	_, _ = mac.Write([]byte(signingInput))
	sigEnc := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sigEnc, nil
}

// VerifyToken validates an HS256 JWT's signature, issuer, nbf, and exp against now.
// Never includes apiSecret in returned errors.
func VerifyToken(token, apiKey, apiSecret string, now time.Time) (Claims, error) {
	var zero Claims
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return zero, ErrInvalidToken
	}
	headRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return zero, ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headRaw, &hdr); err != nil || hdr.Alg != "HS256" {
		return zero, ErrInvalidToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != sha256.Size {
		return zero, ErrInvalidToken
	}
	mac := hmac.New(sha256.New, []byte(apiSecret))
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	expected := mac.Sum(nil)
	if !hmac.Equal(sig, expected) {
		return zero, ErrInvalidToken
	}
	payRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return zero, ErrInvalidToken
	}
	var claims Claims
	if err := json.Unmarshal(payRaw, &claims); err != nil {
		return zero, ErrInvalidToken
	}
	if claims.Iss != apiKey {
		return zero, ErrInvalidToken
	}
	nowUnix := now.Unix()
	if claims.Exp <= nowUnix {
		return zero, ErrExpiredToken
	}
	if claims.NBF > nowUnix+10 {
		return zero, ErrInvalidToken
	}
	return claims, nil
}

// ParticipantToken mints a short-lived participant join ticket for a channel call.
// Screen share is intentionally omitted at join; the server grants it via UpdateParticipant.
func ParticipantToken(apiKey, apiSecret, lkRoom, userID, displayName, jti string, ttl time.Duration, now time.Time) (string, error) {
	if ttl <= 0 {
		ttl = 3 * time.Minute
	}
	if lkRoom == "" || userID == "" || jti == "" {
		return "", fmt.Errorf("missing required participant token field")
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = "Member"
	}
	return SignToken(apiKey, apiSecret, Claims{
		Sub:  userID,
		Name: displayName,
		JTI:  jti,
		NBF:  now.Add(-5 * time.Second).Unix(),
		Exp:  now.Add(ttl).Unix(),
		Video: VideoGrant{
			Room:                 lkRoom,
			RoomJoin:             true,
			CanPublish:           boolPtr(true),
			CanSubscribe:         boolPtr(true),
			CanPublishData:       boolPtr(false),
			CanUpdateOwnMetadata: boolPtr(false),
			CanPublishSources:    []string{"microphone", "camera"},
		},
	})
}

// AdminToken mints a short-lived server-to-server RoomService token.
func AdminToken(apiKey, apiSecret, lkRoom string, now time.Time) (string, error) {
	return SignToken(apiKey, apiSecret, Claims{
		Sub: "chattermax-server",
		NBF: now.Add(-5 * time.Second).Unix(),
		Exp: now.Add(60 * time.Second).Unix(),
		Video: VideoGrant{
			Room:       lkRoom,
			RoomCreate: true,
			RoomList:   true,
			RoomAdmin:  true,
		},
	})
}
