package config

import (
	"testing"
)

func TestFileStoreDefaultsOffAndRejectsHalfConfigured(t *testing.T) {
	for _, k := range []string{"FILE_STORE_MODE", "FILE_STORE_DIR", "S3_ENDPOINT", "S3_BUCKET", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY", "S3_ACCESS_KEY", "S3_SECRET_KEY", "FILE_SERVER_QUOTA_BYTES"} {
		t.Setenv(k, "")
	}
	cfg := Load()
	if cfg.FileStoreEnabled() {
		t.Fatalf("expected file store OFF by default, got mode=%q", cfg.FileStoreMode)
	}
	if cfg.FileServerQuotaBytes != 5*1024*1024*1024 {
		t.Fatalf("expected 5 GB default server quota, got %d", cfg.FileServerQuotaBytes)
	}
	if cfg.FileStoreMinFreeMB != 20480 {
		t.Fatalf("expected 20480 MB (20 GB) default min free space, got %d", cfg.FileStoreMinFreeMB)
	}
	if err := cfg.ValidateFileStore(); err != nil {
		t.Fatalf("ValidateFileStore when off: %v", err)
	}

	// Halfway disk config (no FILE_STORE_DIR) must fail startup validation.
	t.Setenv("FILE_STORE_MODE", "disk")
	if err := Load().ValidateFileStore(); err == nil {
		t.Fatal("expected error for FILE_STORE_MODE=disk without FILE_STORE_DIR")
	}

	t.Setenv("FILE_STORE_DIR", "/data/files")
	if err := Load().ValidateFileStore(); err != nil {
		t.Fatalf("valid disk config failed: %v", err)
	}

	// Halfway S3 config must fail startup validation.
	t.Setenv("FILE_STORE_MODE", "s3")
	t.Setenv("S3_ENDPOINT", "https://s3.example.test")
	t.Setenv("S3_BUCKET", "chat")
	if err := Load().ValidateFileStore(); err == nil {
		t.Fatal("expected error for FILE_STORE_MODE=s3 missing credentials")
	}

	t.Setenv("S3_ACCESS_KEY_ID", "ak")
	t.Setenv("S3_SECRET_ACCESS_KEY", "sk")
	if err := Load().ValidateFileStore(); err != nil {
		t.Fatalf("valid s3 config failed: %v", err)
	}

	// Unknown mode must fail.
	t.Setenv("FILE_STORE_MODE", "memory")
	if err := Load().ValidateFileStore(); err == nil {
		t.Fatal("expected error for unknown FILE_STORE_MODE")
	}
}

func TestDNDServerIDsLoadedAndTrimmed(t *testing.T) {
	t.Setenv("DND_SERVER_IDS", "")
	if got := Load().DNDServerIDs; got != "" {
		t.Fatalf("empty DND_SERVER_IDS = %q, want empty", got)
	}
	t.Setenv("DND_SERVER_IDS", "  srv-a, srv-b  ")
	if got := Load().DNDServerIDs; got != "srv-a, srv-b" {
		t.Fatalf("trimmed DND_SERVER_IDS = %q, want %q", got, "srv-a, srv-b")
	}
}
