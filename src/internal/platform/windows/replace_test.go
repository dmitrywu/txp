//go:build windows

package windows

import (
	"os"
	"path/filepath"
	"testing"

	"txp/internal/config"
)

func TestSafeSaveWithWin32ReplaceFileW(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "catalog.json")
	backupDir := filepath.Join(dir, "backups")

	initial := []byte(`{"schema_version":1,"v":1}`)
	if err := os.WriteFile(target, initial, 0644); err != nil {
		t.Fatal(err)
	}
	res := config.SafeSave(config.SafeSaveOptions{
		TargetPath:     target,
		Data:           []byte(`{"schema_version":1,"v":2}`),
		ExpectedSHA256: config.SHA256Hex(initial),
		BackupDir:      backupDir,
		Replacer:       WinFileReplacer{},
	})
	if res.Outcome != config.SaveVerified || res.Err != nil {
		t.Fatalf("SafeSave with ReplaceFileW failed: %+v", res)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"schema_version":1,"v":2}` {
		t.Fatalf("unexpected target bytes: %q err=%v", string(got), err)
	}
	bak, err := os.ReadFile(res.BackupPath)
	if err != nil || string(bak) != string(initial) {
		t.Fatalf("backup did not preserve displaced version: %q err=%v", string(bak), err)
	}
}

func TestCreateFilePublishesWithoutClobberingAppearedTarget(t *testing.T) {
	dir := t.TempDir()
	target, temp := filepath.Join(dir, "catalog.json"), filepath.Join(dir, "pending.tmp")
	if err := os.WriteFile(temp, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (WinFileReplacer{}).CreateFile(target, temp); err != nil {
		t.Fatalf("initial publish: %v", err)
	}
	if err := os.WriteFile(temp, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (WinFileReplacer{}).CreateFile(target, temp); err == nil {
		t.Fatal("CreateFile replaced an appeared target")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "new" {
		t.Fatalf("target was clobbered: %q, %v", got, err)
	}
	if _, err := os.Stat(temp); err != nil {
		t.Fatalf("failed publish consumed the pending file: %v", err)
	}
}
