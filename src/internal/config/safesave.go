package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type SaveOutcome string

const (
	SaveVerified         SaveOutcome = "saved_verified"
	SaveNotSavedIntact   SaveOutcome = "not_saved_original_intact"
	SaveRecoveryRequired SaveOutcome = "recovery_required"
)

var (
	ErrExternalConflict = errors.New("file modified externally since loaded")
	ErrEmptyTargetPath  = errors.New("target path must not be empty")
)

const backupTimestampLayout = "20060102T150405.000000000Z"

// FileReplacer abstracts OS-level atomic/backup replacement (e.g. Win32 ReplaceFileW).
type FileReplacer interface {
	ReplaceFile(targetPath, tempPath, backupPath string) error
}

// OSRenameReplacer is a fallback FileReplacer using os.Rename (for unit tests/non-Windows).
// FileCreator publishes a prepared file only if target does not exist. Windows
// adapters use MoveFileEx without MOVEFILE_REPLACE_EXISTING.
type FileCreator interface {
	CreateFile(targetPath, tempPath string) error
}

type OSRenameReplacer struct{}

func (OSRenameReplacer) CreateFile(targetPath, tempPath string) error {
	// A hard link is an atomic, no-replace directory operation. Do not fall back
	// to Rename: it could overwrite a file created after our final check.
	if err := os.Link(tempPath, targetPath); err != nil {
		return err
	}
	_ = os.Remove(tempPath)
	return nil
}

func (OSRenameReplacer) ReplaceFile(targetPath, tempPath, backupPath string) error {
	if backupPath != "" {
		if data, err := os.ReadFile(targetPath); err == nil {
			if err := os.WriteFile(backupPath, data, 0600); err != nil {
				return err
			}
		}
	}
	return os.Rename(tempPath, targetPath)
}

type SafeSaveOptions struct {
	TargetPath     string
	Data           []byte
	ExpectedSHA256 string // Expected contents of an existing file.
	ExpectedAbsent bool   // Explicit create-only contract; any existing target is a conflict.
	AllowCreateNew bool
	BackupDir      string        // Optional directory for regular file backups.
	MaxBackups     int           // Default 10.
	MaxBackupAge   time.Duration // Default 30 days.
	PreReplaceHook func() error  // Optional hook for testing race right before replacement.
	Replacer       FileReplacer
}

type SaveResult struct {
	Outcome    SaveOutcome
	NewSHA256  string
	TempPath   string
	BackupPath string
	Err        error
	// Composite operations expose completed writes without claiming atomicity.
	TextSaved    bool
	CatalogSaved bool
}

func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func FileSHA256(path string) (string, bool, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	h := sha256.New()
	_, readErr := io.Copy(h, f)
	closeErr := f.Close()
	if readErr != nil {
		return "", false, readErr
	}
	if closeErr != nil {
		return "", false, closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

// SafeSave implements AMEND-02 verified replacement without unconditionally deleting ambiguous artifacts.
func SafeSave(opts SafeSaveOptions) SaveResult {
	if strings.TrimSpace(opts.TargetPath) == "" {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: ErrEmptyTargetPath}
	}
	if opts.Replacer == nil {
		opts.Replacer = OSRenameReplacer{}
	}
	if opts.MaxBackups <= 0 {
		opts.MaxBackups = 10
	}
	if opts.MaxBackupAge <= 0 {
		opts.MaxBackupAge = 30 * 24 * time.Hour
	}

	target := opts.TargetPath
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}

	// Step 1: Verify initial expected version before preparing temp/backup.
	curHash, exists, err := FileSHA256(target)
	if err != nil {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}
	if opts.ExpectedAbsent && exists {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: fmt.Errorf("%w: target was expected absent", ErrExternalConflict)}
	}
	if opts.ExpectedAbsent && opts.ExpectedSHA256 != "" {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: errors.New("expected absent and expected hash are mutually exclusive")}
	}
	if !exists && !opts.AllowCreateNew {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: os.ErrNotExist}
	}
	if exists && opts.ExpectedSHA256 != "" && curHash != opts.ExpectedSHA256 {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: fmt.Errorf("%w: expected %s, found %s", ErrExternalConflict, opts.ExpectedSHA256, curHash)}
	}
	if !exists && opts.ExpectedSHA256 != "" {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: fmt.Errorf("%w: expected existing file %s, but missing", ErrExternalConflict, opts.ExpectedSHA256)}
	}

	newHash := SHA256Hex(opts.Data)

	// Step 2: Create temp file in the SAME directory, write, sync, close, and verify.
	tmpFile, err := os.CreateTemp(dir, ".txp-save-*.tmp")
	if err != nil {
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}
	tmpPath := tmpFile.Name()
	cleanupTempOnSafeFail := func() {
		_ = os.Remove(tmpPath)
	}

	if _, err := tmpFile.Write(opts.Data); err != nil {
		_ = tmpFile.Close()
		cleanupTempOnSafeFail()
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanupTempOnSafeFail()
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}
	if err := tmpFile.Close(); err != nil {
		cleanupTempOnSafeFail()
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}
	tmpRead, err := os.ReadFile(tmpPath)
	if err != nil || SHA256Hex(tmpRead) != newHash {
		cleanupTempOnSafeFail()
		if err == nil {
			err = errors.New("temp file verification mismatch")
		}
		return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
	}

	// Step 3: Prepare mandatory regular backup path (when overwriting an existing file).
	var backupPath string
	if exists {
		backupDir := opts.BackupDir
		if backupDir == "" {
			backupDir = filepath.Join(dir, "backups")
		}
		if err := os.MkdirAll(backupDir, 0700); err != nil {
			cleanupTempOnSafeFail()
			return SaveResult{Outcome: SaveNotSavedIntact, Err: fmt.Errorf("backup dir unavailable: %w", err)}
		}
		base := filepath.Base(target)
		backupPath = filepath.Join(backupDir, fmt.Sprintf("%s.%s.bak", base, time.Now().UTC().Format(backupTimestampLayout)))
		existingBytes, err := os.ReadFile(target)
		if err != nil {
			cleanupTempOnSafeFail()
			return SaveResult{Outcome: SaveNotSavedIntact, Err: err}
		}
		if err := os.WriteFile(backupPath, existingBytes, 0600); err != nil {
			cleanupTempOnSafeFail()
			return SaveResult{Outcome: SaveNotSavedIntact, Err: fmt.Errorf("mandatory backup write failed: %w", err)}
		}
	}

	// Optional test hook for simulating an external write race right before replacement.
	if opts.PreReplaceHook != nil {
		if err := opts.PreReplaceHook(); err != nil {
			cleanupTempOnSafeFail()
			return SaveResult{Outcome: SaveNotSavedIntact, BackupPath: backupPath, Err: err}
		}
	}

	// Step 4: Re-verify target hash immediately before replacement.
	recheckHash, reExists, err := FileSHA256(target)
	if err != nil {
		cleanupTempOnSafeFail()
		return SaveResult{Outcome: SaveNotSavedIntact, BackupPath: backupPath, Err: err}
	}
	if exists != reExists || (exists && recheckHash != curHash) {
		// External change detected right before replacement; keep target intact and preserve backup for inspection.
		cleanupTempOnSafeFail()
		return SaveResult{
			Outcome:    SaveNotSavedIntact,
			BackupPath: backupPath,
			Err:        fmt.Errorf("%w: changed before replacement (%s -> %s)", ErrExternalConflict, curHash, recheckHash),
		}
	}

	// Step 5: Perform replacement.
	var replaceErr error
	if !exists {
		if creator, ok := opts.Replacer.(FileCreator); ok {
			replaceErr = creator.CreateFile(target, tmpPath)
		} else {
			replaceErr = (OSRenameReplacer{}).CreateFile(target, tmpPath)
		}
	} else {
		replaceErr = opts.Replacer.ReplaceFile(target, tmpPath, backupPath)
	}

	if replaceErr != nil {
		if !exists && os.IsExist(replaceErr) {
			cleanupTempOnSafeFail()
			return SaveResult{Outcome: SaveNotSavedIntact, Err: fmt.Errorf("%w: target appeared during creation", ErrExternalConflict)}
		}
		// Inspect disk state; never delete temp or backup on ambiguous failure!
		postHash, postExists, _ := FileSHA256(target)
		if exists && postExists && postHash == curHash {
			// Original file verified completely intact. Still retain backup if created or clean temp only if confirmed unused?
			// Wait: if ReplaceFile failed without touching target, clean temp ONLY if target verified intact; keep backupPath.
			cleanupTempOnSafeFail()
			return SaveResult{
				Outcome:    SaveNotSavedIntact,
				BackupPath: backupPath,
				Err:        replaceErr,
			}
		}
		if !exists && !postExists {
			cleanupTempOnSafeFail()
			return SaveResult{Outcome: SaveNotSavedIntact, Err: replaceErr}
		}
		return SaveResult{
			Outcome:    SaveRecoveryRequired,
			TempPath:   tmpPath,
			BackupPath: backupPath,
			Err:        replaceErr,
		}
	}

	// Step 6: Read back target and verify new bytes match intended SHA-256.
	finalBytes, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(finalBytes, opts.Data) {
		if err == nil {
			err = fmt.Errorf("post-replace verification mismatch (expected %s, got %s)", newHash, SHA256Hex(finalBytes))
		}
		return SaveResult{
			Outcome:    SaveRecoveryRequired,
			TempPath:   tmpPath,
			BackupPath: backupPath,
			Err:        err,
		}
	}

	// Clean up temp if replacer left anything behind, then rotate regular backups only after verified save.
	_ = os.Remove(tmpPath)
	if backupPath != "" {
		rotateBackups(filepath.Dir(backupPath), filepath.Base(target), opts.MaxBackups, opts.MaxBackupAge)
	}

	return SaveResult{
		Outcome:    SaveVerified,
		NewSHA256:  newHash,
		BackupPath: backupPath,
	}
}

func rotateBackups(backupDir, baseName string, maxCount int, maxAge time.Duration) {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return
	}
	prefix := baseName + "."
	const suffix = ".bak"
	type bak struct {
		path      string
		timestamp time.Time
	}
	var baks []bak
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		timestamp, hasPrefix := strings.CutPrefix(name, prefix)
		timestamp, hasSuffix := strings.CutSuffix(timestamp, suffix)
		if !hasPrefix || !hasSuffix {
			continue
		}
		created, err := time.Parse(backupTimestampLayout, timestamp)
		if err != nil || created.Format(backupTimestampLayout) != timestamp {
			continue
		}
		baks = append(baks, bak{path: filepath.Join(backupDir, name), timestamp: created})
	}
	if len(baks) <= 1 {
		return
	}
	sort.Slice(baks, func(i, j int) bool {
		return baks[i].timestamp.After(baks[j].timestamp) // newest first
	})
	cutoff := time.Now().Add(-maxAge)
	for i := 1; i < len(baks); i++ { // Never remove the newest valid backup (index 0).
		if i >= maxCount || baks[i].timestamp.Before(cutoff) {
			info, err := os.Lstat(baks[i].path)
			if err == nil && info.Mode().IsRegular() {
				_ = os.Remove(baks[i].path)
			}
		}
	}
}
