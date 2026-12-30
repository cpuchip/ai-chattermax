package call

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLiveKitClientRoomServiceCalls(t *testing.T) {
	const key = "lk-test-key"
	const secret = "lk-test-secret-0123456789abcdef0123456789"
	now := time.Unix(1798673000, 0)

	var mu sync.Mutex
	var methods []string
	var lastPerm ParticipantPermission

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authz := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		claims, err := VerifyToken(authz, key, secret, now)
		if err != nil || !claims.Video.RoomAdmin {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthenticated","msg":"bad token"}`))
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/twirp/livekit.RoomService/")
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()

		switch method {
		case "CreateRoom":
			var in struct {
				Name            string `json:"name"`
				MaxParticipants uint32 `json:"max_participants"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.MaxParticipants != 4 {
				t.Errorf("expected max_participants=4, got %d", in.MaxParticipants)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":             in.Name,
				"num_participants": 0,
				"creation_time":    "1798673000", // ProtoJSON encodes int64 as string
			})
		case "ListRooms":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rooms": []map[string]any{{"name": "call-r1", "num_participants": 2, "creation_time": now.Unix()}},
			})
		case "ListParticipants":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"participants": []map[string]any{
					{
						"identity": "u-alice",
						"name":     "Alice",
						"tracks":   []map[string]any{{"sid": "TR_1", "source": "SCREEN_SHARE"}},
					},
				},
			})
		case "UpdateParticipant":
			var in struct {
				Room       string                `json:"room"`
				Identity   string                `json:"identity"`
				Permission ParticipantPermission `json:"permission"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			lastPerm = in.Permission
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "RemoveParticipant":
			_, _ = w.Write([]byte(`{}`))
		case "DeleteRoom":
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","msg":"unknown"}`))
		}
	}))
	defer ts.Close()

	client := NewLiveKitClient(ts.URL, key, secret)
	client.Now = func() time.Time { return now }
	ctx := context.Background()

	rm, err := client.CreateRoom(ctx, "call-r1", 4)
	if err != nil || rm.Name != "call-r1" {
		t.Fatalf("CreateRoom: %+v err=%v", rm, err)
	}
	rooms, err := client.ListRooms(ctx)
	if err != nil || len(rooms) != 1 || rooms[0].Name != "call-r1" {
		t.Fatalf("ListRooms: %+v err=%v", rooms, err)
	}
	parts, err := client.ListParticipants(ctx, "call-r1")
	if err != nil || len(parts) != 1 || parts[0].Identity != "u-alice" {
		t.Fatalf("ListParticipants: %+v err=%v", parts, err)
	}
	if len(parts[0].Tracks) != 1 || !IsScreenShareSource(parts[0].Tracks[0].Source) {
		t.Fatalf("expected SCREEN_SHARE detection, got %+v", parts[0].Tracks)
	}
	if err := client.UpdateParticipant(ctx, "call-r1", "u-alice", ParticipantPermission{
		CanSubscribe:      true,
		CanPublish:        true,
		CanPublishData:    false,
		CanPublishSources: []string{"MICROPHONE", "CAMERA", "SCREEN_SHARE"},
	}); err != nil {
		t.Fatalf("UpdateParticipant: %v", err)
	}
	mu.Lock()
	gotSources := strings.Join(lastPerm.CanPublishSources, ",")
	mu.Unlock()
	if gotSources != "MICROPHONE,CAMERA,SCREEN_SHARE" {
		t.Fatalf("unexpected updated sources: %s", gotSources)
	}
	if err := client.RemoveParticipant(ctx, "call-r1", "u-alice"); err != nil {
		t.Fatalf("RemoveParticipant: %v", err)
	}
	if err := client.DeleteRoom(ctx, "call-r1"); err != nil {
		t.Fatalf("DeleteRoom: %v", err)
	}

	want := "CreateRoom,ListRooms,ListParticipants,UpdateParticipant,RemoveParticipant,DeleteRoom"
	if got := strings.Join(methods, ","); got != want {
		t.Fatalf("methods mismatch: got %s, want %s", got, want)
	}
}
