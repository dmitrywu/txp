package app

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

const (
	MaxLogBytes   = 5 << 20 // 5 MiB
	MaxLogBackups = 3
)

// RotatingWriter enforces the 5 MiB + 3-backup limit from Architecture §15.
type RotatingWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	maxKeep  int
	file     *os.File
	written  int64
}

func NewRotatingWriter(path string, maxBytes int64, maxKeep int) (*RotatingWriter, error) {
	if maxBytes <= 0 {
		maxBytes = MaxLogBytes
	}
	if maxKeep <= 0 {
		maxKeep = MaxLogBackups
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	var sz int64
	if info, err := f.Stat(); err == nil {
		sz = info.Size()
	}
	return &RotatingWriter{path: path, maxBytes: maxBytes, maxKeep: maxKeep, file: f, written: sz}, nil
}

func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return 0, os.ErrClosed
	}
	if w.written+int64(len(p)) > w.maxBytes && w.written > 0 {
		_ = w.rotateLocked()
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func (w *RotatingWriter) rotateLocked() error {
	_ = w.file.Close()
	w.file = nil
	for i := w.maxKeep; i >= 1; i-- {
		dst := fmt.Sprintf("%s.%d", w.path, i)
		if i == w.maxKeep {
			_ = os.Remove(dst)
		}
		var src string
		if i == 1 {
			src = w.path
		} else {
			src = fmt.Sprintf("%s.%d", w.path, i-1)
		}
		if _, err := os.Stat(src); err == nil {
			_ = os.Rename(src, dst)
		}
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	w.file = f
	w.written = 0
	return nil
}

func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// NewSafeLogger creates a structured slog.Logger with redaction-safe attributes.
// Callers must pass only event codes, counts, and outcomes — never prompt text, clipboard, or keystrokes.
func NewSafeLogger(w io.Writer, verbose bool) *slog.Logger {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}))
}
