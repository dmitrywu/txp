package main

import (
	"os"
	"path/filepath"
	"testing"

	"txp/internal/app"
	"txp/internal/config"
	"txp/internal/core"
	winplat "txp/internal/platform/windows"
)

func TestManagerMigrationPreservesPanelAssignment(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "config.txt")
	raw := []byte("[trigger]: :first\nreplace: Original text\n")
	if err := os.WriteFile(legacy, raw, 0600); err != nil {
		t.Fatal(err)
	}
	paths := app.ResolvePaths(dir, dir, "", func(path string) bool { return path == legacy })
	replacer := winplat.WinFileReplacer{}
	store := core.NewStore(paths.CatalogPath, paths.PanelsPath, paths.ExeDir, paths.BackupDir, replacer)
	before, err := store.LoadLegacyCompatibility(legacy)
	if err != nil {
		t.Fatal(err)
	}
	tpl := before.Catalog.Templates[0]
	panel, result := store.CreatePanel("Test", 2, 2)
	if result.Outcome != config.SaveVerified {
		t.Fatal(result.Err)
	}
	draft := core.ClonePanel(panel)
	draft.Cells[0].TemplateID = &tpl.ID
	if result := store.UpdatePanelIfUnchanged(panel, draft); result.Outcome != config.SaveVerified {
		t.Fatal(result.Err)
	}
	plan, err := prepareManagerMigration(store, paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.CommitMigration(plan, false, replacer); err != nil {
		t.Fatal(err)
	}
	current, err := store.ActivateCatalog(plan.TargetCatalog, paths.PanelsPath, paths.BackupDir)
	if err != nil {
		t.Fatal(err)
	}
	if store.IsLegacy() || current.Catalog.LibraryID != before.Catalog.LibraryID ||
		current.Catalog.Templates[0].ID != tpl.ID || len(current.DanglingPanelRefs) != 0 ||
		current.Panels == nil || len(current.Panels.Panels) != 1 {
		t.Fatal("migration changed the stable template or panel reference")
	}
	ref := current.Panels.Panels[0].Cells[0].TemplateID
	if ref == nil || *ref != tpl.ID {
		t.Fatal("migration did not preserve the assigned cell")
	}
	if got, err := os.ReadFile(legacy); err != nil || string(got) != string(raw) {
		t.Fatalf("legacy library changed: %v", err)
	}
}
