package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"txp/internal/config"
)

func TestParseCLI_AndIncompatibleFlags(t *testing.T) {
	cmd, err := ParseCLI([]string{"/w", "--paused", "--verbose"}, nil)
	if err != nil || !cmd.ShowPicker || !cmd.Paused || !cmd.Verbose {
		t.Fatalf("expected valid flags, got cmd=%+v err=%v", cmd, err)
	}
	for _, bad := range [][]string{
		{"-e", "-w"},
		{"--silent", "--window"},
		{"--quiet", "--verbose"},
		{"a.txt", "b.txt"},
	} {
		if _, err := ParseCLI(bad, nil); !errors.Is(err, ErrIncompatibleFlags) {
			t.Errorf("expected ErrIncompatibleFlags for %v, got %v", bad, err)
		}
	}
}

func TestResolvePaths_PortableAndAltCatalog(t *testing.T) {
	exeDir := filepath.Join("D:\\", "txp")
	cwdDir := filepath.Join("D:\\", "work")

	// Default when catalog.json missing and config.txt exists -> LegacyTXT pointing to data/catalog.json.
	p1 := ResolvePaths(exeDir, cwdDir, "", func(p string) bool {
		return p == filepath.Join(exeDir, "config.txt")
	})
	if !p1.IsLegacyTXT || p1.CatalogPath != filepath.Join(exeDir, "data", "catalog.json") {
		t.Fatalf("unexpected default legacy resolution: %+v", p1)
	}

	// Each resolved TXT has its own data directory, including names with spaces and Unicode.
	txtArg := filepath.Join("sub", "Мои шаблоны.txt")
	p2 := ResolvePaths(exeDir, cwdDir, txtArg, nil)
	if !p2.IsLegacyTXT || p2.LegacyTXTPath != filepath.Join(cwdDir, txtArg) ||
		p2.CatalogPath != config.LegacyCatalogPath(p2.LegacyTXTPath, exeDir) {
		t.Fatalf("unexpected relative TXT resolution: %+v", p2)
	}
	other := ResolvePaths(exeDir, cwdDir, filepath.Join("sub", "Другие шаблоны.txt"), nil)
	if p2.CatalogPath == other.CatalogPath || p2.PanelsPath == other.PanelsPath ||
		p2.StatisticsPath == other.StatisticsPath || p2.LockPath == other.LockPath || p2.BackupDir == other.BackupDir {
		t.Fatalf("distinct TXT libraries share sidecars: %+v and %+v", p2, other)
	}
	upper := ResolvePaths(exeDir, cwdDir, filepath.Join("sub", "МОИ ШАБЛОНЫ.TXT"), nil)
	if p2.CatalogPath != upper.CatalogPath {
		t.Fatalf("case variations of one Windows filename split its sidecar: %+v and %+v", p2, upper)
	}

	// Explicit JSON keeps INI in ExeDir while lock/panels/stats/backups stay next to selected JSON.
	p3 := ResolvePaths(exeDir, cwdDir, filepath.Join("alt", "lib.json"), nil)
	if p3.IsLegacyTXT || p3.INIPath != filepath.Join(exeDir, "txp.ini") ||
		p3.LockPath != filepath.Join(cwdDir, "alt", "txp.lock") {
		t.Fatalf("unexpected explicit JSON resolution: %+v", p3)
	}
}

func TestSettings_PausedCLIAndSaveFailurePreservesAppliedPause(t *testing.T) {
	dir := t.TempDir()
	iniPath := filepath.Join(dir, "txp.ini")
	saved := DefaultPreferences()
	if err := SavePreferences(iniPath, saved, nil); err != nil {
		t.Fatal(err)
	}

	// --paused pauses runtime without rewriting txp.ini.
	rt := NewRuntimeSettings(saved, true)
	if rt.AppliedAutoExp {
		t.Fatal("--paused must set AppliedAutoExp=false")
	}
	reloaded, err := LoadPreferences(iniPath)
	if err != nil || !reloaded.AutoExpand {
		t.Fatalf("--paused must not rewrite saved auto_expand=true, got %+v err=%v", reloaded, err)
	}

	// If saving pause fails, AppliedAutoExp stays false (safe) with SavedDirty=true.
	badRepl := failingReplacer{}
	if err := rt.SetPause(iniPath, true, badRepl); err == nil {
		t.Fatal("expected save failure")
	}
	if rt.AppliedAutoExp || !rt.SavedDirty {
		t.Fatalf("pause save failure must keep auto_expand disabled and mark SavedDirty: %+v", rt)
	}
}

type failingReplacer struct{}

func (failingReplacer) ReplaceFile(string, string, string) error {
	return errors.New("disk_readonly")
}

func TestRotatingLogger_BoundsSizeAndRedactsNoSecrets(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "txp.log")
	rw, err := NewRotatingWriter(logPath, 128, 2)
	if err != nil {
		t.Fatal(err)
	}
	log := NewSafeLogger(rw, false)
	for i := 0; i < 10; i++ {
		log.Info("insert_attempt", "outcome", "dispatched", "seq", i)
	}
	_ = rw.Close()

	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated log .1: %v", err)
	}
	if data, _ := os.ReadFile(logPath); bytes.Contains(data, []byte("secret")) {
		t.Fatal("unexpected secret in log")
	}
}

var _ config.FileReplacer = failingReplacer{}
