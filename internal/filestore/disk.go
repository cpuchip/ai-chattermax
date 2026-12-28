package filestore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DiskStore stores attachment objects as flat files in a single local directory.
type DiskStore struct {
	dir          string
	minFreeBytes uint64
	freeBytesFn  func(string) (uint64, error)
}

// NewDisk ensures dir exists and returns a DiskStore. If minFreeBytes > 0, Put
// refuses writes when available disk space falls below minFreeBytes.
func NewDisk(dir string, minFreeBytes uint64) (*DiskStore, error) {
	if dir == "" {
		return nil, errors.New("disk store dir is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve disk store dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create disk store dir: %w", err)
	}
	return &DiskStore{
		dir:          abs,
		minFreeBytes: minFreeBytes,
		freeBytesFn:  freeDiskBytes,
	}, nil
}

func (d *DiskStore) pathFor(key string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	return filepath.Join(d.dir, key), nil
}

// Put writes r atomically into the directory via a temp file + rename.
func (d *DiskStore) Put(ctx context.Context, key string, r io.Reader, size int64, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst, err := d.pathFor(key)
	if err != nil {
		return err
	}
	if d.minFreeBytes > 0 && d.freeBytesFn != nil {
		free, err := d.freeBytesFn(d.dir)
		if err == nil {
			need := d.minFreeBytes
			if size > 0 {
				need += uint64(size)
			}
			if free < need {
				return ErrDiskFull
			}
		}
	}
	tmp, err := os.CreateTemp(d.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp object: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write object: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp object: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("commit object: %w", err)
	}
	cleanup = false
	return nil
}

// Get opens an object for reading.
func (d *DiskStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := d.pathFor(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return f, nil
}

// Delete removes an object; deleting a missing key succeeds.
func (d *DiskStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := d.pathFor(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Health verifies the storage directory exists and is accessible.
func (d *DiskStore) Health(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(d.dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", d.dir)
	}
	return nil
}

// SweepTempFiles removes orphaned ".tmp-*" files older than olderThan left
// behind by an interrupted write. Returns the count removed.
func (d *DiskStore) SweepTempFiles(olderThan time.Duration) (int, error) {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().Add(-olderThan)
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(d.dir, e.Name())); err == nil || errors.Is(err, os.ErrNotExist) {
			removed++
		}
	}
	return removed, nil
}
