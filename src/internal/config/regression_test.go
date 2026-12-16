package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func auditWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestRegressionMigrationBackupMustPreserveEqualBasenames(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.txt")
	auditWrite(t, filepath.Join(dir, "first", "prompt.txt"), "FIRST distinct prompt")
	auditWrite(t, filepath.Join(dir, "second", "prompt.txt"), "SECOND distinct prompt")
	auditWrite(t, cfgPath, "[trigger]: :a\nsource: first/prompt.txt\n\n[trigger]: :b\nsource: second/prompt.txt\n")
	plan, err := PrepareMigration(MigrationOptions{LegacyConfigArg: cfgPath, ExeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitMigration(plan, false, nil); err != nil {
		t.Fatal(err)
	}
	auditWrite(t, filepath.Join(dir, "first", "prompt.txt"), "later first")
	auditWrite(t, filepath.Join(dir, "second", "prompt.txt"), "later second")
	if _, err := RollbackMigration(plan.BackupDir, filepath.Join(dir, "archived"), nil); err != nil {
		t.Fatalf("migration returned success but its own backup cannot be rolled back: %v", err)
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "first", "prompt.txt"):  "FIRST distinct prompt",
		filepath.Join(dir, "second", "prompt.txt"): "SECOND distinct prompt",
	} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("restore %s = %q, err=%v", path, got, err)
		}
	}
}

func TestRegressionMigrationRollbackMustSupportCustomLegacyFilename(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "custom-library.txt")
	auditWrite(t, cfgPath, "[trigger]: :a\nreplace: text\n")
	plan, err := PrepareMigration(MigrationOptions{LegacyConfigArg: cfgPath, ExeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitMigration(plan, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := RollbackMigration(plan.BackupDir, filepath.Join(dir, "archived"), nil); err != nil {
		t.Fatalf("custom config can be migrated but cannot be rolled back: %v", err)
	}
}

func TestRegressionSafeSaveCreateNewMustNotClobberExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "existing.txt")
	auditWrite(t, path, "external file already here")
	res := SafeSave(SafeSaveOptions{TargetPath: path, Data: []byte("new file"), ExpectedAbsent: true, AllowCreateNew: true})
	if res.Outcome != SaveNotSavedIntact || !errors.Is(res.Err, ErrExternalConflict) {
		t.Fatalf("expected absent contract not enforced: %+v", res)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "external file already here" {
		t.Fatalf("create-new with empty expected hash overwrote existing content: outcome=%s err=%v", res.Outcome, res.Err)
	}
}

type createRaceReplacer struct{}

func (createRaceReplacer) ReplaceFile(target, temp, backup string) error {
	return (OSRenameReplacer{}).ReplaceFile(target, temp, backup)
}

func (createRaceReplacer) CreateFile(target, temp string) error {
	if err := os.WriteFile(target, []byte("external late file"), 0600); err != nil {
		return err
	}
	return (OSRenameReplacer{}).CreateFile(target, temp)
}

func TestSafeSaveCreationRaceDoesNotClobberLateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "late.txt")
	r := SafeSave(SafeSaveOptions{TargetPath: path, Data: []byte("ours"), ExpectedAbsent: true, AllowCreateNew: true, Replacer: createRaceReplacer{}})
	if r.Outcome != SaveNotSavedIntact || !errors.Is(r.Err, ErrExternalConflict) {
		t.Fatalf("late creation not recognized as intact conflict: %+v", r)
	}
	if b, _ := os.ReadFile(path); string(b) != "external late file" {
		t.Fatalf("late external creation was overwritten: %q", b)
	}
}

type catalogCreationFailure struct{ catalog string }

func (r catalogCreationFailure) ReplaceFile(target, temp, backup string) error {
	return (OSRenameReplacer{}).ReplaceFile(target, temp, backup)
}

func (r catalogCreationFailure) CreateFile(target, temp string) error {
	if target == r.catalog {
		return errors.New("simulated publication failure")
	}
	return (OSRenameReplacer{}).CreateFile(target, temp)
}

func TestMigrationWritesUsableManifestBeforeCatalogPublication(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "custom.txt")
	auditWrite(t, legacy, "[trigger]: :a\nreplace: text\n")
	plan, err := PrepareMigration(MigrationOptions{LegacyConfigArg: legacy, ExeDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := CommitMigration(plan, false, catalogCreationFailure{catalog: plan.TargetCatalog}); err == nil {
		t.Fatal("expected catalog publication failure")
	}
	if _, err := os.Stat(plan.TargetCatalog); !os.IsNotExist(err) {
		t.Fatal("failed catalog creation left an active file")
	}
	raw, err := os.ReadFile(filepath.Join(plan.BackupDir, "MANIFEST.json"))
	var saved MigrationPlan
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Stage != "backed_up" || saved.BackupFiles[legacy] != "config.txt" {
		t.Fatalf("failed publication has no usable backup manifest: %v", err)
	}
	auditWrite(t, legacy, "changed after failed publication")
	if _, err := RollbackMigration(plan.BackupDir, "", nil); err != nil {
		t.Fatalf("verified prepublication backup cannot restore: %v", err)
	}
}

func TestMigrationRevisionIncludesExecutableAndAbsentSources(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "config.txt")
	exe := filepath.Join(dir, "old.exe")
	auditWrite(t, legacy, "[trigger]: :a\nsource: missing.txt\n")
	auditWrite(t, exe, "executable baseline")
	plan, err := PrepareMigration(MigrationOptions{LegacyConfigArg: legacy, ExeDir: dir, LegacyEXEPath: exe})
	if err != nil {
		t.Fatal(err)
	}
	auditWrite(t, exe, "changed executable")
	if err := plan.VerifyRevision(); !errors.Is(err, ErrMigrationRevisionChanged) {
		t.Fatalf("executable change ignored: %v", err)
	}
	auditWrite(t, exe, "executable baseline")
	auditWrite(t, filepath.Join(dir, "missing.txt"), "new prompt")
	if err := plan.VerifyRevision(); !errors.Is(err, ErrMigrationRevisionChanged) {
		t.Fatalf("newly appeared source excluded from backup: %v", err)
	}
}
