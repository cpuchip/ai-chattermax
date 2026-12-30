package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cpuchip/ai-chattermax/internal/auth"
	"github.com/cpuchip/ai-chattermax/internal/store"
)

// CardBroadcaster pushes room-scoped card updates and committed wake notices.
type CardBroadcaster interface {
	BroadcastCardChanged(roomID string, humanCard store.CardView, personaCard *store.CardView, extraHumanUserIDs []string)
	BroadcastRoomMessage(roomID string, msg store.Message, addressed []string)
	SendNotification(userID string, n store.Notification)
}

func (a *API) broadcastCardChanged(ctx context.Context, roomID string, humanCard store.CardView, personaCard *store.CardView) {
	if a.cardBroadcaster == nil {
		return
	}
	extraUsers := a.store.CardBroadcastUserIDs(ctx, roomID, humanCard)
	a.cardBroadcaster.BroadcastCardChanged(roomID, humanCard, personaCard, extraUsers)
}

// SetCardBroadcaster attaches the live gateway hub for card events.
func (a *API) SetCardBroadcaster(b CardBroadcaster) {
	a.cardBroadcaster = b
}

// SetCardUserResolver attaches cookie session lookup for routes registered on
// the root mux that must distinguish persona keys (403) from signed-out (401).
func (a *API) SetCardUserResolver(fn func(*http.Request) (store.User, bool)) {
	a.cardUserResolver = fn
}

func (a *API) personaFromCardReq(w http.ResponseWriter, r *http.Request) (store.Persona, bool) {
	// New routes accept the persona key strictly via Authorization header, never ?key=.
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authHdr, "Bearer ") {
		writeErr(w, http.StatusUnauthorized, "missing persona key header")
		return store.Persona{}, false
	}
	key := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
	if key == "" {
		writeErr(w, http.StatusUnauthorized, "missing persona key")
		return store.Persona{}, false
	}
	p, ok, err := a.store.ValidatePersonaKey(r.Context(), key)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "service temporarily unavailable")
		return store.Persona{}, false
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "invalid persona key")
		return store.Persona{}, false
	}
	return p, true
}

// personaForWrite authenticates a persona key for an HTTP write route and
// refuses paused personas so no HTTP endpoint can bypass an active pause.
func (a *API) personaForWrite(w http.ResponseWriter, r *http.Request) (store.Persona, bool) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return store.Persona{}, false
	}
	if p.Paused {
		writeErr(w, http.StatusForbidden, "this agent is paused")
		return store.Persona{}, false
	}
	return p, true
}

func (a *API) humanCookieForCardAction(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	if !allowedMutationOrigin(a.authMode, r) {
		writeErr(w, http.StatusForbidden, "origin not allowed")
		return store.User{}, false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.URL.Query().Get("key")) != "" {
		writeErr(w, http.StatusForbidden, "only a signed-in person can answer a card")
		return store.User{}, false
	}
	if u, ok := auth.UserFrom(r.Context()); ok && u.ID != "" {
		return u, true
	}
	if a.cardUserResolver != nil {
		if u, ok := a.cardUserResolver(r); ok && u.ID != "" {
			return u, true
		}
	}
	writeErr(w, http.StatusUnauthorized, "sign in to answer a card")
	return store.User{}, false
}

// ListRoomCards returns cards for a room the signed-in user can read.
func (a *API) listRoomCards(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	roomID := r.PathValue("id")
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	cards, err := a.store.ListCardsForUser(r.Context(), u.ID, roomID, limit)
	if errors.Is(err, store.ErrCardNotFound) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load cards")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"cards": cards})
}

// GetCard returns one card visible to the signed-in user.
func (a *API) getCard(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	card, err := a.store.GetCardForUser(r.Context(), u.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrCardNotFound) {
		writeErr(w, http.StatusNotFound, "card not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load card")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, card)
}

// AnswerCardHandler handles POST /api/cards/{id}/answer (cookie session only).
func (a *API) AnswerCardHandler(w http.ResponseWriter, r *http.Request) {
	u, ok := a.humanCookieForCardAction(w, r)
	if !ok {
		return
	}
	var in struct {
		Rev          int     `json:"rev"`
		Choice       string  `json:"choice"`
		Note         string  `json:"note"`
		SeenAnswerAt *string `json:"seenAnswerAt"`
	}
	if !decode(w, r, &in) {
		return
	}
	card, err := a.store.AnswerCardWithSeen(r.Context(), u.ID, r.PathValue("id"), in.Rev, in.Choice, in.Note, in.SeenAnswerAt)
	switch {
	case errors.Is(err, store.ErrCardNotFound):
		writeErr(w, http.StatusNotFound, "card not found")
		return
	case errors.Is(err, store.ErrCardForbidden):
		writeErr(w, http.StatusForbidden, "this card is not waiting on you")
		return
	case errors.Is(err, store.ErrCardAnswerChanged):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardAnswerChanged.Error(),
			"code":  "answer_changed",
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardStaleRev):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardStaleRev.Error(),
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardLocked):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardLocked.Error(),
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardBadInput):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save answer")
		return
	}
	// Never send pending/partial taps to persona sockets.
	a.broadcastCardChanged(r.Context(), card.RoomID, card, nil)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, card)
}

// UndoCardAnswerHandler handles DELETE /api/cards/{id}/answer (cookie session only).
func (a *API) UndoCardAnswerHandler(w http.ResponseWriter, r *http.Request) {
	u, ok := a.humanCookieForCardAction(w, r)
	if !ok {
		return
	}
	rev := 0
	checkRev := false
	var seenAnswerAt *string
	if r.URL.Query().Has("seenAnswerAt") {
		v := r.URL.Query().Get("seenAnswerAt")
		seenAnswerAt = &v
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("rev")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid rev")
			return
		}
		rev, checkRev = n, true
	} else if raw := strings.TrimSpace(r.URL.Query().Get("version")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid version")
			return
		}
		rev, checkRev = n, true
	}
	if r.Body != nil && r.ContentLength != 0 {
		var in struct {
			Rev          *int    `json:"rev"`
			Version      *int    `json:"version"`
			SeenAnswerAt *string `json:"seenAnswerAt"`
		}
		if !decode(w, r, &in) {
			return
		}
		if !checkRev {
			if in.Rev != nil {
				rev, checkRev = *in.Rev, true
			} else if in.Version != nil {
				rev, checkRev = *in.Version, true
			}
		}
		if seenAnswerAt == nil && in.SeenAnswerAt != nil {
			seenAnswerAt = in.SeenAnswerAt
		}
	}
	card, err := a.store.UndoCardAnswerWithCheck(r.Context(), u.ID, r.PathValue("id"), rev, checkRev, seenAnswerAt)
	switch {
	case errors.Is(err, store.ErrCardNotFound):
		writeErr(w, http.StatusNotFound, "card not found")
		return
	case errors.Is(err, store.ErrCardForbidden):
		writeErr(w, http.StatusForbidden, "this card is not waiting on you")
		return
	case errors.Is(err, store.ErrCardAnswerChanged):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardAnswerChanged.Error(),
			"code":  "answer_changed",
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardUndoReloadRequired):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardUndoReloadRequired.Error(),
			"code":  "answer_changed",
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardStaleRev):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardStaleRev.Error(),
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardLocked):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "this card was withdrawn and cannot be changed",
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardUndoExpired):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardUndoExpired.Error(),
			"card":  card,
		})
		return
	case errors.Is(err, store.ErrCardNoAnswer):
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": store.ErrCardNoAnswer.Error(),
			"card":  card,
		})
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not undo answer")
		return
	}
	// Never leak undo activity to persona sockets.
	a.broadcastCardChanged(r.Context(), card.RoomID, card, nil)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, card)
}

// PersonaCreateCardHandler handles POST /api/persona/cards.
func (a *API) PersonaCreateCardHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	idemKey, ok := readIdempotencyKey(w, r)
	if !ok {
		return
	}
	var in struct {
		RoomID       string              `json:"roomId"`
		Kind         string              `json:"kind"`
		Title        string              `json:"title"`
		Text         string              `json:"text"`
		Choices      []string                         `json:"choices"`
		ChoicePieces map[string]store.CardChoicePiece `json:"choicePieces"`
		Suggest      string                           `json:"suggest"`
		Against      string                           `json:"against"`
		WaitingOn    []string                         `json:"waitingOn"`
		WaitingOnIDs []string                         `json:"waitingOnIds"`
		Level        string              `json:"level"`
		Stopped      string              `json:"stopped"`
		Piece        *store.CardPieceRef `json:"piece"`
	}
	if !decode(w, r, &in) {
		return
	}
	var hv, pv store.CardView
	var notifs []store.CreatedNotification
	res, err := a.store.RunIdempotent(r.Context(), store.IdempotencySpec{
		ActorKind:   "persona",
		ActorID:     p.ID,
		OpKind:      "card.create",
		Key:         idemKey,
		RequestHash: store.CanonicalRequestHash("card.create", in),
	}, func(txCtx context.Context) (int, []string, error) {
		h, pvOut, n, err := a.store.CreateCardWithNotifications(txCtx, p, store.CreateCardInput{
			RoomID:       in.RoomID,
			Kind:         in.Kind,
			Title:        in.Title,
			Text:         in.Text,
			Choices:      in.Choices,
			ChoicePieces: in.ChoicePieces,
			Suggest:      in.Suggest,
			Against:      in.Against,
			WaitingOn:    in.WaitingOn,
			WaitingOnIDs: in.WaitingOnIDs,
			Level:        in.Level,
			Stopped:      in.Stopped,
			Piece:        in.Piece,
		})
		if err != nil {
			return 0, nil, err
		}
		hv = h
		pv = pvOut
		notifs = n
		return http.StatusCreated, []string{pvOut.ID}, nil
	})
	if err != nil {
		if writeIdempotencyErr(w, err) {
			return
		}
	}
	switch {
	case store.IsAgentWriteRefusal(err):
		writeErr(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, store.ErrCardForbidden):
		writeErr(w, http.StatusForbidden, "this agent is not allowed in that room")
		return
	case errors.Is(err, store.ErrCardRateLimited):
		writeErr(w, http.StatusTooManyRequests, err.Error())
		return
	case errors.Is(err, store.ErrCardBadInput):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not create card")
		return
	}
	if res.Replayed {
		if len(res.ResourceIDs) == 0 {
			writeErr(w, http.StatusNotFound, "card not found")
			return
		}
		fresh, gerr := a.store.GetCardForPersona(r.Context(), p.ID, res.ResourceIDs[0])
		if errors.Is(gerr, store.ErrCardNotFound) {
			writeErr(w, http.StatusNotFound, "card not found")
			return
		}
		if gerr != nil {
			writeErr(w, http.StatusInternalServerError, "could not load card")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, res.StatusCode, fresh)
		return
	}
	if a.cardBroadcaster != nil {
		a.broadcastCardChanged(r.Context(), hv.RoomID, hv, &pv)
		for _, cn := range notifs {
			a.cardBroadcaster.SendNotification(cn.UserID, cn.Notification)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, res.StatusCode, pv)
}

// PersonaUpdateCardHandler handles PATCH /api/persona/cards/{id}.
func (a *API) PersonaUpdateCardHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaForWrite(w, r)
	if !ok {
		return
	}
	var in struct {
		Title    *string             `json:"title"`
		Text     *string             `json:"text"`
		Choices  []string            `json:"choices"`
		Suggest  *string             `json:"suggest"`
		Against  *string             `json:"against"`
		Level    *string             `json:"level"`
		Stopped  *string             `json:"stopped"`
		Withdraw bool                `json:"withdraw"`
		Piece    *store.CardPieceRef `json:"piece"`
	}
	if !decode(w, r, &in) {
		return
	}
	hv, pv, err := a.store.UpdateCard(r.Context(), p.ID, r.PathValue("id"), store.UpdateCardInput{
		Title:    in.Title,
		Text:     in.Text,
		Choices:  in.Choices,
		Suggest:  in.Suggest,
		Against:  in.Against,
		Level:    in.Level,
		Stopped:  in.Stopped,
		Withdraw: in.Withdraw,
		Piece:    in.Piece,
	})
	switch {
	case store.IsAgentWriteRefusal(err):
		writeErr(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, store.ErrCardNotFound):
		writeErr(w, http.StatusNotFound, "card not found")
		return
	case errors.Is(err, store.ErrCardAnswering):
		writeErr(w, http.StatusConflict, store.ErrCardAnswering.Error())
		return
	case errors.Is(err, store.ErrCardLocked):
		writeErr(w, http.StatusConflict, store.ErrCardLocked.Error())
		return
	case errors.Is(err, store.ErrCardBadInput):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not update card")
		return
	}
	a.broadcastCardChanged(r.Context(), hv.RoomID, hv, &pv)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, pv)
}

// PersonaListCardsHandler handles GET /api/persona/cards.
func (a *API) PersonaListCardsHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	roomID := strings.TrimSpace(r.URL.Query().Get("roomId"))
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	cards, err := a.store.ListCardsForPersona(r.Context(), p.ID, roomID, limit)
	if errors.Is(err, store.ErrCardNotFound) {
		writeErr(w, http.StatusNotFound, "room not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load cards")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"cards": cards})
}

// PersonaGetCardHandler handles GET /api/persona/cards/{id}.
func (a *API) PersonaGetCardHandler(w http.ResponseWriter, r *http.Request) {
	p, ok := a.personaFromCardReq(w, r)
	if !ok {
		return
	}
	card, err := a.store.GetCardForPersona(r.Context(), p.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrCardNotFound) {
		writeErr(w, http.StatusNotFound, "card not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not load card")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, card)
}

// BroadcastCardWakes emits the server-authored wake messages and finalized
// card.changed frames after RunCardWakePass commits.
func (a *API) BroadcastCardWakes(ctx context.Context, results []store.CardWakeResult) {
	if a.cardBroadcaster == nil || len(results) == 0 {
		return
	}
	for _, res := range results {
		if res.WakeMessage != nil {
			a.cardBroadcaster.BroadcastRoomMessage(res.RoomID, *res.WakeMessage, []string{res.PersonaID})
		}
		pc := res.PersonaCard
		a.broadcastCardChanged(ctx, res.RoomID, res.HumanCard, &pc)
	}
}
