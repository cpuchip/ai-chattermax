package store

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestValidateSceneLimitsAndSanitization(t *testing.T) {
	basePlace := ScenePlace{Name: "chair-1", Kind: "chair", X: 100, Y: 200, W: 120, H: 120, Z: 20, Label: "Chair 1"}
	valid := SceneDefinition{
		Version: 1,
		Width:   1600,
		Height:  900,
		Layers:  []SceneLayer{{Name: "room-base", File: "", Z: 1}},
		Places:  []ScenePlace{basePlace},
	}
	if _, err := ValidateScene(valid); err != nil {
		t.Fatalf("expected valid scene, got %v", err)
	}

	cases := []struct {
		name string
		edit func(SceneDefinition) SceneDefinition
	}{
		{
			name: "version zero",
			edit: func(s SceneDefinition) SceneDefinition { s.Version = 0; return s },
		},
		{
			name: "nan width",
			edit: func(s SceneDefinition) SceneDefinition { s.Width = math.NaN(); return s },
		},
		{
			name: "inf height",
			edit: func(s SceneDefinition) SceneDefinition { s.Height = math.Inf(1); return s },
		},
		{
			name: "width too large",
			edit: func(s SceneDefinition) SceneDefinition { s.Width = SceneMaxDim + 1; return s },
		},
		{
			name: "too many layers",
			edit: func(s SceneDefinition) SceneDefinition {
				s.Layers = make([]SceneLayer, SceneMaxLayers+1)
				for i := range s.Layers {
					s.Layers[i] = SceneLayer{Name: "L" + strings.Repeat("a", i%10+1) + string(rune('A'+i%26)) + string(rune('0'+i/26)), Z: float64(i)}
				}
				return s
			},
		},
		{
			name: "too many places",
			edit: func(s SceneDefinition) SceneDefinition {
				s.Places = make([]ScenePlace, SceneMaxPlaces+1)
				for i := range s.Places {
					p := basePlace
					p.Name = "p-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
					s.Places[i] = p
				}
				return s
			},
		},
		{
			name: "duplicate layer name case-insensitive",
			edit: func(s SceneDefinition) SceneDefinition {
				s.Layers = []SceneLayer{{Name: "Floor", Z: 1}, {Name: "floor", Z: 2}}
				return s
			},
		},
		{
			name: "duplicate place name",
			edit: func(s SceneDefinition) SceneDefinition {
				s.Places = []ScenePlace{basePlace, basePlace}
				return s
			},
		},
		{
			name: "unsupported place kind",
			edit: func(s SceneDefinition) SceneDefinition {
				p := basePlace
				p.Kind = "teleporter"
				s.Places = []ScenePlace{p}
				return s
			},
		},
		{
			name: "non-finite place coord",
			edit: func(s SceneDefinition) SceneDefinition {
				p := basePlace
				p.X = math.Inf(-1)
				s.Places = []ScenePlace{p}
				return s
			},
		},
		{
			name: "long label",
			edit: func(s SceneDefinition) SceneDefinition {
				p := basePlace
				p.Label = strings.Repeat("x", SceneMaxLabel+1)
				s.Places = []ScenePlace{p}
				return s
			},
		},
		{
			name: "personaId on non-figure",
			edit: func(s SceneDefinition) SceneDefinition {
				p := basePlace
				p.PersonaID = "11111111-1111-4111-8111-111111111111"
				s.Places = []ScenePlace{p}
				return s
			},
		},
		{
			name: "unknown layer reference",
			edit: func(s SceneDefinition) SceneDefinition {
				p := basePlace
				p.Kind = "figure"
				p.Layer = "missing-layer"
				s.Places = []ScenePlace{p}
				return s
			},
		},
		{
			name: "bad layer file uuid",
			edit: func(s SceneDefinition) SceneDefinition {
				s.Layers = []SceneLayer{{Name: "bg", File: "not-a-uuid", Z: 1}}
				return s
			},
		},
		{
			name: "partial layer rect",
			edit: func(s SceneDefinition) SceneDefinition {
				x := 10.0
				s.Layers = []SceneLayer{{Name: "bg", File: "", Z: 1, X: &x}}
				return s
			},
		},
		{
			name: "bad layer when value",
			edit: func(s SceneDefinition) SceneDefinition {
				s.Layers = []SceneLayer{{Name: "bg", File: "", Z: 1, When: "sometimes"}}
				return s
			},
		},
	}

	// Optional cropped layer rect + when + outline + outside scene validate cleanly.
	lx, ly, lw, lh := 100.0, 50.0, 400.0, 300.0
	withExtras := valid
	withExtras.Layers = []SceneLayer{{Name: "hull", File: "", Z: 2, X: &lx, Y: &ly, W: &lw, H: &lh, When: "aboard", Outline: [][]float64{{100, 50}, {500, 50}, {500, 350}}}}
	withExtras.Outside = &SceneOutside{
		Width:  1600,
		Height: 900,
		Layers: []SceneLayer{{Name: "ship", File: "", Z: 1, When: "always"}},
	}
	if _, err := ValidateScene(withExtras); err != nil {
		t.Fatalf("expected valid scene with optional layer rect and outside, got %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidateScene(tc.edit(valid)); !errors.Is(err, ErrSceneInvalid) {
				t.Fatalf("case %s: got %v, want ErrSceneInvalid", tc.name, err)
			}
		})
	}
}

func TestRoomSceneLayerFilesAndMissingReasons(t *testing.T) {
	st, ctx := testStore(t)

	alice, err := st.UpsertUserBySubject(ctx, uniq("sc-a"), "Alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUserBySubject(ctx, uniq("sc-b"), "Bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sv, err := st.CreateServer(ctx, uniq("sc-sv"), "Scene Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddServerMember(ctx, sv.ID, bob.ID, "member"); err != nil {
		t.Fatal(err)
	}
	otherSv, err := st.CreateServer(ctx, uniq("sc-sv2"), "Other Server", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	roomA, err := st.CreateRoom(ctx, sv.ID, uniq("room-a"), "Room A", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	roomB, err := st.CreateRoom(ctx, sv.ID, uniq("room-b"), "Room B", "public", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	agentGood, err := st.CreatePersona(ctx, sv.ID, alice.ID, uniq("helper"), "Helper", "", "host")
	if err != nil {
		t.Fatal(err)
	}
	agentOther, err := st.CreatePersona(ctx, otherSv.ID, alice.ID, uniq("other"), "Other", "", "host")
	if err != nil {
		t.Fatal(err)
	}

	reserve := func(roomID, kind, name, mime string) Attachment {
		t.Helper()
		a, err := st.ReservePendingAttachment(ctx, PendingAttachmentInput{
			RoomID:         roomID,
			UploaderUserID: &alice.ID,
			Kind:           kind,
			Name:           name,
			MIME:           mime,
			SizeBytes:      128,
			StorageKey:     uniq("key"),
		}, AttachmentReserveLimits{})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	// 1. Unsent (pending) image in roomA must be rejected.
	pendingImg := reserve(roomA.ID, "image", "pending.png", "image/png")
	_, err = st.SetRoomScene(ctx, roomA.ID, alice.ID, SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []SceneLayer{{Name: "bg", File: pendingImg.ID, Z: 1}},
		Places: []ScenePlace{{Name: "chair-1", Kind: "chair", X: 100, Y: 100, W: 100, H: 100, Z: 10}},
	})
	if !errors.Is(err, ErrSceneInvalid) {
		t.Fatalf("unsent pending image must be rejected: got %v, want ErrSceneInvalid", err)
	}

	// 2. Sent image in roomB must be rejected for roomA.
	otherRoomImg := reserve(roomB.ID, "image", "other.png", "image/png")
	if _, err := st.InsertRoomMessageWithAttachmentsThread(ctx, roomB.ID, &alice.ID, nil, nil, nil, nil, "pic", []string{otherRoomImg.ID}, nil); err != nil {
		t.Fatal(err)
	}
	_, err = st.SetRoomScene(ctx, roomA.ID, alice.ID, SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []SceneLayer{{Name: "bg", File: otherRoomImg.ID, Z: 1}},
		Places: []ScenePlace{},
	})
	if !errors.Is(err, ErrSceneInvalid) {
		t.Fatalf("other room image must be rejected: got %v, want ErrSceneInvalid", err)
	}

	// 3. Sent non-image file in roomA must be rejected.
	sentTxt := reserve(roomA.ID, "file", "notes.txt", "text/plain")
	if _, err := st.InsertRoomMessageWithAttachmentsThread(ctx, roomA.ID, &alice.ID, nil, nil, nil, nil, "doc", []string{sentTxt.ID}, nil); err != nil {
		t.Fatal(err)
	}
	_, err = st.SetRoomScene(ctx, roomA.ID, alice.ID, SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []SceneLayer{{Name: "bg", File: sentTxt.ID, Z: 1}},
		Places: []ScenePlace{},
	})
	if !errors.Is(err, ErrSceneInvalid) {
		t.Fatalf("non-image file must be rejected: got %v, want ErrSceneInvalid", err)
	}

	// 4. Figure referencing persona in another server must be rejected.
	_, err = st.SetRoomScene(ctx, roomA.ID, alice.ID, SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []SceneLayer{{Name: "fig", File: "", Z: 5}},
		Places: []ScenePlace{{Name: "figure-1", Kind: "figure", X: 100, Y: 100, W: 80, H: 120, Z: 5, PersonaID: agentOther.ID, Layer: "fig"}},
	})
	if !errors.Is(err, ErrSceneInvalid) {
		t.Fatalf("cross-server persona figure must be rejected: got %v, want ErrSceneInvalid", err)
	}

	// 5. Two sent images in roomA succeed, HasScene becomes true, and healthy URLs use /api/files/{id}.
	sentBg := reserve(roomA.ID, "image", "room-bg.png", "image/png")
	msgBg, err := st.InsertRoomMessageWithAttachmentsThread(ctx, roomA.ID, &alice.ID, nil, nil, nil, nil, "bg", []string{sentBg.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sentFig := reserve(roomA.ID, "image", "helper.png", "image/png")
	if _, err := st.InsertRoomMessageWithAttachmentsThread(ctx, roomA.ID, &alice.ID, nil, nil, nil, nil, "fig", []string{sentFig.ID}, nil); err != nil {
		t.Fatal(err)
	}

	rec, err := st.SetRoomScene(ctx, roomA.ID, alice.ID, SceneDefinition{
		Version: 1, Width: 1600, Height: 900,
		Layers: []SceneLayer{
			{Name: "room-base", File: sentBg.ID, Z: 1},
			{Name: "helper-layer", File: sentFig.ID, Z: 18},
		},
		Places: []ScenePlace{
			{Name: "chair-1", Kind: "chair", X: 295, Y: 555, W: 270, H: 290, Z: 20, Label: "Chair 1"},
			{Name: "figure-1", Kind: "figure", X: 520, Y: 310, W: 110, H: 150, Z: 18, Label: "Helper", PersonaID: agentGood.ID, Layer: "helper-layer"},
		},
	})
	if err != nil {
		t.Fatalf("SetRoomScene valid: %v", err)
	}
	if len(rec.LayerStatuses) != 2 || rec.LayerStatuses[0].Missing || rec.LayerStatuses[0].URL != "/api/files/"+sentBg.ID {
		t.Fatalf("unexpected healthy layer statuses: %+v", rec.LayerStatuses)
	}

	rooms, err := st.ListRoomsForUser(ctx, sv.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundA, foundB := false, false
	for _, r := range rooms {
		if r.ID == roomA.ID {
			foundA = true
			if !r.HasScene {
				t.Fatalf("roomA HasScene should be true")
			}
		}
		if r.ID == roomB.ID {
			foundB = true
			if r.HasScene {
				t.Fatalf("roomB HasScene should be false")
			}
		}
	}
	if !foundA || !foundB {
		t.Fatalf("expected both rooms in ListRoomsForUser")
	}

	// 6. Deleting the message carrying sentBg marks that layer missing;
	//    owner view gets missingReason, member view gets missing=true with empty reason.
	if _, err := st.DeleteRoomMessageByUser(ctx, roomA.ID, msgBg.ID, alice.ID); err != nil {
		t.Fatalf("DeleteRoomMessageByUser: %v", err)
	}
	if _, err := st.MarkAttachmentRemoved(ctx, sentFig.ID); err != nil {
		t.Fatalf("MarkAttachmentRemoved: %v", err)
	}

	ownerRec, ok, err := st.GetRoomScene(ctx, roomA.ID, true)
	if err != nil || !ok {
		t.Fatalf("GetRoomScene owner: ok=%v err=%v", ok, err)
	}
	if !ownerRec.LayerStatuses[0].Missing || ownerRec.LayerStatuses[0].URL != "" || ownerRec.LayerStatuses[0].MissingReason == "" {
		t.Fatalf("owner should see deleted-message reason on layer 0: %+v", ownerRec.LayerStatuses[0])
	}
	if !ownerRec.LayerStatuses[1].Missing || ownerRec.LayerStatuses[1].URL != "" || ownerRec.LayerStatuses[1].MissingReason == "" {
		t.Fatalf("owner should see removed-file reason on layer 1: %+v", ownerRec.LayerStatuses[1])
	}

	memberRec, ok, err := st.GetRoomScene(ctx, roomA.ID, false)
	if err != nil || !ok {
		t.Fatalf("GetRoomScene member: ok=%v err=%v", ok, err)
	}
	for i, ls := range memberRec.LayerStatuses {
		if !ls.Missing || ls.URL != "" || ls.MissingReason != "" {
			t.Fatalf("member layer %d must be missing with empty URL and empty reason: %+v", i, ls)
		}
	}

	// 7. DeleteRoomScene clears HasScene.
	deleted, err := st.DeleteRoomScene(ctx, roomA.ID)
	if err != nil || !deleted {
		t.Fatalf("DeleteRoomScene: deleted=%v err=%v", deleted, err)
	}
	has, err := st.RoomHasScene(ctx, roomA.ID)
	if err != nil || has {
		t.Fatalf("RoomHasScene after delete: has=%v err=%v", has, err)
	}
}
