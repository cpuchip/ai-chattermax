// Package filestore provides a small pluggable object-storage interface for
// channel attachments, backed either by a local disk directory (for tests and
// home self-hosting) or an S3-compatible bucket (for hosted deployments).
package filestore

import (
	"context"
	"errors"
	"io"
	"strings"
)

var (
	// ErrNotFound is returned when an object key does not exist in the store.
	ErrNotFound = errors.New("file not found")
	// ErrDiskFull is returned when free disk space is below the configured floor.
	ErrDiskFull = errors.New("file store disk space low")
	// ErrInvalidKey is returned when a storage key contains unsafe path characters.
	ErrInvalidKey = errors.New("invalid storage key")
)

// Store is the minimal object-store contract used by the chat server.
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	Health(ctx context.Context) error
}

// ValidateKey ensures storage keys are flat, safe, opaque identifiers.
func ValidateKey(key string) error {
	if key == "" || len(key) > 128 {
		return ErrInvalidKey
	}
	if strings.Contains(key, "..") || strings.ContainsAny(key, `/\:`+"\x00") {
		return ErrInvalidKey
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
		if !ok {
			return ErrInvalidKey
		}
	}
	if key[0] == '.' {
		return ErrInvalidKey
	}
	return nil
}
