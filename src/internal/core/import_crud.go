package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"txp/internal/config"
	"txp/internal/model"
)

type FilterOptions struct {
	Query       string
	Category    string // Empty = all; "(none)" = uncategorized
	Tag         string
	OnlyFavs    bool
	OnlyEnabled bool
}

// FilterTemplates returns templates matching query and Stage 6 library organization filters.
func (s *Store) FilterTemplates(opts FilterOptions) []model.Template {
	snap := s.current.Load()
	if snap == nil || snap.Catalog == nil {
		return nil
	}
	needle := strings.ToLower(strings.TrimSpace(opts.Query))
	out := make([]model.Template, 0, len(snap.Catalog.Templates))
	for _, t := range snap.Catalog.Templates {
		if opts.OnlyFavs && !t.Favorite {
			continue
		}
		if opts.OnlyEnabled && !t.Enabled {
			continue
		}
		if opts.Category != "" {
			if opts.Category == "(none)" {
				if t.Category != nil {
					continue
				}
			} else if t.Category == nil || *t.Category != opts.Category {
				continue
			}
		}
		if opts.Tag != "" {
			hasTag := false
			for _, tg := range t.Tags {
				if strings.EqualFold(tg, opts.Tag) {
					hasTag = true
					break
				}
			}
			if !hasTag {
				continue
			}
		}
		if needle != "" {
			hay := strings.ToLower(t.Name + " " + strings.Join(t.Triggers, " ") + " " + t.Description + " " + strings.Join(t.Tags, " "))
			if t.Category != nil {
				hay += " " + strings.ToLower(*t.Category)
			}
			if t.Shortcut != nil {
				hay += " " + strings.ToLower(*t.Shortcut)
			}
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		out = append(out, CloneTemplate(t))
	}
	return out
}

// Categories returns sorted unique category labels currently present in the catalog.
func (s *Store) Categories() []string {
	snap := s.current.Load()
	if snap == nil || snap.Catalog == nil {
		return nil
	}
	seen := map[string]struct{}{}
	for _, t := range snap.Catalog.Templates {
		if t.Category != nil && *t.Category != "" {
			seen[*t.Category] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UpdateTemplate validates and updates an existing template (preserving its permanent ID).
func (s *Store) UpdateTemplate(updated model.Template) config.SaveResult {
	return s.mutateCatalog(func(cat *model.Catalog) error {
		for i := range cat.Templates {
			if cat.Templates[i].ID == updated.ID {
				cat.Templates[i] = updated
				return nil
			}
		}
		return ErrTemplateNotFound
	})
}

// UpdateTemplateIfUnchanged saves metadata without opening the source. It can
// repair paths/properties even when a File source is currently unavailable.
func (s *Store) UpdateTemplateIfUnchanged(base, updated model.Template) config.SaveResult {
	if base.ID != updated.ID {
		return saveFailure(errors.New("template identity cannot change"))
	}
	base = CloneTemplate(base)
	updated = CloneTemplate(updated)
	return s.mutateCatalog(func(cat *model.Catalog) error {
		for i, t := range cat.Templates {
			if t.ID == base.ID {
				if !reflect.DeepEqual(CloneTemplate(t), base) {
					return ErrEditConflict
				}
				cat.Templates[i] = updated
				return nil
			}
		}
		return ErrTemplateNotFound
	})
}

// MoveTemplate moves a template up (-1) or down (+1) in the persisted templates order.
func (s *Store) MoveTemplate(templateID string, delta int) config.SaveResult {
	return s.mutateCatalog(func(cat *model.Catalog) error {
		idx := -1
		for i := range cat.Templates {
			if cat.Templates[i].ID == templateID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return ErrTemplateNotFound
		}
		dst := idx + delta
		if dst < 0 || dst >= len(cat.Templates) {
			return nil
		}
		cat.Templates[idx], cat.Templates[dst] = cat.Templates[dst], cat.Templates[idx]
		return nil
	})
}

// ConvertInlineToFile writes the prompt file first via SafeSave, then switches the catalog source to File.
func (s *Store) ConvertInlineToFile(templateID, relOrAbsPath string) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.catalogMutationBaseLocked()
	if err != nil {
		return saveFailure(err)
	}
	tpl, ok := templateByID(cur.Catalog, templateID)
	if !ok {
		return saveFailure(ErrTemplateNotFound)
	}
	if tpl.Source.Kind != model.SourceInline || tpl.Source.Text == nil {
		return saveFailure(errors.New("template is not inline"))
	}
	if !model.IsSafeLocalPath(relOrAbsPath) {
		return saveFailure(errors.New("invalid target file path"))
	}
	text := *tpl.Source.Text
	if len(text) > s.maxSourceSize {
		return saveFailure(ErrSourceTooLarge)
	}
	abs := s.ResolveSourcePath(relOrAbsPath)
	stored := abs
	if rel, e := filepath.Rel(s.sourceBaseDir, abs); e == nil && !strings.HasPrefix(rel, "..") {
		stored = filepath.ToSlash(rel)
	}
	next := cloneCatalog(cur.Catalog)
	for i := range next.Templates {
		if next.Templates[i].ID == templateID {
			next.Templates[i].Source = model.NewFileSource(stored)
			break
		}
	}
	if _, err := validatedCatalogBytes(next); err != nil {
		return saveFailure(err)
	}
	created := config.SafeSave(config.SafeSaveOptions{TargetPath: abs, Data: []byte(text), ExpectedAbsent: true, AllowCreateNew: true, BackupDir: s.backupDir, Replacer: s.replacer})
	if created.Outcome != config.SaveVerified {
		return created
	}
	result := s.saveCatalogLocked(cur, next)
	result.TextSaved = true
	if result.Outcome != config.SaveVerified {
		result.Outcome = config.SaveRecoveryRequired
		result.Err = fmt.Errorf("source saved at %s; template still inline: %w", abs, result.Err)
	}
	return result
}

// ConvertFileToInline switches a File template to Inline without deleting its file.
func (s *Store) ConvertFileToInline(templateID string) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.catalogMutationBaseLocked()
	if err != nil {
		return saveFailure(err)
	}
	tpl, ok := templateByID(cur.Catalog, templateID)
	if !ok {
		return saveFailure(ErrTemplateNotFound)
	}
	if tpl.Source.Kind != model.SourceFile {
		return saveFailure(errors.New("template is not file-backed"))
	}
	raw, path, hash, err := s.ReadSourceText(tpl)
	if err != nil {
		return saveFailure(err)
	}
	next := cloneCatalog(cur.Catalog)
	for i := range next.Templates {
		if next.Templates[i].ID == templateID {
			next.Templates[i].Source = model.NewInlineSource(raw)
			break
		}
	}
	if latest, exists, err := config.FileSHA256(path); err != nil {
		return saveFailure(err)
	} else if !exists || latest != hash {
		return saveFailure(ErrEditConflict)
	}
	return s.saveCatalogLocked(cur, next)
}

type ImportSummary struct {
	Imported int
	Skipped  int
	Errors   []string
	Save     config.SaveResult
}

// ImportFromFolder explicitly imports .txt and .md files from folderPath as manual File templates,
// skipping files already referenced by the catalog and never rewriting source file bytes.
func (s *Store) ImportFromFolder(folderPath string) ImportSummary {
	var summary ImportSummary
	entries, err := os.ReadDir(folderPath)
	if err != nil {
		summary.Save = config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: err}
		return summary
	}

	snap := s.current.Load()
	if snap == nil || snap.Catalog == nil {
		summary.Save = config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: errors.New("no catalog loaded")}
		return summary
	}
	existingAbs := make(map[string]struct{})
	for _, t := range snap.Catalog.Templates {
		if t.Source.Kind == model.SourceFile && t.Source.Path != nil {
			existingAbs[strings.ToLower(s.ResolveSourcePath(*t.Source.Path))] = struct{}{}
		}
	}

	var toAdd []model.Template
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".txt" && ext != ".md" {
			continue
		}
		full := filepath.Clean(filepath.Join(folderPath, e.Name()))
		if _, dup := existingAbs[strings.ToLower(full)]; dup {
			summary.Skipped++
			continue
		}
		full, err = filepath.Abs(full)
		if err != nil {
			summary.Errors = append(summary.Errors, e.Name()+": "+err.Error())
			continue
		}
		_, _, _, err = s.ReadSourceText(model.Template{Source: model.NewFileSource(full)})
		if err != nil {
			summary.Errors = append(summary.Errors, e.Name()+": "+err.Error())
			continue
		}
		storedPath := full
		if rel, err := filepath.Rel(s.sourceBaseDir, full); err == nil && !strings.HasPrefix(rel, "..") {
			storedPath = filepath.ToSlash(rel)
		}
		name := strings.TrimSpace(strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		if name == "" {
			name = e.Name()
		}
		tpl, err := model.NewTemplate(name, model.NewFileSource(storedPath))
		if err != nil {
			summary.Errors = append(summary.Errors, e.Name()+": "+err.Error())
			continue
		}
		tpl.Activation = model.ActivationManual
		toAdd = append(toAdd, tpl)
	}

	if len(toAdd) == 0 {
		summary.Save = config.SaveResult{Outcome: config.SaveVerified}
		return summary
	}
	added := 0
	summary.Save = s.mutateCatalog(func(cat *model.Catalog) error {
		// Recheck duplicates under the same lock as publication: a second import or
		// external catalog update may have arrived while the folder was read.
		seen := make(map[string]bool)
		for _, t := range cat.Templates {
			if t.Source.Kind == model.SourceFile && t.Source.Path != nil {
				seen[strings.ToLower(s.ResolveSourcePath(*t.Source.Path))] = true
			}
		}
		for _, t := range toAdd {
			key := strings.ToLower(s.ResolveSourcePath(*t.Source.Path))
			if seen[key] {
				summary.Skipped++
				continue
			}
			seen[key] = true
			cat.Templates = append(cat.Templates, t)
			added++
		}
		return nil
	})
	if summary.Save.Outcome == config.SaveVerified {
		summary.Imported = added
	}
	return summary
}
