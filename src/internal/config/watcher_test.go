package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestWatcherHashesOversizedSourceWithoutWholeFileAllocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large-source.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	const size = int64(DefaultMaxSourceBytes*4 + 137)
	if err := f.Truncate(size); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("A"), size-1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	fixedTime := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	paths := []string{path, filepath.Join(filepath.Dir(path), "missing.json")}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	first := hashPaths(paths)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= uint64(size/2) {
		t.Fatalf("watcher allocated source-sized memory: %d bytes for %d-byte file", allocated, size)
	}
	if again := hashPaths(paths); first != again {
		t.Fatal("unchanged sources produced a different watcher snapshot")
	}
	f, err = os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("B"), size-1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	if changed := hashPaths(paths); first == changed {
		t.Fatal("same-size, same-timestamp byte change was missed")
	}
	// Windows also verifies that the hashing path released its file handle.
	if err := os.Remove(path); err != nil {
		t.Fatalf("watcher retained the source handle: %v", err)
	}
	if missing := hashPaths(paths); first == missing {
		t.Fatal("source disappearance was missed")
	}
}
