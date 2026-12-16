package core

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"txp/internal/config"
	"txp/internal/model"
)

func TestLegacyPanelsPersistWithoutMigration(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "config.txt")
	catalogPath := filepath.Join(dir, "data", "catalog.json")
	panelsPath := filepath.Join(dir, "data", "panels.json")
	const legacyText = "[trigger]: :hi\nreplace: text\n"
	writeLegacy := func(text string) {
		t.Helper()
		if err := os.WriteFile(legacyPath, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeLegacy(legacyText)
	store := NewStore(catalogPath, panelsPath, dir, "", nil)
	initial, err := store.LoadLegacyCompatibility(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Panels != nil || !reflect.DeepEqual(store.WatchPaths(), []string{legacyPath, panelsPath, config.LegacyOwnerPath(catalogPath)}) {
		t.Fatalf("unexpected initial panels or watch paths: %+v, %v", initial.Panels, store.WatchPaths())
	}
	id := initial.Catalog.Templates[0].ID

	panel, result := store.CreatePanel("Before editing", 1, 1)
	if result.Outcome != config.SaveVerified {
		t.Fatalf("create panel: %+v", result)
	}
	draft := ClonePanel(panel)
	draft.Name = "Greetings"
	draft.Cells[0] = model.Cell{TemplateID: &id}
	if result := store.UpdatePanelIfUnchanged(panel, draft); result.Outcome != config.SaveVerified {
		t.Fatalf("save panel draft: %+v", result)
	}
	if result := store.UpdatePanelIfUnchanged(panel, draft); !errors.Is(result.Err, ErrPanelEditConflict) {
		t.Fatalf("stale panel draft: %+v", result)
	}
	if raw, err := os.ReadFile(legacyPath); err != nil || string(raw) != legacyText {
		t.Fatalf("legacy config changed: %q, %v", raw, err)
	}
	if _, err := os.Stat(catalogPath); !os.IsNotExist(err) {
		t.Fatalf("JSON catalog was created or could not be checked: %v", err)
	}

	reopened := NewStore(catalogPath, panelsPath, dir, "", nil)
	snap, err := reopened.LoadLegacyCompatibility(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reopened.IsLegacy() || snap.Catalog.Templates[0].ID != id || len(snap.DanglingPanelRefs) != 0 ||
		snap.Panels == nil || !reflect.DeepEqual(snap.Panels.Panels, []model.Panel{draft}) {
		t.Fatalf("reopened panel or catalog differs: %+v", snap)
	}

	writeLegacy("[trigger]: :other\nreplace: replacement\n")
	if result := reopened.DeletePanel(panel.ID); !errors.Is(result.Err, ErrEditConflict) {
		t.Fatalf("panel deletion used a stale legacy config: %+v", result)
	}
	missing, err := reopened.ReloadCurrent()
	if err != nil || len(missing.DanglingPanelRefs) != 1 || !reflect.DeepEqual(missing.Panels.Panels, []model.Panel{draft}) {
		t.Fatalf("removed trigger should produce a recoverable panel reference: %+v, %v", missing, err)
	}
	writeLegacy(legacyText)
	resolved, err := reopened.ReloadCurrent()
	if err != nil || len(resolved.DanglingPanelRefs) != 0 {
		t.Fatalf("restored trigger should resolve the assignment: %+v, %v", resolved, err)
	}

	pf := clonePanels(resolved.Panels)
	pf.Panels[0].Name = "External panel change"
	writeJSONTest(t, panelsPath, pf)
	external, err := reopened.ReloadCurrent()
	if err != nil || external.Panels.Panels[0].Name != pf.Panels[0].Name {
		t.Fatalf("panel-only external change did not reload: %+v, %v", external, err)
	}
	if err := os.WriteFile(panelsPath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReloadCurrent(); err == nil || reopened.Current() != external {
		t.Fatalf("corrupt panel file replaced the last good snapshot: %v", err)
	}
	writeJSONTest(t, panelsPath, pf)
	if result := reopened.DeletePanel(panel.ID); result.Outcome != config.SaveVerified {
		t.Fatalf("delete legacy panel: %+v", result)
	}
	if len(reopened.Current().Panels.Panels) != 0 {
		t.Fatal("deleted panel is still in the snapshot")
	}
}

func TestLegacyOwnerPreservesPanelsAfterPortableCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.txt")
	catalogPath := config.LegacyCatalogPath(path, dir)
	panelsPath := filepath.Join(filepath.Dir(catalogPath), "panels.json")
	if err := os.WriteFile(path, []byte("[trigger]: :hi\nreplace: text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldProjection, _, err := config.LegacyToCatalog(path)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(catalogPath, panelsPath, dir, "", nil)
	original, err := store.LoadLegacyCompatibility(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original.Catalog, oldProjection) {
		t.Fatal("first saved owner changed previously projected IDs")
	}
	panel, result := store.CreatePanel("Greeting", 1, 1)
	if result.Outcome != config.SaveVerified {
		t.Fatal(result.Err)
	}
	id := original.Catalog.Templates[0].ID
	if result := store.SetPanelCell(panel.ID, 0, 0, model.Cell{TemplateID: &id}); result.Outcome != config.SaveVerified {
		t.Fatal(result.Err)
	}

	copyDir := t.TempDir()
	if err := os.CopyFS(copyDir, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	copyTXT := filepath.Join(copyDir, "config.txt")
	copyCatalog := config.LegacyCatalogPath(copyTXT, copyDir)
	reopened := NewStore(copyCatalog, filepath.Join(filepath.Dir(copyCatalog), "panels.json"), copyDir, "", nil)
	copied, err := reopened.LoadLegacyCompatibility(copyTXT)
	if err != nil {
		t.Fatal(err)
	}
	if copied.Catalog.LibraryID != original.Catalog.LibraryID || copied.Catalog.Templates[0].ID != id ||
		!reflect.DeepEqual(copied.Panels, store.Current().Panels) || len(copied.DanglingPanelRefs) != 0 {
		t.Fatalf("copy changed identity or panel assignments: %+v", copied)
	}
	migrated := cloneCatalog(copied.Catalog)
	migrated.LibraryID = "7c5c919a-d208-4fe3-bacc-9fbe1f7f0327"
	writeJSONTest(t, copyCatalog, migrated)
	if config.IsMigratedLegacyCatalog(copyTXT, copyCatalog) {
		t.Fatal("unrelated JSON catalog redirects legacy startup")
	}
	migrated.LibraryID = copied.Catalog.LibraryID
	writeJSONTest(t, copyCatalog, migrated)
	if !config.IsMigratedLegacyCatalog(copyTXT, copyCatalog) ||
		config.IsMigratedLegacyCatalog(filepath.Join(copyDir, "other.txt"), copyCatalog) {
		t.Fatal("migration detection ignored legacy ownership")
	}
}

func TestLegacyLibraryRejectsUnrelatedPanelSidecar(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "custom.txt")
	catalogPath := config.LegacyCatalogPath(legacyPath, dir)
	panelsPath := filepath.Join(filepath.Dir(catalogPath), "panels.json")
	if err := os.WriteFile(legacyPath, []byte("[trigger]: :hi\nreplace: text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(panelsPath), 0700); err != nil {
		t.Fatal(err)
	}
	panels := model.PanelsFile{
		SchemaVersion: model.SchemaVersion,
		LibraryID:     "7c5c919a-d208-4fe3-bacc-9fbe1f7f0327",
		Panels:        []model.Panel{},
	}
	writeJSONTest(t, panelsPath, panels)
	store := NewStore(catalogPath, panelsPath, dir, "", nil)
	if _, err := store.LoadLegacyCompatibility(legacyPath); err == nil || store.Current() != nil {
		t.Fatalf("unrelated panels were adopted: %v", err)
	}
	if _, err := os.Stat(config.LegacyOwnerPath(catalogPath)); !os.IsNotExist(err) {
		t.Fatalf("failed library load wrote an owner: %v", err)
	}
	if store.StatsPath() != filepath.Join(filepath.Dir(catalogPath), "statistics.json") {
		t.Fatalf("statistics are outside the custom library's data directory: %s", store.StatsPath())
	}
}
