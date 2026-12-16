package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"
	"time"
)

// WatchFiles monitors explicit catalog/watched paths for changes (surviving rename-save and
// coalescing bursts) without creating missing files or auto-registering new files in promts/.
func WatchFiles(ctx context.Context, paths []string, interval time.Duration, onChange func()) {
	WatchFilesDynamic(ctx, func() []string { return paths }, interval, onChange)
}

// WatchFilesDynamic monitors the current set of explicit paths returned by pathsFn.
func WatchFilesDynamic(ctx context.Context, pathsFn func() []string, interval time.Duration, onChange func()) {
	if interval <= 0 {
		interval = 1500 * time.Millisecond
	}
	snapshot := hashPaths(pathsFn())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cur := hashPaths(pathsFn())
			if cur != snapshot {
				// Coalesce rapid rename-save bursts briefly before notifying.
				select {
				case <-time.After(150 * time.Millisecond):
				case <-ctx.Done():
					return
				}
				snapshot = hashPaths(pathsFn())
				if onChange != nil {
					onChange()
				}
			}
		}
	}
}

func hashPaths(paths []string) string {
	h := sha256.New()
	for _, p := range paths {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		_, _ = io.WriteString(h, clean)
		// Sources may exceed the editor limit. Hash them as a stream rather than
		// allocating an entire external file on every watcher tick.
		sum, exists, err := FileSHA256(clean)
		if err != nil || !exists {
			_, _ = io.WriteString(h, ":missing:")
			continue
		}
		_, _ = io.WriteString(h, sum)
	}
	return hex.EncodeToString(h.Sum(nil))
}
