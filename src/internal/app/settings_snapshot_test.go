package app

import (
	"errors"
	"path/filepath"
	"testing"

	"txp/internal/config"
)

func TestPreferencesSnapshotDoesNotOverwriteExternalOptOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "txp.ini")
	saved := DefaultPreferences()
	saved.Stats = true
	if err := SavePreferences(path, saved, nil); err != nil {
		t.Fatal(err)
	}
	stale, hash, exists, err := LoadPreferencesSnapshot(path, nil)
	if err != nil || !exists {
		t.Fatalf("load preferences: %v", err)
	}
	newer := stale
	newer.Stats = false
	if err := SavePreferences(path, newer, nil); err != nil {
		t.Fatal(err)
	}
	stale.AutoExpand = false
	if _, err := WritePreferencesIfUnchanged(path, stale, nil, hash, exists); !errors.Is(err, config.ErrExternalConflict) {
		t.Fatalf("expected a stale settings conflict, got %v", err)
	}
	current, err := LoadPreferences(path)
	if err != nil || current.Stats || !current.AutoExpand {
		t.Fatalf("external opt-out overwritten: %+v, %v", current, err)
	}
}
