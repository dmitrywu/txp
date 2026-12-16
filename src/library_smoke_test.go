package main

import (
	"os"
	"path/filepath"
	"testing"

	"txp/internal/config"
	"txp/internal/core"
	winplat "txp/internal/platform/windows"
)

func TestRestoredLibraryCanOpenEveryTemplate(t *testing.T) {
	path := os.Getenv("TXP_TEST_ARCHIVED_LIBRARY")
	if path == "" {
		t.Skip("set TXP_TEST_ARCHIVED_LIBRARY to an isolated copy of the original config.txt")
	}
	work := t.TempDir()
	store := core.NewStore(filepath.Join(work, "catalog.json"), filepath.Join(work, "panels.json"), filepath.Dir(path), work, winplat.WinFileReplacer{})
	legacy, _, err := config.ParseLegacyReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadLegacyCompatibility(path)
	if err != nil {
		t.Fatal(err)
	}
	rows := pickerItems(snapshot.Catalog)
	if len(rows) == 0 || len(rows) != len(legacy) {
		t.Fatalf("%d visible templates for %d legacy rows", len(rows), len(legacy))
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if seen[row.ID] {
			t.Fatal("duplicate template identity")
		}
		seen[row.ID] = true
		if _, err := previewTemplate(store, row.ID); err != nil {
			t.Fatalf("preview failed for row %d: %v", len(seen), err)
		}
	}
	t.Logf("%d historical templates loaded and previewed", len(rows))
}
