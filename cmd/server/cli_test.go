package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCLIArgsRejectUnknownBeforeServerStart(t *testing.T) {
	var out, errBuf bytes.Buffer
	if handled, code := handleCLIArgs(nil, &out, &errBuf); handled || code != 0 {
		t.Fatalf("empty args: handled=%v code=%d, want false,0", handled, code)
	}

	// Any unexpected word or flag must fail immediately with exit code 2 before config/DB.
	for _, bad := range [][]string{
		{"unknown"},
		{"--version"},
		{"-h"},
		{"call-counts"},
		{"call-counts", "extra"},
		{"status"},
	} {
		out.Reset()
		errBuf.Reset()
		handled, code := handleCLIArgs(bad, &out, &errBuf)
		if !handled || code != 2 {
			t.Fatalf("args %v: handled=%v code=%d, want handled=true code=2", bad, handled, code)
		}
		if out.Len() != 0 || !strings.Contains(errBuf.String(), "unknown command") {
			t.Fatalf("args %v: out=%q err=%q", bad, out.String(), errBuf.String())
		}
	}
}

func TestServerBinaryUnknownWordExitsBeforeConfigAndDB(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "chattermax-test-bin")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	// 1. Even with a broken DATABASE_URL, an unknown CLI word exits 2 immediately before config/DB.
	for _, args := range [][]string{
		{"unknown"},
		{"call-counts"},
		{"--version"},
	} {
		runCtx, runCancel := context.WithTimeout(context.Background(), 3*time.Second)
		cmd := exec.CommandContext(runCtx, bin, args...)
		cmd.Env = append(os.Environ(), "DATABASE_URL=postgres://127.0.0.1:1/never")
		var out, errBuf bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		err := cmd.Run()
		runCancel()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
			t.Fatalf("args %v: err=%v stdout=%q stderr=%q, want exit code 2", args, err, out.String(), errBuf.String())
		}
		if out.Len() != 0 || !strings.Contains(errBuf.String(), "unknown command") {
			t.Fatalf("args %v: stdout=%q stderr=%q", args, out.String(), errBuf.String())
		}
	}

	// 2. When CHATTERMAX_TEST_DSN is available, verify a fresh database stays completely empty.
	baseDSN := os.Getenv("CHATTERMAX_TEST_DSN")
	if baseDSN == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminConn, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatalf("connect base dsn: %v", err)
	}
	defer adminConn.Close(ctx)

	freshDB := fmt.Sprintf("cm_cli_empty_%d", time.Now().UnixNano())
	if _, err := adminConn.Exec(ctx, "CREATE DATABASE "+freshDB); err != nil {
		t.Fatalf("create fresh db: %v", err)
	}
	defer func() {
		_, _ = adminConn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+freshDB+" WITH (FORCE)")
	}()

	cfg, err := pgx.ParseConfig(baseDSN)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	freshDSN := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable",
		cfg.User, cfg.Password, cfg.Host, cfg.Port, freshDB)

	cmd := exec.Command(bin, "call-counts")
	cmd.Env = append(os.Environ(), "DATABASE_URL="+freshDSN)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err = cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("fresh DB run: err=%v stdout=%q stderr=%q, want exit 2", err, out.String(), errBuf.String())
	}

	freshConn, err := pgx.Connect(ctx, freshDSN)
	if err != nil {
		t.Fatalf("connect fresh db: %v", err)
	}
	defer freshConn.Close(ctx)

	var tableCount int
	if err := freshConn.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`).Scan(&tableCount); err != nil {
		t.Fatalf("count tables: %v", err)
	}
	if tableCount != 0 {
		t.Fatalf("fresh DB had %d tables after unknown CLI word, want 0", tableCount)
	}
}
