package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"txp/internal/config"
	"txp/internal/model"
)

func writeJSONTest(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// Reproduces an editor left open while a watcher reloads another template and
// another panel. Both text and card properties must survive one Save action.
func TestEditIntegrationMergesUnrelatedExternalChanges(t *testing.T) {
	for _, fileBacked := range []bool{false, true} {
		name := "inline"
		if fileBacked {
			name = "file"
		}
		t.Run(name, func(t *testing.T) {
			s, id, catalogPath, panelsPath := auditStore(t, fileBacked)
			panel, res := s.CreatePanel("before", 1, 1)
			if res.Outcome != config.SaveVerified {
				t.Fatal(res.Err)
			}
			sess, err := s.BeginEdit(id)
			if err != nil {
				t.Fatal(err)
			}
			draft := CloneTemplate(sess.Template)
			draft.Name = "Edited card"
			draft.Tags = []string{"work"}
			draft.Triggers = []string{":edited"}
			cat := cloneCatalog(s.Current().Catalog)
			other, _ := model.NewTemplate("Arrived elsewhere", model.NewInlineSource("other text"))
			cat.Templates = append(cat.Templates, other)
			writeJSONTest(t, catalogPath, cat)
			pf := clonePanels(s.Current().Panels)
			pf.Panels[0].Name = "External panel"
			writeJSONTest(t, panelsPath, pf)
			res = s.SaveTemplateEdit(sess, draft, "Edited body\nsecond line")
			if res.Outcome != config.SaveVerified || !res.TextSaved || !res.CatalogSaved {
				t.Fatalf("combined save: %+v", res)
			}
			current, _, ok := s.FindTemplate(id)
			if !ok || current.Name != draft.Name || !reflect.DeepEqual(current.Triggers, draft.Triggers) {
				t.Fatalf("card edit lost: %+v", current)
			}
			if _, _, ok := s.FindTemplate(other.ID); !ok {
				t.Fatal("unrelated newly added template was lost")
			}
			if p := s.Current().Panels.Panels[0]; p.ID != panel.ID || p.Name != "External panel" {
				t.Fatal("unrelated panel edit was lost")
			}
			body, _, _, err := s.ReadSourceText(current)
			if err != nil || body != "Edited body\nsecond line" {
				t.Fatalf("text edit lost: %q, %v", body, err)
			}
			// The same still-open editor can save a second change.
			if again := s.SaveEdit(sess, "second save"); again.Outcome != config.SaveVerified {
				t.Fatalf("successful save left stale session: %+v", again)
			}
		})
	}
}

type failCatalogReplacer struct {
	catalogPath string
}

func (r failCatalogReplacer) ReplaceFile(target, temp, backup string) error {
	if target == r.catalogPath {
		return errors.New("simulated catalog write failure")
	}
	return (config.OSRenameReplacer{}).ReplaceFile(target, temp, backup)
}

func TestEditIntegrationPrevalidationPartialSaveAndRetry(t *testing.T) {
	s, id, catalogPath, _ := auditStore(t, true)
	sess, err := s.BeginEdit(id)
	if err != nil {
		t.Fatal(err)
	}
	invalid := CloneTemplate(sess.Template)
	invalid.Name = ""
	if r := s.SaveTemplateEdit(sess, invalid, "must not write"); r.Outcome == config.SaveVerified {
		t.Fatal("invalid card accepted")
	}
	if body, _ := os.ReadFile(sess.SourcePath); string(body) != "original" {
		t.Fatal("source written before card validation")
	}
	valid := CloneTemplate(sess.Template)
	valid.Name = "new card name"
	s.replacer = failCatalogReplacer{catalogPath: catalogPath}
	r := s.SaveTemplateEdit(sess, valid, "source saved")
	if r.Outcome != config.SaveRecoveryRequired || !r.TextSaved || r.CatalogSaved || r.Err == nil {
		t.Fatalf("partial write not reported honestly: %+v", r)
	}
	if body, _ := os.ReadFile(sess.SourcePath); string(body) != "source saved" {
		t.Fatal("expected completed source save")
	}
	cat, _, err := config.ReadCatalogJSON(catalogPath)
	if err != nil || cat.Templates[0].Name != "Template" {
		t.Fatalf("failed catalog replacement changed original: %v", err)
	}
	s.replacer = config.OSRenameReplacer{}
	r = s.SaveTemplateEdit(sess, valid, "source saved")
	if r.Outcome != config.SaveVerified || !r.CatalogSaved {
		t.Fatalf("partial-save session cannot be retried: %+v", r)
	}
}

func TestEditIntegrationOverwriteWritesVisibleMetadataOnlyDraftText(t *testing.T) {
	s, id, _, _ := auditStore(t, true)
	sess, err := s.BeginEdit(id)
	if err != nil {
		t.Fatal(err)
	}
	draft := CloneTemplate(sess.Template)
	draft.Name = "our metadata change"
	visibleText := sess.Text
	if err := os.WriteFile(sess.SourcePath, []byte("external source text"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := s.SaveTemplateEdit(sess, draft, visibleText); !errors.Is(r.Err, ErrEditConflict) {
		t.Fatalf("expected source conflict before overwrite: %+v", r)
	}
	// The editor keeps its visible draft when the user explicitly confirms
	// overwriting the external revision of the entire template.
	if err := sess.RefreshConflictBaseline(s); err != nil {
		t.Fatal(err)
	}
	if r := s.SaveTemplateEdit(sess, draft, visibleText); r.Outcome != config.SaveVerified || !r.TextSaved || !r.CatalogSaved {
		t.Fatalf("explicit overwrite did not save both visible draft parts: %+v", r)
	}
	if raw, err := os.ReadFile(sess.SourcePath); err != nil || string(raw) != visibleText {
		t.Fatalf("success message disagrees with visible draft: %q, err=%v", raw, err)
	}
	if tpl, _, ok := s.FindTemplate(id); !ok || tpl.Name != draft.Name {
		t.Fatal("metadata part of the overwrite was lost")
	}
}

func TestTemplateAndPanelDraftsUseTheirOwnBaselines(t *testing.T) {
	s, id, catalogPath, panelsPath := auditStore(t, true)
	base, _, _ := s.FindTemplate(id)
	draft := CloneTemplate(base)
	draft.Name = "our draft"
	cat := cloneCatalog(s.Current().Catalog)
	cat.Templates[0].Description = "external edit"
	writeJSONTest(t, catalogPath, cat)
	if r := s.UpdateTemplateIfUnchanged(base, draft); !errors.Is(r.Err, ErrEditConflict) {
		t.Fatalf("stale template draft accepted: %+v", r)
	}
	base, _, _ = s.FindTemplate(id)
	draft = CloneTemplate(base)
	draft.Name = "repair missing source metadata"
	if err := os.Remove(s.ResolveSourcePath(*base.Source.Path)); err != nil {
		t.Fatal(err)
	}
	if r := s.UpdateTemplateIfUnchanged(base, draft); r.Outcome != config.SaveVerified {
		t.Fatalf("metadata save depends on available source: %+v", r)
	}
	panel, r := s.CreatePanel("original", 1, 2)
	if r.Outcome != config.SaveVerified {
		t.Fatal(r.Err)
	}
	draftPanel := ClonePanel(panel)
	draftPanel.Name = "stale draft"
	pf := clonePanels(s.Current().Panels)
	pf.Panels[0].Name = "external panel name"
	pf.Panels[0].Cells[1] = model.Cell{TemplateID: &id}
	writeJSONTest(t, panelsPath, pf)
	if r := s.UpdatePanelIfUnchanged(panel, draftPanel); !errors.Is(r.Err, ErrPanelEditConflict) {
		t.Fatalf("stale panel draft accepted: %+v", r)
	}
	if r := s.SetPanelCellIfUnchanged(panel.ID, 0, 0, model.Cell{}, model.Cell{TemplateID: &id}); r.Outcome != config.SaveVerified {
		t.Fatalf("unrelated panel edits blocked a cell assignment: %+v", r)
	}
	p := s.Current().Panels.Panels[0]
	if p.Name != "external panel name" || p.Cells[1].TemplateID == nil {
		t.Fatal("cell assignment lost another edit")
	}
	if r := s.SetPanelCellIfUnchanged(panel.ID, 0, 0, model.Cell{}, model.Cell{}); !errors.Is(r.Err, ErrPanelEditConflict) {
		t.Fatalf("stale cell baseline accepted: %+v", r)
	}
}

func TestReloadRevisionAndMigrationKeepActiveLibrary(t *testing.T) {
	s, id, catalogPath, _ := auditStore(t, true)
	first := s.Current()
	formatted, _ := json.MarshalIndent(first.Catalog, "", "  ")
	if err := os.WriteFile(catalogPath, formatted, 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := s.ReloadCurrent()
	if err != nil || reloaded.Generation != first.Generation || reloaded.Index != first.Index {
		t.Fatalf("format-only reload changed semantic revision: %v", err)
	}
	if err := os.WriteFile(s.ResolveSourcePath("source.txt"), []byte("source changed"), 0600); err != nil {
		t.Fatal(err)
	}
	sourceReload, err := s.ReloadCurrent()
	if err != nil || sourceReload != reloaded {
		t.Fatalf("source change republished metadata: %v", err)
	}
	base, _, _ := s.FindTemplate(id)
	draft := CloneTemplate(base)
	draft.Name = "display-only change"
	if r := s.UpdateTemplateIfUnchanged(base, draft); r.Outcome != config.SaveVerified || s.Current().Index != first.Index {
		t.Fatalf("display-only edit replaced recognition rules: %+v", r)
	}
	if _, err := s.PublishCandidate(0, first.Catalog, first.CatalogSHA256, first.Panels, nil); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("unversioned delayed candidate accepted: %v", err)
	}

	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "custom.txt")
	if err := os.WriteFile(legacyPath, []byte("[trigger]: :hi\nreplace: text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyStore := NewStore(filepath.Join(dir, "unused.json"), "", dir, "", nil)
	legacy, err := legacyStore.LoadLegacyCompatibility(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte("[trigger]: :hi\nreplace: edited text\n"), 0600); err != nil {
		t.Fatal(err)
	}
	again, err := legacyStore.ReloadCurrent()
	if err != nil || again.Catalog.LibraryID != legacy.Catalog.LibraryID || again.Catalog.Templates[0].ID != legacy.Catalog.Templates[0].ID {
		t.Fatalf("text-only legacy edit changed template identity: %v", err)
	}
	plan, err := config.PrepareMigration(config.MigrationOptions{LegacyConfigArg: legacyPath, ExeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := config.CommitMigration(plan, false, nil); err != nil {
		t.Fatal(err)
	}
	panels := filepath.Join(filepath.Dir(plan.TargetCatalog), "panels.json")
	activated, err := legacyStore.ActivateCatalog(plan.TargetCatalog, panels, "")
	if err != nil {
		t.Fatal(err)
	}
	after, err := legacyStore.ReloadSmart(true, legacyPath)
	if err != nil || after != activated || legacyStore.IsLegacy() || legacyStore.ActiveCatalogPath() != plan.TargetCatalog {
		t.Fatalf("stale watcher hint undid migration: %v", err)
	}
	if !reflect.DeepEqual(legacyStore.WatchPaths(), []string{plan.TargetCatalog, panels}) {
		t.Fatalf("watcher follows old library: %v", legacyStore.WatchPaths())
	}
}

func TestSourceLimitsAgreeForReadSaveAndImport(t *testing.T) {
	s, id, _, _ := auditStore(t, true)
	s.maxSourceSize = 8
	sess, err := s.BeginEdit(id)
	if err != nil {
		t.Fatal(err)
	}
	if r := s.SaveEdit(sess, strings.Repeat("x", 9)); !errors.Is(r.Err, ErrSourceTooLarge) {
		t.Fatalf("saved an unreadable oversized source: %+v", r)
	}
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "large.txt"), []byte(strings.Repeat("x", 9)), 0600); err != nil {
		t.Fatal(err)
	}
	if r := s.ImportFromFolder(folder); r.Imported != 0 || len(r.Errors) != 1 {
		t.Fatalf("import accepted oversized source: %+v", r)
	}
	if err := os.WriteFile(sess.SourcePath, []byte(strings.Repeat("x", 9)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginEdit(id); !errors.Is(err, ErrSourceTooLarge) {
		t.Fatalf("read accepted oversized source: %v", err)
	}
}

// Concurrent watcher reloads and successful writes must end at exactly the
// persisted revision. This also runs under go test -race.
func TestConcurrentReloadCannotRepublishOldCatalog(t *testing.T) {
	s, id, catalogPath, _ := auditStore(t, false)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			if _, err := s.ReloadCurrent(); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for i := 0; i < 10; i++ {
		base, _, _ := s.FindTemplate(id)
		next := CloneTemplate(base)
		next.Description += "x"
		if r := s.UpdateTemplateIfUnchanged(base, next); r.Outcome != config.SaveVerified {
			t.Fatal(r.Err)
		}
	}
	wg.Wait()
	cat, raw, err := config.ReadCatalogJSON(catalogPath)
	if err != nil || !reflect.DeepEqual(cat, s.Current().Catalog) || config.SHA256Hex(raw) != s.Current().CatalogSHA256 {
		t.Fatalf("watcher published a stale revision: %v", err)
	}
}

func TestStatsRebindDoesNotMoveCountersBetweenLibraries(t *testing.T) {
	dir := t.TempDir()
	oldID, _ := model.NewUUIDv4()
	newID, _ := model.NewUUIDv4()
	templateID, _ := model.NewUUIDv4()
	oldPath := filepath.Join(dir, "old-statistics.json")
	newPath := filepath.Join(dir, "new-statistics.json")
	tracker := NewStatsTracker(oldPath, filepath.Join(dir, "backups"), oldID, true, nil)
	if err := tracker.RecordCopySucceeded(templateID, time.Now()); err != nil {
		t.Fatal(err)
	}
	oldBytes, _ := os.ReadFile(oldPath)
	tracker.Rebind(newPath, filepath.Join(dir, "backups"), newID)
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatal("rebinding unexpectedly created a new statistics file")
	}
	loaded, err := tracker.Load()
	if err != nil || loaded.LibraryID != newID || len(loaded.Entries) != 0 || !tracker.IsEnabled() {
		t.Fatalf("old counters leaked after rebind: %+v, %v", loaded, err)
	}
	if err := tracker.RecordCopySucceeded(templateID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(oldPath); string(after) != string(oldBytes) {
		t.Fatal("rebind changed statistics for the old library")
	}
}

func TestStatsRejectsCompletionForPreviousLibrary(t *testing.T) {
	dir := t.TempDir()
	oldLibrary, _ := model.NewUUIDv4()
	newLibrary, _ := model.NewUUIDv4()
	oldTemplate, _ := model.NewUUIDv4()
	newTemplate, _ := model.NewUUIDv4()
	oldPath := filepath.Join(dir, "old.json")
	newPath := filepath.Join(dir, "new.json")
	stats := NewStatsTracker(oldPath, "", oldLibrary, true, nil)
	if err := stats.RecordInsertDispatchedForLibrary(oldLibrary, oldTemplate, time.Now()); err != nil {
		t.Fatal(err)
	}
	stats.Rebind(newPath, "", newLibrary)
	for _, record := range []func(string, string, time.Time) error{stats.RecordInsertDispatchedForLibrary, stats.RecordCopySucceededForLibrary} {
		if err := record(oldLibrary, oldTemplate, time.Now()); !errors.Is(err, ErrStatsLibraryChanged) {
			t.Fatalf("old worker polluted new statistics library: %v", err)
		}
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatal("rejected old completion created new statistics")
	}
	if err := stats.RecordCopySucceededForLibrary(newLibrary, newTemplate, time.Now()); err != nil {
		t.Fatal(err)
	}
	saved, err := stats.Load()
	if err != nil || len(saved.Entries) != 1 || saved.Entries[0].TemplateID != newTemplate || saved.Entries[0].CopyCount != 1 {
		t.Fatalf("new library counters are inconsistent: %+v, %v", saved, err)
	}
}

func TestStatsLoadSnapshotDoesNotRaceWithWorkerUpdates(t *testing.T) {
	dir := t.TempDir()
	libraryID, _ := model.NewUUIDv4()
	templateID, _ := model.NewUUIDv4()
	stats := NewStatsTracker(filepath.Join(dir, "statistics.json"), "", libraryID, true, nil)
	baselineTime := time.Unix(1_700_000_000, 0)
	if err := stats.RecordCopySucceededForLibrary(libraryID, templateID, baselineTime); err != nil {
		t.Fatal(err)
	}
	snapshot, err := stats.Load()
	if err != nil || len(snapshot.Entries) != 1 {
		t.Fatalf("load initial snapshot: %v", err)
	}
	// Mutating the caller's timestamp must not mutate the internal cache.
	*snapshot.Entries[0].LastUsedAt = "caller-owned timestamp"
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 20; i++ {
			if err := stats.RecordCopySucceededForLibrary(libraryID, templateID, baselineTime.Add(time.Duration(i+1)*time.Second)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 2000; i++ {
		if snapshot.Entries[0].CopyCount != 1 || *snapshot.Entries[0].LastUsedAt != "caller-owned timestamp" {
			t.Error("worker changed an already returned UI snapshot")
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if snapshot.Entries[0].CopyCount != 1 || *snapshot.Entries[0].LastUsedAt != "caller-owned timestamp" {
		t.Fatal("returned statistics share mutable state with the tracker")
	}
	current, err := stats.Load()
	if err != nil || current.Entries[0].CopyCount != 21 || *current.Entries[0].LastUsedAt != baselineTime.Add(20*time.Second).UTC().Format(time.RFC3339) {
		t.Fatalf("worker counters were lost: %+v, %v", current, err)
	}
}

func TestInitialLegacyReadFailureKeepsRecoveryTarget(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "custom-library.txt")
	panelsPath := filepath.Join(dir, "data", "panels.json")
	store := NewStore(filepath.Join(dir, "data", "catalog.json"), panelsPath, dir, "", nil)
	if _, err := store.LoadLegacyCompatibility(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected first missing TXT read to fail: %v", err)
	}
	watchPaths := []string{legacyPath, panelsPath, config.LegacyOwnerPath(filepath.Join(dir, "data", "catalog.json"))}
	if !store.IsLegacy() || store.ActiveCatalogPath() != legacyPath || !reflect.DeepEqual(store.WatchPaths(), watchPaths) {
		t.Fatalf("diagnostic recovery points at a different library: %v", store.WatchPaths())
	}
	if err := os.WriteFile(legacyPath, []byte("[trigger]: :restored\nreplace: recovered\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snap, err := store.ReloadCurrent()
	if err != nil || len(snap.Catalog.Templates) != 1 || *snap.Catalog.Templates[0].Source.Text != "recovered" {
		t.Fatalf("fixed TXT cannot be reloaded after startup error: %v", err)
	}
	otherPath := filepath.Join(dir, "other-missing.txt")
	if _, err := store.LoadLegacyCompatibility(otherPath); !os.IsNotExist(err) {
		t.Fatalf("expected failed explicit switch: %v", err)
	}
	if store.Current() != snap || store.ActiveCatalogPath() != legacyPath {
		t.Fatal("failed switch displaced the last-good library")
	}
}
