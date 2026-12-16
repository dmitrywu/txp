//go:build windows

package windows

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireLibraryLock_ExclusiveAndStaleFileSafe(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "data", "txp.lock")
	lock1, err := AcquireLibraryLock(lockPath)
	if err != nil {
		t.Fatalf("first AcquireLibraryLock failed: %v", err)
	}
	if _, err := AcquireLibraryLock(lockPath); !errors.Is(err, ErrLibraryLocked) {
		_ = lock1.Release()
		t.Fatalf("expected ErrLibraryLocked while held, got %v", err)
	}
	if err := lock1.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}
	// Leftover txp.lock on disk must NOT block a subsequent clean startup.
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected lock file on disk: %v", err)
	}
	lock2, err := AcquireLibraryLock(lockPath)
	if err != nil {
		t.Fatalf("expected re-acquire after release/stale file to succeed, got %v", err)
	}
	_ = lock2.Release()
}

func TestEncodeDecodeInstanceCommand(t *testing.T) {
	raw := EncodeInstanceCommand("MANAGER", `D:\data\catalog.json`)
	cmd, path, ok := DecodeInstanceCommand(raw)
	if !ok || cmd != "MANAGER" || path != `D:\data\catalog.json` {
		t.Fatalf("unexpected decode result: ok=%t cmd=%q path=%q", ok, cmd, path)
	}
	if _, _, ok := DecodeInstanceCommand([]byte("NO_NEWLINE")); ok {
		t.Fatal("expected malformed payload without delimiter to fail")
	}
	if _, _, ok := DecodeInstanceCommand(nil); ok {
		t.Fatal("expected empty payload to fail")
	}
}
