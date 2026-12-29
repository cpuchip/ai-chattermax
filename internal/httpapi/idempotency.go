package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/cpuchip/ai-chattermax/internal/store"
)

type idempotencyRunner interface {
	RunIdempotent(
		ctx context.Context,
		spec store.IdempotencySpec,
		fn func(txCtx context.Context) (int, any, error),
	) (store.IdempotencyResult, error)
}

func readIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := r.Header.Get("Idempotency-Key")
	key, err := store.ValidateIdempotencyKey(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return "", false
	}
	return key, true
}

func writeIdempotencyErr(w http.ResponseWriter, err error) bool {
	if errors.Is(err, store.ErrIdempotencyInvalid) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return true
	}
	if errors.Is(err, store.ErrIdempotencyConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": err.Error(),
			"code":  "idempotency_conflict",
		})
		return true
	}
	return false
}

func writeRawJSON(w http.ResponseWriter, status int, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
