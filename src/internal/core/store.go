package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"txp/internal/config"
	"txp/internal/engine"
	"txp/internal/model"
	"txp/internal/proto/insertproto"
	"txp/internal/trigger"
)

const DefaultMaxSourceBytes = config.DefaultMaxSourceBytes

var (
	ErrStaleGeneration  = errors.New("stale snapshot generation cannot overwrite newer publication")
	ErrTemplateNotFound = errors.New("template not found")
	ErrSourceTooLarge   = config.ErrSourceTooLarge
	ErrEditConflict     = errors.New("catalog or source modified externally since BeginEdit")
)

// RuntimeSnapshot is an immutable, consistent view of catalog + trigger index + panel diagnostics.
type RuntimeSnapshot struct {
	Generation        uint64
	Catalog           *model.Catalog
	CatalogSHA256     string
	PanelsSHA256      string
	Panels            *model.PanelsFile
	DanglingPanelRefs []string
	Index             *trigger.Index
	LoadedAt          time.Time
}

// EditSession captures template metadata, content, and expected file versions at BeginEdit.
type EditSession struct {
	Template       model.Template
	Text           string
	BaseGeneration uint64
	CatalogSHA256  string
	SourcePath     string
	SourceSHA256   string
	OrigLineEnding string // "\r\n" or "\n"
	OrigHasBOM     bool
	baseline       model.Template
	libraryID      string
	catalogPath    string
}

// Store is the single serialized owner of RuntimeSnapshot publication and template operations.
type Store struct {
	catalogPath   string
	panelsPath    string
	sourceBaseDir string
	backupDir     string
	replacer      config.FileReplacer
	maxSourceSize int

	mu           sync.Mutex
	current      atomic.Pointer[RuntimeSnapshot]
	nextGen      uint64
	initialized  bool
	activeLegacy bool
	legacyPath   string
}

func NewStore(catalogPath, panelsPath, sourceBaseDir, backupDir string, replacer config.FileReplacer) *Store {
	if replacer == nil {
		replacer = config.OSRenameReplacer{}
	}
	return &Store{
		catalogPath:   catalogPath,
		panelsPath:    panelsPath,
		sourceBaseDir: sourceBaseDir,
		backupDir:     backupDir,
		replacer:      replacer,
		maxSourceSize: DefaultMaxSourceBytes,
	}
}

func (s *Store) Current() *RuntimeSnapshot {
	return s.current.Load()
}

// LoadFromDisk explicitly activates the JSON catalog after a successful read.
// Reading, validation and publication share the mutation lock: an older read can
// never overtake a completed save. Invalid data keeps the last good snapshot.
func (s *Store) LoadFromDisk() (*RuntimeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, err := s.loadJSONLocked()
	if err == nil {
		s.activeLegacy = false
		s.initialized = true
	}
	return snap, err
}

func (s *Store) loadJSONLocked() (*RuntimeSnapshot, error) {
	cat, rawCat, err := config.ReadCatalogJSON(s.catalogPath)
	if err != nil {
		return nil, err
	}
	var pf *model.PanelsFile
	var dangling []string
	var panHash string
	if s.panelsPath != "" {
		raw, readErr := os.ReadFile(s.panelsPath)
		if readErr == nil {
			pf, dangling, err = config.ParsePanelsJSON(raw, cat)
			if err != nil {
				return nil, err
			}
			panHash = config.SHA256Hex(raw)
		} else if !os.IsNotExist(readErr) {
			return nil, readErr
		}
	}
	catHash := config.SHA256Hex(rawCat)
	cur := s.current.Load()
	if cur != nil && !s.activeLegacy {
		if cur.CatalogSHA256 == catHash && cur.PanelsSHA256 == panHash {
			return cur, nil
		}
		if reflect.DeepEqual(cur.Catalog, cat) && reflect.DeepEqual(cur.Panels, pf) {
			// Formatting-only disk changes refresh CAS hashes without a new semantic revision.
			refreshed := *cur
			refreshed.CatalogSHA256 = catHash
			refreshed.PanelsSHA256 = panHash
			refreshed.LoadedAt = time.Now()
			s.current.Store(&refreshed)
			return &refreshed, nil
		}
	}
	return s.publishCandidateLocked(0, cat, catHash, pf, panHash, dangling)
}

// PublishCandidate preserves the explicit optimistic-publication API. Production
// disk reloads instead use loadJSONLocked and skip unchanged file revisions.
func (s *Store) PublishCandidate(expectedBaseGen uint64, cat *model.Catalog, catHash string, pf *model.PanelsFile, dangling []string) (*RuntimeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expectedBaseGen == 0 && s.current.Load() != nil {
		return nil, fmt.Errorf("%w: a published store requires an explicit baseline", ErrStaleGeneration)
	}
	panHash := ""
	if cur := s.current.Load(); cur != nil && reflect.DeepEqual(cur.Panels, pf) {
		panHash = cur.PanelsSHA256
	}
	return s.publishCandidateLocked(expectedBaseGen, cat, catHash, pf, panHash, dangling)
}

func (s *Store) publishCandidateLocked(expectedBaseGen uint64, cat *model.Catalog, catHash string, pf *model.PanelsFile, panHash string, dangling []string) (*RuntimeSnapshot, error) {
	if errs := model.ValidateCatalog(cat); len(errs) > 0 {
		return nil, errs[0]
	}
	if pf != nil {
		errs, d := model.ValidatePanels(pf, cat)
		if len(errs) > 0 {
			return nil, errs[0]
		}
		dangling = d
	}
	cur := s.current.Load()
	var curGen uint64
	if cur != nil {
		curGen = cur.Generation
	}
	if expectedBaseGen != 0 && expectedBaseGen != curGen {
		return nil, fmt.Errorf("%w: base=%d current=%d", ErrStaleGeneration, expectedBaseGen, curGen)
	}
	idx := trigger.BuildIndex(cat)
	if cur != nil && cur.Index.SameRules(idx) {
		idx = cur.Index
	}
	s.nextGen++
	snap := &RuntimeSnapshot{
		Generation: s.nextGen, Catalog: cloneCatalog(cat), CatalogSHA256: catHash,
		Panels: clonePanels(pf), PanelsSHA256: panHash,
		DanglingPanelRefs: append([]string(nil), dangling...), Index: idx, LoadedAt: time.Now(),
	}
	s.current.Store(snap)
	return snap, nil
}

// FindTemplate resolves a template by ID from the current immutable snapshot.
func (s *Store) FindTemplate(id string) (model.Template, uint64, bool) {
	snap := s.current.Load()
	if snap == nil || snap.Catalog == nil {
		return model.Template{}, 0, false
	}
	for _, t := range snap.Catalog.Templates {
		if t.ID == id {
			return CloneTemplate(t), snap.Generation, true
		}
	}
	return model.Template{}, snap.Generation, false
}

// ResolveSourcePath resolves a File source relative to sourceBaseDir (ExeDir for v1).
func (s *Store) ResolveSourcePath(relOrAbs string) string {
	if filepath.IsAbs(relOrAbs) {
		return filepath.Clean(relOrAbs)
	}
	return filepath.Clean(filepath.Join(s.sourceBaseDir, filepath.FromSlash(strings.ReplaceAll(relOrAbs, "\\", "/"))))
}

// ReadSourceText loads Inline or File text on demand without caching inaccessible files.
func (s *Store) ReadSourceText(tpl model.Template) (string, string, string, error) {
	switch tpl.Source.Kind {
	case model.SourceInline:
		if tpl.Source.Text == nil {
			return "", "", "", errors.New("inline text missing")
		}
		if !utf8.ValidString(*tpl.Source.Text) || strings.ContainsRune(*tpl.Source.Text, 0) {
			return "", "", "", engine.ErrInvalidTextUTF8
		}
		return *tpl.Source.Text, "", "", nil
	case model.SourceFile:
		if tpl.Source.Path == nil || !model.IsSafeLocalPath(*tpl.Source.Path) {
			return "", "", "", errors.New("invalid file source path")
		}
		abs := s.ResolveSourcePath(*tpl.Source.Path)
		raw, err := config.ReadLimitedSource(abs, s.maxSourceSize)
		if err != nil {
			return "", abs, "", err
		}
		if !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0) {
			return "", abs, "", engine.ErrInvalidTextUTF8
		}
		return string(raw), abs, config.SHA256Hex(raw), nil
	default:
		return "", "", "", errors.New("unknown source kind")
	}
}

// BeginEdit loads an editable session with baseline catalog & source hashes.
func (s *Store) BeginEdit(templateID string) (*EditSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := s.current.Load()
	if snap == nil || snap.Catalog == nil {
		return nil, ErrTemplateNotFound
	}
	tpl, ok := templateByID(snap.Catalog, templateID)
	if !ok {
		return nil, ErrTemplateNotFound
	}
	rawText, absPath, srcHash, err := s.ReadSourceText(tpl)
	if err != nil {
		return nil, err
	}
	hasBOM := strings.HasPrefix(rawText, "\ufeff")
	clean := strings.TrimPrefix(rawText, "\ufeff")
	eol := "\n"
	if strings.Contains(clean, "\r\n") {
		eol = "\r\n"
		clean = strings.ReplaceAll(clean, "\r\n", "\n")
	}
	return &EditSession{Template: CloneTemplate(tpl), Text: clean,
		BaseGeneration: snap.Generation, CatalogSHA256: snap.CatalogSHA256,
		SourcePath: absPath, SourceSHA256: srcHash, OrigLineEnding: eol, OrigHasBOM: hasBOM,
		baseline: CloneTemplate(tpl), libraryID: snap.Catalog.LibraryID, catalogPath: s.catalogPath}, nil
}

// TemplatesSharingSource returns names of other templates pointing to the same resolved File source.
func (s *Store) TemplatesSharingSource(templateID string) []string {
	tpl, _, ok := s.FindTemplate(templateID)
	if !ok || tpl.Source.Kind != model.SourceFile || tpl.Source.Path == nil {
		return nil
	}
	targetAbs := s.ResolveSourcePath(*tpl.Source.Path)
	snap := s.current.Load()
	if snap == nil || snap.Catalog == nil {
		return nil
	}
	var names []string
	for _, other := range snap.Catalog.Templates {
		if other.ID == templateID || other.Source.Kind != model.SourceFile || other.Source.Path == nil {
			continue
		}
		if strings.EqualFold(s.ResolveSourcePath(*other.Source.Path), targetAbs) {
			names = append(names, other.Name)
		}
	}
	return names
}

// RefreshConflictBaseline is used only after an explicit overwrite decision.
// A changed source location requires reopening the editor instead of writing to
// an unexpectedly different file.
func (sess *EditSession) RefreshConflictBaseline(s *Store) error {
	if sess == nil || s == nil {
		return errors.New("nil session or store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeLegacy {
		return errors.New("metadata editing requires JSON migration")
	}
	snap, err := s.loadJSONLocked()
	if err != nil {
		return err
	}
	tpl, ok := templateByID(snap.Catalog, sess.Template.ID)
	if !ok {
		return ErrTemplateNotFound
	}
	if !sameSourceLocation(tpl.Source, sess.Template.Source) {
		return fmt.Errorf("%w: source location changed; reopen the template", ErrEditConflict)
	}
	sess.BaseGeneration = snap.Generation
	sess.CatalogSHA256 = snap.CatalogSHA256
	sess.baseline = CloneTemplate(tpl)
	sess.Template = CloneTemplate(tpl)
	sess.libraryID = snap.Catalog.LibraryID
	sess.catalogPath = s.catalogPath
	if tpl.Source.Kind == model.SourceFile {
		h, exists, err := config.FileSHA256(sess.SourcePath)
		if err != nil {
			return err
		}
		if !exists {
			return os.ErrNotExist
		}
		sess.SourceSHA256 = h
	}
	return nil
}

// SaveEdit preserves the text-only API; full-card editing uses SaveTemplateEdit.
func (s *Store) SaveEdit(sess *EditSession, newText string) config.SaveResult {
	if sess == nil {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: errors.New("nil edit session")}
	}
	return s.SaveTemplateEdit(sess, sess.Template, newText)
}

// SaveTemplateEdit saves one template's metadata and text using their actual
// baselines. Unrelated templates/panels may change while this editor is open.
// For File sources both writes are validated before the first write. A completed
// text write followed by a failed catalog write is reported as partial recovery;
// the source baseline is advanced so the user's still-open draft can be retried.
func (s *Store) SaveTemplateEdit(sess *EditSession, edited model.Template, newText string) config.SaveResult {
	fail := func(err error) config.SaveResult {
		return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: err}
	}
	if sess == nil {
		return fail(errors.New("nil edit session"))
	}
	if !utf8.ValidString(newText) || strings.ContainsRune(newText, 0) {
		return fail(engine.ErrInvalidTextUTF8)
	}
	if edited.ID != sess.Template.ID {
		return fail(errors.New("template identity cannot change"))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeLegacy {
		return fail(errors.New("metadata editing requires JSON migration"))
	}
	cur, err := s.loadJSONLocked()
	if err != nil {
		return fail(err)
	}
	if cur.Catalog.LibraryID != sess.libraryID || s.catalogPath != sess.catalogPath {
		return fail(ErrEditConflict)
	}
	current, ok := templateByID(cur.Catalog, edited.ID)
	if !ok {
		return fail(ErrTemplateNotFound)
	}
	if !reflect.DeepEqual(current, sess.baseline) {
		return fail(ErrEditConflict)
	}
	if !sameSourceLocation(edited.Source, sess.baseline.Source) {
		return fail(errors.New("change storage using the explicit conversion action"))
	}
	eol := sess.OrigLineEnding
	if eol == "" {
		eol = "\n"
	}
	formatted := strings.ReplaceAll(strings.ReplaceAll(newText, "\r\n", "\n"), "\n", eol)
	if sess.OrigHasBOM && !strings.HasPrefix(formatted, "\ufeff") {
		formatted = "\ufeff" + formatted
	}
	candidate := CloneTemplate(edited)
	if candidate.Source.Kind == model.SourceInline {
		candidate.Source = model.NewInlineSource(formatted)
	}
	if candidate.Source.Kind == model.SourceFile && len(formatted) > s.maxSourceSize {
		return fail(ErrSourceTooLarge)
	}
	nextCat := cloneCatalog(cur.Catalog)
	for i := range nextCat.Templates {
		if nextCat.Templates[i].ID == candidate.ID {
			nextCat.Templates[i] = candidate
			break
		}
	}
	catBytes, err := validatedCatalogBytes(nextCat)
	if err != nil {
		return fail(err)
	}
	catalogChanged := !reflect.DeepEqual(cur.Catalog, nextCat)
	// An explicit overwrite may advance the source hash while keeping the
	// visible draft unchanged. Compare the intended bytes with that baseline,
	// so metadata-only drafts still overwrite the text the user confirmed.
	textChanged := config.SHA256Hex([]byte(formatted)) != sess.SourceSHA256
	if candidate.Source.Kind == model.SourceFile {
		h, exists, err := config.FileSHA256(sess.SourcePath)
		if err != nil {
			return fail(err)
		}
		if !exists || h != sess.SourceSHA256 {
			return fail(ErrEditConflict)
		}
	}
	result := config.SaveResult{Outcome: config.SaveVerified, NewSHA256: cur.CatalogSHA256}
	if candidate.Source.Kind == model.SourceFile && textChanged {
		result = config.SafeSave(config.SafeSaveOptions{TargetPath: sess.SourcePath, Data: []byte(formatted), ExpectedSHA256: sess.SourceSHA256, BackupDir: s.backupDir, Replacer: s.replacer})
		if result.Outcome != config.SaveVerified {
			return result
		}
		result.TextSaved = true
		sess.Text = newText
		sess.SourceSHA256 = result.NewSHA256
	}
	if catalogChanged {
		saved := config.SafeSave(config.SafeSaveOptions{TargetPath: s.catalogPath, Data: catBytes, ExpectedSHA256: cur.CatalogSHA256, BackupDir: s.backupDir, Replacer: s.replacer})
		if saved.Outcome != config.SaveVerified {
			if result.TextSaved {
				saved.Outcome = config.SaveRecoveryRequired
				saved.TextSaved = true
				saved.Err = fmt.Errorf("text saved, template properties not saved: %w", saved.Err)
			}
			return saved
		}
		result = saved
		result.CatalogSaved = true
		if candidate.Source.Kind == model.SourceFile && textChanged {
			result.TextSaved = true
		}
		cur, err = s.publishCandidateLocked(cur.Generation, nextCat, saved.NewSHA256, cur.Panels, cur.PanelsSHA256, cur.DanglingPanelRefs)
		if err != nil {
			result.Outcome = config.SaveRecoveryRequired
			result.Err = err
			return result
		}
	}
	if candidate.Source.Kind == model.SourceInline {
		result.TextSaved = true
	}
	sess.Template = CloneTemplate(candidate)
	sess.baseline = CloneTemplate(candidate)
	sess.Text = newText
	sess.BaseGeneration = cur.Generation
	sess.CatalogSHA256 = cur.CatalogSHA256
	return result
}

func sameSourceLocation(a, b model.Source) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Kind == model.SourceInline {
		return true
	}
	return a.Path != nil && b.Path != nil && *a.Path == *b.Path
}

func templateByID(cat *model.Catalog, id string) (model.Template, bool) {
	if cat != nil {
		for _, t := range cat.Templates {
			if t.ID == id {
				return CloneTemplate(t), true
			}
		}
	}
	return model.Template{}, false
}

func validatedCatalogBytes(cat *model.Catalog) ([]byte, error) {
	if errs := model.ValidateCatalog(cat); len(errs) > 0 {
		return nil, errs[0]
	}
	raw, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if _, err = config.ParseCatalogJSON(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// CloneTemplate returns a fully independent editable value.
func CloneTemplate(t model.Template) model.Template {
	return cloneCatalog(&model.Catalog{Templates: []model.Template{t}}).Templates[0]
}

// ExecuteTemplateInsert prepares a fixed template snapshot + source + render and runs Executor.ExecuteInsert.
func (s *Store) ExecuteTemplateInsert(ctx context.Context, exec *insertproto.Executor, templateID string, backspaces int, target insertproto.TargetContext, allowEnter bool) (insertproto.InsertReport, error) {
	tpl, _, ok := s.FindTemplate(templateID)
	if !ok {
		return insertproto.InsertReport{Input: insertproto.InputNotDispatched, Clipboard: insertproto.ClipboardUnchanged, Reason: "template_not_found"}, ErrTemplateNotFound
	}
	raw, _, _, err := s.ReadSourceText(tpl)
	if err != nil {
		return insertproto.InsertReport{Input: insertproto.InputNotDispatched, Clipboard: insertproto.ClipboardUnchanged, Reason: "source_unavailable"}, err
	}
	now := time.Now()
	renderedMeta, err := engine.InspectTemplate(raw, tpl.RenderMode)
	if err != nil {
		return insertproto.InsertReport{Input: insertproto.InputNotDispatched, Clipboard: insertproto.ClipboardUnchanged, Reason: err.Error()}, err
	}
	if !renderedMeta.NeedsClipboard {
		rendered, err := engine.RenderTemplate(raw, engine.RenderOptions{Mode: tpl.RenderMode, Now: now})
		if err != nil {
			return insertproto.InsertReport{Input: insertproto.InputNotDispatched, Clipboard: insertproto.ClipboardUnchanged, Reason: err.Error()}, err
		}
		rep := exec.ExecuteInsert(ctx, insertproto.InsertRequest{
			TemplateID:      tpl.ID,
			Backspaces:      backspaces,
			RenderedText:    rendered.Text,
			UseClipboardVar: false,
			HasActiveCursor: rendered.HasActiveCursor,
			CursorTailSteps: rendered.CursorTailRunes,
			CursorSupported: rendered.CursorSupported,
			AllowEnter:      allowEnter && !rendered.HasActiveCursor,
			Target:          target,
			RestoreDelay:    180 * time.Millisecond,
			ModifierWait:    350 * time.Millisecond,
		})
		return rep, nil
	}

	rep := exec.ExecuteInsert(ctx, insertproto.InsertRequest{
		TemplateID:      tpl.ID,
		Backspaces:      backspaces,
		UseClipboardVar: true,
		RenderWithClipboard: func(clip string) (string, int, bool, error) {
			r, err := engine.RenderTemplate(raw, engine.RenderOptions{Mode: tpl.RenderMode, Now: now, ClipboardText: &clip})
			if err != nil {
				return "", 0, false, err
			}
			return r.Text, r.CursorTailRunes, r.CursorSupported, nil
		},
		HasActiveCursor: renderedMeta.HasActiveCursor,
		AllowEnter:      allowEnter && !renderedMeta.HasActiveCursor,
		Target:          target,
		RestoreDelay:    180 * time.Millisecond,
		ModifierWait:    350 * time.Millisecond,
	})
	return rep, nil
}

// ExecuteTemplateCopy prepares a template for explicit Copy without target window or SendInput.
func (s *Store) ExecuteTemplateCopy(ctx context.Context, exec *insertproto.Executor, templateID string, clipRead func(context.Context) (string, bool, bool, error)) (insertproto.CopyReport, error) {
	tpl, _, ok := s.FindTemplate(templateID)
	if !ok {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "template_not_found"}, ErrTemplateNotFound
	}
	raw, _, _, err := s.ReadSourceText(tpl)
	if err != nil {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "source_unavailable"}, err
	}
	now := time.Now()
	meta, err := engine.InspectTemplate(raw, tpl.RenderMode)
	if err != nil {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: err.Error()}, err
	}
	var clipTextPtr *string
	if meta.NeedsClipboard {
		if clipRead == nil {
			return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "clipboard_reader_missing"}, engine.ErrClipboardValueMissing
		}
		txt, hasText, empty, err := clipRead(ctx)
		if err != nil {
			return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: err.Error()}, err
		}
		if !hasText && !empty {
			return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "clipboard_var_no_text"}, engine.ErrClipboardValueMissing
		}
		clipTextPtr = &txt
	}
	rendered, err := engine.RenderTemplate(raw, engine.RenderOptions{
		Mode:          tpl.RenderMode,
		Now:           now,
		ClipboardText: clipTextPtr,
		ForCopy:       true,
	})
	if err != nil {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: err.Error()}, err
	}
	return exec.ExecuteCopy(ctx, rendered.Text, false), nil
}

func cloneCatalog(c *model.Catalog) *model.Catalog {
	if c == nil {
		return nil
	}
	out := &model.Catalog{
		SchemaVersion: c.SchemaVersion,
		LibraryID:     c.LibraryID,
		Templates:     make([]model.Template, len(c.Templates)),
	}
	for i, t := range c.Templates {
		cp := t
		cp.Triggers = append([]string{}, t.Triggers...)
		cp.Tags = append([]string{}, t.Tags...)
		if t.Shortcut != nil {
			v := *t.Shortcut
			cp.Shortcut = &v
		}
		if t.Category != nil {
			v := *t.Category
			cp.Category = &v
		}
		if t.Icon != nil {
			v := *t.Icon
			cp.Icon = &v
		}
		if t.Source.Text != nil {
			v := *t.Source.Text
			cp.Source.Text = &v
		}
		if t.Source.Path != nil {
			v := *t.Source.Path
			cp.Source.Path = &v
		}
		out.Templates[i] = cp
	}
	return out
}
