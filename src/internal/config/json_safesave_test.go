package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"txp/internal/model"
)

func TestRotateBackupsUsesCanonicalNamesAndTimestamps(t *testing.T) {
	dir := t.TempDir()
	const base = "catalog.json"
	now := time.Now().UTC()
	backupPath := func(timestamp time.Time) string {
		return filepath.Join(dir, base+"."+timestamp.Format(backupTimestampLayout)+".bak")
	}
	newest := backupPath(now.Add(-time.Hour))
	previous := backupPath(now.Add(-2 * time.Hour))
	expired := backupPath(now.Add(-48 * time.Hour))
	manualPaths := []string{
		filepath.Join(dir, base+".manual.bak"),
		filepath.Join(dir, base+".20260101T123456,000000000Z.bak"),
		filepath.Join(dir, base+".20260230T123456.000000000Z.bak"),
	}
	for _, path := range append([]string{newest, previous, expired}, manualPaths...) {
		if err := os.WriteFile(path, []byte("backup"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for path, modTime := range map[string]time.Time{newest: now.Add(-72 * time.Hour), expired: now} {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
	directoryPath := backupPath(now.Add(-72 * time.Hour))
	if err := os.Mkdir(directoryPath, 0700); err != nil {
		t.Fatal(err)
	}

	rotateBackups(dir, base, 10, 24*time.Hour)
	if _, err := os.Lstat(expired); !os.IsNotExist(err) {
		t.Fatalf("expired backup survived: %v", err)
	}
	if _, err := os.Lstat(previous); err != nil {
		t.Fatalf("recent backup was removed early: %v", err)
	}
	rotateBackups(dir, base, 1, 24*time.Hour)
	if _, err := os.Lstat(previous); !os.IsNotExist(err) {
		t.Fatalf("older backup survived count limit: %v", err)
	}
	for _, path := range append([]string{newest, directoryPath}, manualPaths...) {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("expected %q to survive rotation: %v", path, err)
		}
	}

	t.Run("symlink", func(t *testing.T) {
		link := backupPath(now.Add(-96 * time.Hour))
		if err := os.Symlink(newest, link); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		rotateBackups(dir, base, 1, 24*time.Hour)
		if _, err := os.Lstat(link); err != nil {
			t.Fatalf("symlink was removed: %v", err)
		}
	})
}

func TestStrictJSON_ExamplesAndNegativeCases(t *testing.T) {
	t.Run("docs_examples", func(t *testing.T) {
		catPath := filepath.Join("..", "..", "..", "docs", "txp-handoff", "architecture", "examples", "catalog.example.json")
		if _, err := os.Stat(catPath); os.IsNotExist(err) {
			t.Skip("external handoff docs examples not bundled")
		}
		panPath := filepath.Join("..", "..", "..", "docs", "txp-handoff", "architecture", "examples", "panels.example.json")
		statPath := filepath.Join("..", "..", "..", "docs", "txp-handoff", "architecture", "examples", "statistics.example.json")

		cat, _, err := ReadCatalogJSON(catPath)
		if err != nil {
			t.Fatalf("catalog.example.json failed: %v", err)
		}
		if len(cat.Templates) != 3 {
			t.Fatalf("expected 3 example templates, got %d", len(cat.Templates))
		}
		panRaw, err := os.ReadFile(panPath)
		if err != nil {
			t.Fatal(err)
		}
		panels, dangling, err := ParsePanelsJSON(panRaw, cat)
		if err != nil || len(dangling) != 0 || len(panels.Panels) != 1 {
			t.Fatalf("panels.example.json failed: err=%v dangling=%v", err, dangling)
		}
		statRaw, err := os.ReadFile(statPath)
		if err != nil {
			t.Fatal(err)
		}
		stats, err := ParseStatisticsJSON(statRaw, cat.LibraryID)
		if err != nil || len(stats.Entries) != 2 {
			t.Fatalf("statistics.example.json failed: err=%v", err)
		}

		// Migration preview 34-template catalog must also pass strict validation.
		prevPath := filepath.Join("..", "..", "..", "docs", "txp-handoff", "architecture", "examples", "migration-preview", "catalog.json")
		prevCat, _, err := ReadCatalogJSON(prevPath)
		if err != nil || len(prevCat.Templates) != 34 {
			t.Fatalf("migration-preview catalog.json failed: err=%v count=%d", err, len(prevCat.Templates))
		}
	})

	// Missing file must NOT create default catalog.
	missingPath := filepath.Join(t.TempDir(), "missing-catalog.json")
	if _, _, err := ReadCatalogJSON(missingPath); !os.IsNotExist(err) {
		t.Fatalf("expected os.IsNotExist, got %v", err)
	}
	if _, err := os.Stat(missingPath); !os.IsNotExist(err) {
		t.Fatalf("ReadCatalogJSON must not create default file")
	}

	// Negative structural & strict input layer cases.
	badInputs := map[string][]byte{
		"duplicate_key":      []byte(`{"schema_version":1,"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","templates":[]}`),
		"invalid_utf8":       []byte("{\"schema_version\":1,\"library_id\":\"\xff\"}"),
		"unpaired_surrogate": []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","templates":[{"id":"b34a36df-f657-4b6c-a690-17fa46fd1b43","name":"\ud800","description":"","triggers":[],"shortcut":null,"enabled":true,"activation":"immediate","source":{"kind":"inline","text":"x"},"render_mode":"v1","category":null,"tags":[],"icon":null,"favorite":false}]}`),
		"trailing_doc":       []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","templates":[]} {}`),
		"unknown_prop":       []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","templates":[],"extra":true}`),
		"missing_favorite":   []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","templates":[{"id":"b34a36df-f657-4b6c-a690-17fa46fd1b43","name":"A","description":"","triggers":[],"shortcut":null,"enabled":true,"activation":"immediate","source":{"kind":"inline","text":"x"},"render_mode":"v1","category":null,"tags":[],"icon":null}]}`),
		"uuid_with_newline":  []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327\n","templates":[]}`),
	}
	for name, raw := range badInputs {
		if _, err := ParseCatalogJSON(raw); err == nil {
			t.Errorf("%s: expected rejection, got nil error", name)
		}
	}

	badStats := map[string][]byte{
		"float_count":    []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","entries":[{"template_id":"b34a36df-f657-4b6c-a690-17fa46fd1b43","dispatched_insertions":0.5,"copy_count":0,"last_used_at":null}]}`),
		"overflow_count": []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","entries":[{"template_id":"b34a36df-f657-4b6c-a690-17fa46fd1b43","dispatched_insertions":9223372036854775808,"copy_count":0,"last_used_at":null}]}`),
		"bad_feb30":      []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","entries":[{"template_id":"b34a36df-f657-4b6c-a690-17fa46fd1b43","dispatched_insertions":0,"copy_count":0,"last_used_at":"2026-02-30T12:00:00Z"}]}`),
	}
	for name, raw := range badStats {
		if _, err := ParseStatisticsJSON(raw, "7c5c919a-d208-4fe3-bacc-9fbe1f7f0327"); err == nil {
			t.Errorf("stats %s: expected rejection, got nil", name)
		}
	}

	// Dangling panel link does not reject catalog/panels load; produces diagnostic only.
	danglingPanels := []byte(`{"schema_version":1,"library_id":"7c5c919a-d208-4fe3-bacc-9fbe1f7f0327","panels":[{"id":"539236c6-8931-47c6-9344-a24e35ad84f8","name":"P","rows":1,"columns":1,"cells":[{"template_id":"00000000-0000-4000-8000-000000000001","label":null,"icon":null}],"hotkey":null,"placement":null,"always_on_top":false,"auto_hide":false,"opacity":1,"show_labels":true}]}`)
	minCat := &model.Catalog{SchemaVersion: 1, LibraryID: "7c5c919a-d208-4fe3-bacc-9fbe1f7f0327"}
	pf, dang, err := ParsePanelsJSON(danglingPanels, minCat)
	if err != nil || pf == nil || len(dang) != 1 {
		t.Fatalf("expected non-fatal dangling diagnostic, got pf=%v dang=%v err=%v", pf, dang, err)
	}

	// Verify model.CheckTriggerConflicts matches DATA-CONTRACT rules.
	s := "x"
	conflicts := model.CheckTriggerConflicts([]model.Template{
		{ID: "a", Enabled: true, Activation: model.ActivationImmediate, Triggers: []string{"sum"}, Source: model.NewInlineSource(s)},
		{ID: "b", Enabled: true, Activation: model.ActivationTab, Triggers: []string{":sum"}, Source: model.NewInlineSource(s)},
	})
	if len(conflicts) != 1 || conflicts[0].Kind != model.ConflictEarlyImmediate {
		t.Fatalf("expected early_immediate conflict between sum(immediate) and :sum(tab), got %+v", conflicts)
	}
}

type failingReplacer struct {
	corruptTarget bool
	err           error
}

func (f failingReplacer) ReplaceFile(targetPath, tempPath, backupPath string) error {
	if f.corruptTarget {
		_ = os.Remove(targetPath)
	}
	return f.err
}

func TestSafeSave_ConflictsAndRecoveryPreservation(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "catalog.json")
	backupDir := filepath.Join(dir, "backups")
	v1 := []byte("version-1")
	if err := os.WriteFile(target, v1, 0644); err != nil {
		t.Fatal(err)
	}

	// 1) External modification before save -> not_saved_original_intact, external content preserved.
	vExternal := []byte("external-edit")
	if err := os.WriteFile(target, vExternal, 0644); err != nil {
		t.Fatal(err)
	}
	resConflict := SafeSave(SafeSaveOptions{
		TargetPath:     target,
		Data:           []byte("our-edit"),
		ExpectedSHA256: SHA256Hex(v1),
		BackupDir:      backupDir,
	})
	if resConflict.Outcome != SaveNotSavedIntact || !errors.Is(resConflict.Err, ErrExternalConflict) {
		t.Fatalf("expected conflict not_saved_original_intact, got %+v", resConflict)
	}
	if cur, _ := os.ReadFile(target); string(cur) != "external-edit" {
		t.Fatalf("external edit was overwritten: %q", string(cur))
	}

	// 2) Race right before ReplaceFile -> caught by PreReplaceHash recheck.
	resRace := SafeSave(SafeSaveOptions{
		TargetPath:     target,
		Data:           []byte("our-edit-2"),
		ExpectedSHA256: SHA256Hex(vExternal),
		BackupDir:      backupDir,
		PreReplaceHook: func() error {
			return os.WriteFile(target, []byte("race-edit"), 0644)
		},
	})
	if resRace.Outcome != SaveNotSavedIntact {
		t.Fatalf("race should abort safely, got %+v", resRace)
	}
	if cur, _ := os.ReadFile(target); string(cur) != "race-edit" {
		t.Fatalf("race content overwritten: %q", string(cur))
	}

	// 3) Ambiguous ReplaceFile failure -> recovery_required and temp/backup NOT deleted!
	raceHash, _, _ := FileSHA256(target)
	resRec := SafeSave(SafeSaveOptions{
		TargetPath:     target,
		Data:           []byte("our-edit-3"),
		ExpectedSHA256: raceHash,
		BackupDir:      backupDir,
		Replacer:       failingReplacer{corruptTarget: true, err: errors.New("io_fault")},
	})
	if resRec.Outcome != SaveRecoveryRequired {
		t.Fatalf("expected recovery_required, got %+v", resRec)
	}
	if _, err := os.Stat(resRec.TempPath); err != nil {
		t.Fatalf("ambiguous temp file must not be deleted on recovery_required: %v", err)
	}
	if _, err := os.Stat(resRec.BackupPath); err != nil {
		t.Fatalf("backup file must not be deleted on recovery_required: %v", err)
	}
}
