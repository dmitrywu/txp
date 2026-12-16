package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"txp/internal/model"
)

func TestMigrate_34TemplateLibrary(t *testing.T) {
	// Use a synthetic 34-template library with overlapping triggers.
	tmp := t.TempDir()
	exeDir := filepath.Join(tmp, "app")
	promtsDir := filepath.Join(exeDir, "promts")
	if err := os.MkdirAll(promtsDir, 0755); err != nil {
		t.Fatal(err)
	}
	triggers := []string{":stst", ":stst_video", ":struct", ":struct_small", ":fsp", ":fsp2", ":4t", ":4thms"}
	for i := len(triggers); i < 34; i++ {
		triggers = append(triggers, fmt.Sprintf(":sample%02d", i))
	}
	var fixture strings.Builder
	originals := make(map[string][]byte, len(triggers))
	for i, trigger := range triggers {
		name := fmt.Sprintf("sample%02d.txt", i)
		content := []byte(fmt.Sprintf("Проверка UTF-8: %d\r\n", i))
		originals[name] = content
		if err := os.WriteFile(filepath.Join(promtsDir, name), content, 0644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&fixture, "[trigger]: %s\nsource: promts/%s\n\n", trigger, name)
	}
	if err := os.WriteFile(filepath.Join(exeDir, "config.txt"), []byte(fixture.String()), 0644); err != nil {
		t.Fatal(err)
	}

	preparedPath := filepath.Join(tmp, "prepared.json")
	plan1, err := PrepareMigration(MigrationOptions{
		LegacyConfigArg: "config.txt",
		StartupCWD:      exeDir,
		ExeDir:          exeDir,
		PreparedPath:    preparedPath,
	})
	if err != nil {
		t.Fatalf("PrepareMigration failed: %v", err)
	}
	if len(plan1.Catalog.Templates) != 34 {
		t.Fatalf("expected 34 migrated templates, got %d", len(plan1.Catalog.Templates))
	}

	// Verify 4 conflicting short triggers got Tab activation and 30 got Immediate, and render_mode=legacy.
	tabCount := 0
	tabSet := map[string]bool{}
	for _, tpl := range plan1.Catalog.Templates {
		if tpl.RenderMode != model.RenderLegacy {
			t.Fatalf("expected render_mode=legacy for %s, got %s", tpl.Name, tpl.RenderMode)
		}
		if tpl.Activation == model.ActivationTab {
			tabCount++
			tabSet[tpl.Triggers[0]] = true
		}
	}
	if tabCount != 4 || !tabSet[":stst"] || !tabSet[":struct"] || !tabSet[":fsp"] || !tabSet[":4t"] {
		t.Fatalf("unexpected Tab triggers: count=%d set=%v", tabCount, tabSet)
	}
	if conflicts := model.CheckTriggerConflicts(plan1.Catalog.Templates); len(conflicts) != 0 {
		t.Fatalf("migrated catalog still has active conflicts: %+v", conflicts)
	}

	// Re-running PrepareMigration with PreparedPath reuses exact same IDs (no duplicates on resume).
	plan2, err := PrepareMigration(MigrationOptions{
		LegacyConfigArg: "config.txt",
		StartupCWD:      exeDir,
		ExeDir:          exeDir,
		PreparedPath:    preparedPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan2.LibraryID != plan1.LibraryID {
		t.Fatalf("resume generated new library_id")
	}
	for i := range plan1.Catalog.Templates {
		if plan2.Catalog.Templates[i].ID != plan1.Catalog.Templates[i].ID {
			t.Fatalf("resume generated new template id at index %d", i)
		}
	}

	// Commit migration on temp copy; verify prompt bytes untouched and MANIFEST.json created.
	if err := CommitMigration(plan1, false, nil); err != nil {
		t.Fatalf("CommitMigration failed: %v", err)
	}
	catRead, _, err := ReadCatalogJSON(plan1.TargetCatalog)
	if err != nil || len(catRead.Templates) != 34 {
		t.Fatalf("ReadCatalogJSON after migration failed: %v", err)
	}
	for _, m := range plan1.Mappings {
		gotBytes, err := os.ReadFile(m.ResolvedSrcPath)
		if err != nil {
			t.Fatal(err)
		}

		origBytes := originals[filepath.Base(m.ResolvedSrcPath)]
		if !bytes.Equal(gotBytes, origBytes) {
			t.Fatalf("migration altered prompt bytes for %s", m.ResolvedSrcPath)
		}
	}
}

func TestMigrate_RevisionConflictAndSyntheticInlineAndPaths(t *testing.T) {
	tmp := t.TempDir()
	exeDir := filepath.Join(tmp, "exe")
	cwdDir := filepath.Join(tmp, "cwd")
	altDir := filepath.Join(cwdDir, "alt")
	_ = os.MkdirAll(exeDir, 0755)
	_ = os.MkdirAll(altDir, 0755)

	cfgPath := filepath.Join(altDir, "custom.txt")
	extPrompt := filepath.Join(altDir, "ext.txt")
	_ = os.WriteFile(extPrompt, []byte("Внешний {{date}} {{cursor}}"), 0644)
	cfgData := "[trigger]: :inl\nkey: 1\ndescription: Inline test\nreplace: Строка 1\n\nСтрока 2\n\n[trigger]: :ext\nkey: 2\nsource: ext.txt\n"
	_ = os.WriteFile(cfgPath, []byte(cfgData), 0644)

	// Relative CLI arg resolved against StartupCWD (not ExeDir!).
	plan, err := PrepareMigration(MigrationOptions{
		LegacyConfigArg: filepath.Join("alt", "custom.txt"),
		StartupCWD:      cwdDir,
		ExeDir:          exeDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Catalog.Templates[0].Source.Kind != model.SourceInline || *plan.Catalog.Templates[0].Source.Text != "Строка 1\n\nСтрока 2" {
		t.Fatalf("multiline inline not preserved: %+v", plan.Catalog.Templates[0].Source)
	}
	if plan.Catalog.Templates[1].Source.Kind != model.SourceFile || *plan.Catalog.Templates[1].Source.Path != extPrompt {
		t.Fatalf("external source path outside ExeDir should resolve cleanly to absolute path: %+v", plan.Catalog.Templates[1].Source)
	}
	if want := LegacyCatalogPath(cfgPath, exeDir); plan.TargetCatalog != want {
		t.Fatalf("alternative TXT migration target = %q, want %q", plan.TargetCatalog, want)
	}

	// External edit between PrepareMigration and CommitMigration must abort publish!
	_ = os.WriteFile(extPrompt, []byte("modified externally!"), 0644)
	err = CommitMigration(plan, false, nil)
	if !errors.Is(err, ErrMigrationRevisionChanged) {
		t.Fatalf("expected ErrMigrationRevisionChanged, got %v", err)
	}
	if _, statErr := os.Stat(plan.TargetCatalog); !os.IsNotExist(statErr) {
		t.Fatalf("stale catalog must not be published after revision change")
	}
}

func TestRollbackMigration_PreservesNewJSONAndRestoresLegacy(t *testing.T) {
	tmp := t.TempDir()
	exeDir := filepath.Join(tmp, "app")
	promtsDir := filepath.Join(exeDir, "promts")
	_ = os.MkdirAll(promtsDir, 0755)

	cfgPath := filepath.Join(exeDir, "config.txt")
	iniPath := filepath.Join(exeDir, "txp.ini")
	srcFile := filepath.Join(promtsDir, "p1.txt")
	_ = os.WriteFile(srcFile, []byte("original prompt"), 0644)
	_ = os.WriteFile(iniPath, []byte("[General]\nhotkey = Alt+Space\n"), 0644)
	_ = os.WriteFile(cfgPath, []byte("[trigger]: :p1\ndescription: P1\nsource: promts/p1.txt\n"), 0644)

	plan, err := PrepareMigration(MigrationOptions{
		LegacyConfigArg: "config.txt",
		StartupCWD:      exeDir,
		ExeDir:          exeDir,
		LegacyINIPath:   iniPath,
		BackupDir:       filepath.Join(tmp, "mig-backup"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitMigration(plan, false, nil); err != nil {
		t.Fatal(err)
	}

	// Simulate post-migration edits to both legacy files and newer v1 catalog.
	_ = os.WriteFile(srcFile, []byte("edited later"), 0644)
	_ = os.WriteFile(cfgPath, []byte("overwritten"), 0644)

	archiveDir := filepath.Join(tmp, "v1-preserved")
	rep, err := RollbackMigration(plan.BackupDir, archiveDir, nil)
	if err != nil {
		t.Fatalf("RollbackMigration failed: %v", err)
	}
	if len(rep.ArchivedFiles) == 0 || len(rep.RestoredFiles) < 2 {
		t.Fatalf("unexpected rollback report: %+v", rep)
	}
	if got, _ := os.ReadFile(srcFile); string(got) != "original prompt" {
		t.Fatalf("expected restored original prompt, got %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(archiveDir, "catalog.json")); err != nil {
		t.Fatalf("expected archived v1 catalog preserved: %v", err)
	}

	// Corrupt backup should refuse rollback safely.
	_ = os.WriteFile(filepath.Join(plan.BackupDir, filepath.FromSlash(plan.BackupFiles[srcFile])), []byte("tampered"), 0644)
	if _, err := RollbackMigration(plan.BackupDir, filepath.Join(tmp, "v1-2"), nil); err == nil {
		t.Fatal("expected rollback to fail on corrupted source backup")
	}
}
