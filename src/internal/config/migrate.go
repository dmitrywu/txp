package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"txp/internal/model"
)

var (
	ErrMigrationRevisionChanged = errors.New("source files changed since migration plan was prepared")
	ErrMigrationTargetExists    = errors.New("target catalog.json already exists")
)

type MigrationOptions struct {
	LegacyConfigArg string // As passed or default "config.txt"
	StartupCWD      string
	ExeDir          string
	LegacyINIPath   string // Optional
	LegacyEXEPath   string // Optional
	TargetCatalog   string // Optional override; default ExeDir/data/catalog.json or sibling catalog.json
	BackupDir       string // Optional; default beside TargetCatalog/backups/pre-migration-<ts>
	PreparedPath    string // Optional path to store/resume prepared ID mappings
	AllowOverwrite  bool
	Replacer        FileReplacer
}

type LegacySourceMapping struct {
	LegacyIndex       int                  `json:"legacy_index"`
	TemplateID        string               `json:"template_id"`
	LegacyTrigger     string               `json:"legacy_trigger"`
	LegacyKey         *string              `json:"legacy_key"`
	LegacyDescription string               `json:"legacy_description"`
	ProposedName      string               `json:"proposed_name"`
	ProposedMode      model.ActivationMode `json:"proposed_activation"`
	SourceKind        model.SourceKind     `json:"source_kind"`
	ResolvedSrcPath   string               `json:"resolved_source_path,omitempty"`
	NewCatalogPath    string               `json:"new_catalog_source_path,omitempty"`
	SourceExists      bool                 `json:"source_exists"`
	SourceBytes       int64                `json:"source_bytes,omitempty"`
	SourceSHA256      string               `json:"source_sha256,omitempty"`
	Warnings          []string             `json:"warnings,omitempty"`
}

type RevisionSnapshot struct {
	LegacyConfigPath   string            `json:"legacy_config_path"`
	LegacyConfigSHA256 string            `json:"legacy_config_sha256"`
	LegacyINIPath      string            `json:"legacy_ini_path,omitempty"`
	LegacyINISHA256    string            `json:"legacy_ini_sha256,omitempty"`
	LegacyEXEPath      string            `json:"legacy_exe_path,omitempty"`
	LegacyEXESHA256    string            `json:"legacy_exe_sha256,omitempty"`
	SourceHashes       map[string]string `json:"source_hashes"`
}

type MigrationPlan struct {
	SchemaVersion int                   `json:"schema_version"`
	LibraryID     string                `json:"library_id"`
	PreparedAt    string                `json:"prepared_at"`
	TargetCatalog string                `json:"target_catalog"`
	BackupDir     string                `json:"backup_dir"`
	BackupFiles   map[string]string     `json:"backup_files,omitempty"` // original path -> unique relative backup path
	Revision      RevisionSnapshot      `json:"revision"`
	Mappings      []LegacySourceMapping `json:"mappings"`
	Catalog       *model.Catalog        `json:"catalog"`
	Warnings      []string              `json:"warnings"`
	Stage         string                `json:"stage"` // "planned", "backed_up", "published"
}

// ResolveLegacyConfigPath resolves an old relative CLI path against StartupCWD, not global os.Getwd.
func ResolveLegacyConfigPath(arg, startupCWD, exeDir string) string {
	if arg == "" {
		return filepath.Join(exeDir, "config.txt")
	}
	if filepath.IsAbs(arg) {
		return filepath.Clean(arg)
	}
	if startupCWD != "" {
		return filepath.Clean(filepath.Join(startupCWD, arg))
	}
	return filepath.Clean(filepath.Join(exeDir, arg))
}

// PrepareMigration reads the legacy config.txt without mutating anything and produces a preview plan.
// If PreparedPath exists, previously assigned LibraryID and Template IDs are reused on resume.
func PrepareMigration(opts MigrationOptions) (*MigrationPlan, error) {
	legacyPath := ResolveLegacyConfigPath(opts.LegacyConfigArg, opts.StartupCWD, opts.ExeDir)
	rawCfg, err := os.ReadFile(legacyPath)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(rawCfg) {
		return nil, fmt.Errorf("legacy config is not valid UTF-8")
	}
	cfgHash := SHA256Hex(rawCfg)

	entries, err := parse(strings.NewReader(string(rawCfg)))
	if err != nil {
		return nil, err
	}

	legacyDir := filepath.Dir(legacyPath)
	targetCat := opts.TargetCatalog
	if targetCat == "" {
		defaultCfg := filepath.Clean(filepath.Join(opts.ExeDir, "config.txt"))
		if strings.EqualFold(filepath.Clean(legacyPath), defaultCfg) {
			targetCat = filepath.Join(opts.ExeDir, "data", "catalog.json")
		} else {
			targetCat = filepath.Join(legacyDir, "catalog.json")
		}
	}
	backupDir := opts.BackupDir
	if backupDir == "" {
		backupDir = filepath.Join(filepath.Dir(targetCat), "backups", "pre-migration-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	}

	// Reuse existing IDs if resuming from a prepared manifest.
	var prevLibID string
	prevIDs := make(map[int]string)
	if opts.PreparedPath != "" {
		if prevRaw, err := os.ReadFile(opts.PreparedPath); err == nil {
			var prev MigrationPlan
			if json.Unmarshal(prevRaw, &prev) == nil && model.IsValidUUIDv4(prev.LibraryID) && prev.Revision.LegacyConfigPath == legacyPath && prev.Revision.LegacyConfigSHA256 == cfgHash {
				prevLibID = prev.LibraryID
				for _, m := range prev.Mappings {
					if model.IsValidUUIDv4(m.TemplateID) {
						prevIDs[m.LegacyIndex] = m.TemplateID
					}
				}
			}
		}
	}

	libID := prevLibID
	if libID == "" {
		libID, err = model.NewUUIDv4()
		if err != nil {
			return nil, err
		}
	}

	rev := RevisionSnapshot{
		LegacyConfigPath:   legacyPath,
		LegacyConfigSHA256: cfgHash,
		SourceHashes:       make(map[string]string),
	}
	var warnings []string

	if opts.LegacyINIPath != "" {
		if iniBytes, err := os.ReadFile(opts.LegacyINIPath); err == nil {
			rev.LegacyINIPath = opts.LegacyINIPath
			rev.LegacyINISHA256 = SHA256Hex(iniBytes)
			if strings.Contains(strings.ToLower(string(iniBytes)), "close_to_tray = false") ||
				strings.Contains(strings.ToLower(string(iniBytes)), "close_to_tray=false") {
				warnings = append(warnings, "legacy close_to_tray=false will become background close_to_tray policy in v1")
			}
		}
	}
	if opts.LegacyEXEPath != "" {
		if exeHash, ok, err := FileSHA256(opts.LegacyEXEPath); err == nil && ok {
			rev.LegacyEXEPath = opts.LegacyEXEPath
			rev.LegacyEXESHA256 = exeHash
		}
	}

	// Precompute which triggers are prefixes of other triggers so they get Tab instead of Immediate.
	allTriggers := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Trigger != "" {
			allTriggers = append(allTriggers, e.Trigger)
		}
	}

	mappings := make([]LegacySourceMapping, 0, len(entries))
	templates := make([]model.Template, 0, len(entries))

	for idx, e := range entries {
		legIdx := idx + 1
		tplID := prevIDs[legIdx]
		if tplID == "" {
			tplID, err = model.NewUUIDv4()
			if err != nil {
				return nil, err
			}
		}

		var sc *string
		if s := strings.ToUpper(strings.TrimSpace(e.ShortcutKey)); len(s) == 1 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= '0' && s[0] <= '9')) {
			scCopy := s
			sc = &scCopy
		} else if strings.TrimSpace(e.ShortcutKey) != "" {
			warnings = append(warnings, fmt.Sprintf("entry %d (%s): invalid shortcut %q cleared", legIdx, e.Trigger, e.ShortcutKey))
		}

		mode := model.ActivationImmediate
		if e.Trigger == "" {
			mode = model.ActivationManual
			warnings = append(warnings, fmt.Sprintf("entry %d: empty trigger assigned manual activation", legIdx))
		} else {
			for j, other := range entries {
				if idx == j || other.Trigger == "" {
					continue
				}
				if strings.HasPrefix(other.Trigger, e.Trigger) && other.Trigger != e.Trigger {
					mode = model.ActivationTab
					break
				}
			}
		}
		if mode == model.ActivationTab {
			warnings = append(warnings, fmt.Sprintf("entry %d (%s): prefix conflict with longer trigger -> proposed Tab activation", legIdx, e.Trigger))
		}

		name := strings.TrimPrefix(e.Trigger, ":")
		name = strings.TrimSpace(name)
		if name == "" {
			name = strings.TrimSpace(e.Trigger)
		}
		if name == "" {
			name = fmt.Sprintf("Template %d", legIdx)
		}

		m := LegacySourceMapping{
			LegacyIndex:       legIdx,
			TemplateID:        tplID,
			LegacyTrigger:     e.Trigger,
			LegacyKey:         sc,
			LegacyDescription: e.Description,
			ProposedName:      name,
			ProposedMode:      mode,
		}

		var src model.Source
		srcTrim := strings.TrimSpace(e.Source)
		if srcTrim == "" || strings.EqualFold(srcTrim, "replace") {
			m.SourceKind = model.SourceInline
			m.SourceExists = true
			src = model.NewInlineSource(e.Replace)
		} else {
			m.SourceKind = model.SourceFile
			resolvedSrc := ResolveLegacySourcePath(legacyPath, srcTrim)
			m.ResolvedSrcPath = resolvedSrc

			newRel := resolvedSrc
			if opts.ExeDir != "" {
				if rel, err := filepath.Rel(opts.ExeDir, resolvedSrc); err == nil && !strings.HasPrefix(rel, "..") {
					newRel = filepath.ToSlash(rel)
				}
			}
			m.NewCatalogPath = newRel
			src = model.NewFileSource(newRel)

			if info, err := os.Stat(resolvedSrc); err == nil && !info.IsDir() {
				if h, ok, err := FileSHA256(resolvedSrc); err == nil && ok {
					m.SourceExists = true
					m.SourceBytes = info.Size()
					m.SourceSHA256 = h
					rev.SourceHashes[resolvedSrc] = h
				}
			} else {
				m.SourceExists = false
				msg := fmt.Sprintf("entry %d (%s): missing source file %s", legIdx, e.Trigger, resolvedSrc)
				m.Warnings = append(m.Warnings, msg)
				warnings = append(warnings, msg)
			}
		}

		triggers := []string{}
		if e.Trigger != "" {
			triggers = []string{e.Trigger}
		}
		tpl := model.Template{
			ID:          tplID,
			Name:        name,
			Description: e.Description,
			Triggers:    triggers,
			Shortcut:    sc,
			Enabled:     true,
			Activation:  mode,
			Source:      src,
			RenderMode:  model.RenderLegacy,
			Category:    nil,
			Tags:        []string{},
			Icon:        nil,
			Favorite:    false,
		}
		templates = append(templates, tpl)
		mappings = append(mappings, m)
	}

	cat := &model.Catalog{
		SchemaVersion: model.SchemaVersion,
		LibraryID:     libID,
		Templates:     templates,
	}
	if errs := model.ValidateCatalog(cat); len(errs) > 0 {
		for _, ve := range errs {
			warnings = append(warnings, "catalog validation: "+ve.Error())
		}
	}

	plan := &MigrationPlan{
		SchemaVersion: model.SchemaVersion,
		LibraryID:     libID,
		PreparedAt:    time.Now().UTC().Format(time.RFC3339),
		TargetCatalog: targetCat,
		BackupDir:     backupDir,
		Revision:      rev,
		Mappings:      mappings,
		Catalog:       cat,
		Warnings:      warnings,
		Stage:         "planned",
	}

	if opts.PreparedPath != "" {
		if err := os.MkdirAll(filepath.Dir(opts.PreparedPath), 0755); err == nil {
			if data, err := json.MarshalIndent(plan, "", "  "); err == nil {
				_ = os.WriteFile(opts.PreparedPath, append(data, '\n'), 0644)
			}
		}
	}
	return plan, nil
}

// VerifyRevision confirms that legacy config, INI, EXE, and all existing source files still match the plan.
func (p *MigrationPlan) VerifyRevision() error {
	h, ok, err := FileSHA256(p.Revision.LegacyConfigPath)
	if err != nil || !ok || h != p.Revision.LegacyConfigSHA256 {
		return fmt.Errorf("%w: config.txt modified or missing", ErrMigrationRevisionChanged)
	}
	if p.Revision.LegacyINIPath != "" {
		ih, iok, ierr := FileSHA256(p.Revision.LegacyINIPath)
		if ierr != nil || !iok || ih != p.Revision.LegacyINISHA256 {
			return fmt.Errorf("%w: txp.ini modified or missing", ErrMigrationRevisionChanged)
		}
	}
	if p.Revision.LegacyEXEPath != "" {
		h, ok, err := FileSHA256(p.Revision.LegacyEXEPath)
		if err != nil || !ok || h != p.Revision.LegacyEXESHA256 {
			return fmt.Errorf("%w: executable modified or missing", ErrMigrationRevisionChanged)
		}
	}
	for _, m := range p.Mappings {
		if m.SourceKind == model.SourceFile && !m.SourceExists {
			if _, err := os.Stat(m.ResolvedSrcPath); !os.IsNotExist(err) {
				return fmt.Errorf("%w: previously unavailable source %s changed", ErrMigrationRevisionChanged, m.ResolvedSrcPath)
			}
		}
	}
	for srcPath, wantHash := range p.Revision.SourceHashes {
		sh, sok, serr := FileSHA256(srcPath)
		if serr != nil || !sok || sh != wantHash {
			return fmt.Errorf("%w: source file %s modified or missing", ErrMigrationRevisionChanged, srcPath)
		}
	}
	return nil
}

// CommitMigration executes pre-migration backup (with manifest & hash verification) and publishes catalog.json.
func CommitMigration(plan *MigrationPlan, allowOverwrite bool, replacer FileReplacer) error {
	if plan == nil || plan.Catalog == nil {
		return errors.New("migration plan is nil")
	}
	expected, exists, err := FileSHA256(plan.TargetCatalog)
	if err != nil {
		return err
	}
	if exists && !allowOverwrite {
		return ErrMigrationTargetExists
	}
	if errs := model.ValidateCatalog(plan.Catalog); len(errs) > 0 {
		return errs[0]
	}
	if err := plan.VerifyRevision(); err != nil {
		return err
	}
	catBytes, err := json.MarshalIndent(plan.Catalog, "", "  ")
	if err != nil {
		return err
	}
	catBytes = append(catBytes, '\n')
	if _, err := ParseCatalogJSON(catBytes); err != nil {
		return fmt.Errorf("generated catalog failed strict self-check: %w", err)
	}
	if err := os.MkdirAll(plan.BackupDir, 0700); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	manifestPath := filepath.Join(plan.BackupDir, "MANIFEST.json")
	if raw, err := os.ReadFile(manifestPath); err == nil {
		var old MigrationPlan
		if json.Unmarshal(raw, &old) != nil || old.LibraryID != plan.LibraryID || old.Revision.LegacyConfigSHA256 != plan.Revision.LegacyConfigSHA256 {
			return errors.New("backup directory already contains a different migration")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	plan.BackupFiles = make(map[string]string)
	backup := func(src, rel, hash string) error {
		if _, done := plan.BackupFiles[src]; done {
			return nil
		}
		dst := filepath.Join(plan.BackupDir, filepath.FromSlash(rel))
		if err := copyAndVerify(src, dst, hash); err != nil {
			return fmt.Errorf("backup %s: %w", src, err)
		}
		plan.BackupFiles[src] = filepath.ToSlash(rel)
		return nil
	}
	if err := backup(plan.Revision.LegacyConfigPath, "config.txt", plan.Revision.LegacyConfigSHA256); err != nil {
		return err
	}
	if plan.Revision.LegacyINIPath != "" {
		if err := backup(plan.Revision.LegacyINIPath, "txp.ini", plan.Revision.LegacyINISHA256); err != nil {
			return err
		}
	}
	if plan.Revision.LegacyEXEPath != "" {
		if err := backup(plan.Revision.LegacyEXEPath, filepath.Join("binary", filepath.Base(plan.Revision.LegacyEXEPath)), plan.Revision.LegacyEXESHA256); err != nil {
			return err
		}
	}
	for _, m := range plan.Mappings {
		if m.SourceKind != model.SourceFile || !m.SourceExists {
			continue
		}
		// Every source gets a path-based directory; equal basenames never collide.
		rel := filepath.Join("sources", SHA256Hex([]byte(filepath.Clean(m.ResolvedSrcPath))), filepath.Base(m.ResolvedSrcPath))
		if err := backup(m.ResolvedSrcPath, rel, m.SourceSHA256); err != nil {
			return err
		}
	}
	if err := verifyMigrationBackups(plan, plan.BackupDir); err != nil {
		return err
	}
	plan.Stage = "backed_up"
	// A verified, usable manifest exists BEFORE the active catalog is touched.
	if err := writeMigrationManifest(plan, replacer); err != nil {
		return err
	}
	if err := plan.VerifyRevision(); err != nil {
		return err
	}
	saved := SafeSave(SafeSaveOptions{TargetPath: plan.TargetCatalog, Data: catBytes, ExpectedSHA256: expected, ExpectedAbsent: !exists, AllowCreateNew: !exists, BackupDir: filepath.Join(filepath.Dir(plan.TargetCatalog), "backups"), Replacer: replacer})
	if saved.Outcome != SaveVerified {
		return fmt.Errorf("publish catalog (%s): %w", saved.Outcome, saved.Err)
	}
	plan.Stage = "published"
	if err := writeMigrationManifest(plan, replacer); err != nil {
		return fmt.Errorf("catalog published at %s; backed-up manifest remains usable but final manifest update failed: %w", plan.TargetCatalog, err)
	}
	return nil
}

func writeMigrationManifest(plan *MigrationPlan, replacer FileReplacer) error {
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join(plan.BackupDir, "MANIFEST.json")
	hash, exists, err := FileSHA256(path)
	if err != nil {
		return err
	}
	res := SafeSave(SafeSaveOptions{TargetPath: path, Data: data, ExpectedSHA256: hash, ExpectedAbsent: !exists, AllowCreateNew: !exists, BackupDir: filepath.Join(plan.BackupDir, "manifest-history"), Replacer: replacer})
	if res.Outcome != SaveVerified {
		return fmt.Errorf("save migration manifest (%s): %w", res.Outcome, res.Err)
	}
	return nil
}

func copyAndVerify(src, dst, expectedSHA256 string) error {
	if h, exists, err := FileSHA256(dst); err != nil {
		return err
	} else if exists {
		if h == expectedSHA256 {
			return nil
		}
		return fmt.Errorf("backup destination already exists with different content: %s", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	got, ok, err := FileSHA256(dst)
	if err != nil || !ok || got != expectedSHA256 {
		return fmt.Errorf("backup verification mismatch for %s", dst)
	}
	return nil
}

func migrationBackupPath(plan *MigrationPlan, backupDir, original, legacyRelative string) (string, error) {
	rel := legacyRelative
	if len(plan.BackupFiles) > 0 {
		var ok bool
		rel, ok = plan.BackupFiles[original]
		if !ok {
			return "", fmt.Errorf("manifest has no backup mapping for %s", original)
		}
	}
	rel = filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("backup path escapes its bundle")
	}
	return filepath.Join(backupDir, rel), nil
}

func verifyMigrationBackups(plan *MigrationPlan, backupDir string) error {
	type artifact struct{ original, legacyRelative, hash string }
	files := []artifact{{plan.Revision.LegacyConfigPath, "config.txt", plan.Revision.LegacyConfigSHA256}}
	if plan.Revision.LegacyINIPath != "" {
		files = append(files, artifact{plan.Revision.LegacyINIPath, "txp.ini", plan.Revision.LegacyINISHA256})
	}
	if plan.Revision.LegacyEXEPath != "" {
		files = append(files, artifact{plan.Revision.LegacyEXEPath, filepath.Base(plan.Revision.LegacyEXEPath), plan.Revision.LegacyEXESHA256})
	}
	for path, hash := range plan.Revision.SourceHashes {
		files = append(files, artifact{path, filepath.Join("sources", filepath.Base(path)), hash})
	}
	for _, file := range files {
		path, err := migrationBackupPath(plan, backupDir, file.original, file.legacyRelative)
		if err != nil {
			return err
		}
		if hash, exists, err := FileSHA256(path); err != nil || !exists || hash != file.hash {
			return fmt.Errorf("migration backup missing or corrupted: %s", path)
		}
	}
	return nil
}

// RollbackReport records archived v1 files and restored pre-migration artifacts.
type RollbackReport struct {
	ArchivedFiles []string
	RestoredFiles []string
}

// RollbackMigration explicitly restores a pre-migration legacy backup bundle from backupDir
// after archiving current v1 catalog/panels/statistics files into archiveCurrentDir.
func RollbackMigration(backupDir, archiveCurrentDir string, replacer FileReplacer) (RollbackReport, error) {
	var rep RollbackReport
	rawManifest, err := os.ReadFile(filepath.Join(backupDir, "MANIFEST.json"))
	if err != nil {
		return rep, fmt.Errorf("read migration MANIFEST.json: %w", err)
	}
	var plan MigrationPlan
	if err := json.Unmarshal(rawManifest, &plan); err != nil {
		return rep, fmt.Errorf("parse MANIFEST.json: %w", err)
	}
	if plan.Stage != "published" && plan.Stage != "backed_up" {
		return rep, fmt.Errorf("backup bundle stage %q is incomplete for rollback", plan.Stage)
	}
	if err := verifyMigrationBackups(&plan, backupDir); err != nil {
		return rep, err
	}

	// Verify all backed-up hashes BEFORE archiving or modifying target files.
	cfgBak, err := migrationBackupPath(&plan, backupDir, plan.Revision.LegacyConfigPath, "config.txt")
	if err != nil {
		return rep, err
	}
	if h, ok, err := FileSHA256(cfgBak); err != nil || !ok || h != plan.Revision.LegacyConfigSHA256 {
		return rep, fmt.Errorf("legacy config backup missing or corrupted: %s", cfgBak)
	}
	if plan.Revision.LegacyINIPath != "" {
		iniBak, err := migrationBackupPath(&plan, backupDir, plan.Revision.LegacyINIPath, "txp.ini")
		if err != nil {
			return rep, err
		}
		if h, ok, err := FileSHA256(iniBak); err != nil || !ok || h != plan.Revision.LegacyINISHA256 {
			return rep, fmt.Errorf("legacy ini backup missing or corrupted: %s", iniBak)
		}
	}
	verifiedSources := make(map[string]struct{})
	for _, m := range plan.Mappings {
		if m.SourceKind != model.SourceFile || !m.SourceExists {
			continue
		}
		if _, ok := verifiedSources[m.ResolvedSrcPath]; ok {
			continue
		}
		verifiedSources[m.ResolvedSrcPath] = struct{}{}
		srcBak, err := migrationBackupPath(&plan, backupDir, m.ResolvedSrcPath, filepath.Join("sources", filepath.Base(m.ResolvedSrcPath)))
		if err != nil {
			return rep, err
		}
		if h, ok, err := FileSHA256(srcBak); err != nil || !ok || h != m.SourceSHA256 {
			return rep, fmt.Errorf("source backup missing or corrupted: %s", srcBak)
		}
	}

	// Archive current newer v1 state first so newer edits are preserved separately.
	if archiveCurrentDir != "" && plan.TargetCatalog != "" {
		if err := os.MkdirAll(archiveCurrentDir, 0700); err != nil {
			return rep, fmt.Errorf("create v1 archive dir: %w", err)
		}
		dataDir := filepath.Dir(plan.TargetCatalog)
		for _, name := range []string{filepath.Base(plan.TargetCatalog), "panels.json", "statistics.json"} {
			src := filepath.Join(dataDir, name)
			curHash, exists, err := FileSHA256(src)
			if err != nil {
				return rep, err
			}
			if exists {
				dst := filepath.Join(archiveCurrentDir, name)
				if err := copyAndVerify(src, dst, curHash); err != nil {
					return rep, fmt.Errorf("archive %s before rollback: %w", name, err)
				}
				rep.ArchivedFiles = append(rep.ArchivedFiles, dst)
			}
		}
	}

	// Restore backed-up config.txt, txp.ini, and external prompt sources via SafeSave.
	restoreOne := func(bakPath, targetPath, expectedSHA string) error {
		data, err := os.ReadFile(bakPath)
		if err != nil {
			return err
		}
		if SHA256Hex(data) != expectedSHA {
			return fmt.Errorf("backup changed before restoring %s", targetPath)
		}
		curHash, exists, err := FileSHA256(targetPath)
		if err != nil {
			return err
		}
		res := SafeSave(SafeSaveOptions{
			TargetPath:     targetPath,
			Data:           data,
			ExpectedSHA256: curHash,
			ExpectedAbsent: !exists,
			AllowCreateNew: !exists,
			Replacer:       replacer,
		})
		if res.Outcome != SaveVerified {
			return fmt.Errorf("restore %s (%s): %w", targetPath, res.Outcome, res.Err)
		}
		rep.RestoredFiles = append(rep.RestoredFiles, targetPath)
		return nil
	}

	if err := restoreOne(cfgBak, plan.Revision.LegacyConfigPath, plan.Revision.LegacyConfigSHA256); err != nil {
		return rep, err
	}
	if plan.Revision.LegacyINIPath != "" {
		iniBak, err := migrationBackupPath(&plan, backupDir, plan.Revision.LegacyINIPath, "txp.ini")
		if err != nil {
			return rep, err
		}
		if err := restoreOne(iniBak, plan.Revision.LegacyINIPath, plan.Revision.LegacyINISHA256); err != nil {
			return rep, err
		}
	}
	sourcePaths := make([]string, 0, len(verifiedSources))
	for p := range verifiedSources {
		sourcePaths = append(sourcePaths, p)
	}
	sort.Strings(sourcePaths)
	for _, srcPath := range sourcePaths {
		srcBak, err := migrationBackupPath(&plan, backupDir, srcPath, filepath.Join("sources", filepath.Base(srcPath)))
		if err != nil {
			return rep, err
		}
		if err := restoreOne(srcBak, srcPath, plan.Revision.SourceHashes[srcPath]); err != nil {
			return rep, err
		}
	}
	return rep, nil
}
