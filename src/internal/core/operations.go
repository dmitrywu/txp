package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"txp/internal/config"
	"txp/internal/model"
)

// ListTemplates returns independent values matching the same text fields used
// by the manager (including tags and categories).
func (s *Store) ListTemplates(query string) []model.Template {
	return s.FilterTemplates(FilterOptions{Query: query})
}

// CreateTemplate validates and persists a new Template via SafeSave + RuntimeSnapshot publication.
func (s *Store) CreateTemplate(tpl model.Template) config.SaveResult {
	if tpl.ID == "" {
		id, err := model.NewUUIDv4()
		if err != nil {
			return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: err}
		}
		tpl.ID = id
	}
	return s.mutateCatalog(func(cat *model.Catalog) error {
		cat.Templates = append(cat.Templates, tpl)
		return nil
	})
}

// DuplicateTemplate clones an existing template with a brand-new UUID v4.
// For File sources, by default it creates an independent copy in promts/ unless shareSource is true.
func (s *Store) DuplicateTemplate(templateID string, shareSource bool) (model.Template, config.SaveResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.catalogMutationBaseLocked()
	if err != nil {
		return model.Template{}, saveFailure(err)
	}
	orig, ok := templateByID(cur.Catalog, templateID)
	if !ok {
		return model.Template{}, saveFailure(ErrTemplateNotFound)
	}
	id, err := model.NewUUIDv4()
	if err != nil {
		return model.Template{}, saveFailure(err)
	}
	cp := CloneTemplate(orig)
	cp.ID = id
	cp.Name = orig.Name + " (копия)"
	cp.Triggers = []string{}
	cp.Shortcut = nil
	var newFile, text string
	if orig.Source.Kind == model.SourceFile && !shareSource {
		text, _, _, err = s.ReadSourceText(orig)
		if err != nil {
			return model.Template{}, saveFailure(fmt.Errorf("duplicate file source: %w", err))
		}
		ext := filepath.Ext(*orig.Source.Path)
		if ext == "" {
			ext = ".txt"
		}
		newFile = filepath.Join(s.sourceBaseDir, "promts", "copy-"+id+ext)
		stored := newFile
		if rel, e := filepath.Rel(s.sourceBaseDir, newFile); e == nil && !strings.HasPrefix(rel, "..") {
			stored = filepath.ToSlash(rel)
		}
		cp.Source = model.NewFileSource(stored)
	}
	next := cloneCatalog(cur.Catalog)
	next.Templates = append(next.Templates, cp)
	if _, err := validatedCatalogBytes(next); err != nil {
		return model.Template{}, saveFailure(err)
	}
	if newFile != "" {
		created := config.SafeSave(config.SafeSaveOptions{TargetPath: newFile, Data: []byte(text), ExpectedAbsent: true, AllowCreateNew: true, BackupDir: s.backupDir, Replacer: s.replacer})
		if created.Outcome != config.SaveVerified {
			return model.Template{}, created
		}
	}
	result := s.saveCatalogLocked(cur, next)
	if result.Outcome != config.SaveVerified && newFile != "" {
		result.Outcome = config.SaveRecoveryRequired
		result.TextSaved = true
		result.Err = fmt.Errorf("source copy saved at %s; duplicate not added to catalog: %w", newFile, result.Err)
	}
	if result.Outcome == config.SaveVerified && newFile != "" {
		result.TextSaved = true
	}
	return CloneTemplate(cp), result
}

// DeleteTemplate removes the template entry from catalog.json without deleting any external prompt files.
func (s *Store) DeleteTemplate(templateID string) config.SaveResult {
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
		cat.Templates = append(cat.Templates[:idx], cat.Templates[idx+1:]...)
		return nil
	})
}

func saveFailure(err error) config.SaveResult {
	return config.SaveResult{Outcome: config.SaveNotSavedIntact, Err: err}
}

func (s *Store) catalogMutationBaseLocked() (*RuntimeSnapshot, error) {
	if s.activeLegacy {
		return nil, errors.New("editing library properties requires JSON migration")
	}
	if s.current.Load() == nil {
		return nil, errors.New("no loaded catalog")
	}
	return s.loadJSONLocked()
}

func (s *Store) mutateCatalog(fn func(cat *model.Catalog) error) config.SaveResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.catalogMutationBaseLocked()
	if err != nil {
		return saveFailure(err)
	}
	next := cloneCatalog(cur.Catalog)
	if err := fn(next); err != nil {
		return saveFailure(err)
	}
	return s.saveCatalogLocked(cur, next)
}

func (s *Store) saveCatalogLocked(cur *RuntimeSnapshot, next *model.Catalog) config.SaveResult {
	data, err := validatedCatalogBytes(next)
	if err != nil {
		return saveFailure(err)
	}
	if reflect.DeepEqual(cur.Catalog, next) {
		return config.SaveResult{Outcome: config.SaveVerified, NewSHA256: cur.CatalogSHA256}
	}
	result := config.SafeSave(config.SafeSaveOptions{TargetPath: s.catalogPath, Data: data, ExpectedSHA256: cur.CatalogSHA256, ExpectedAbsent: cur.CatalogSHA256 == "", AllowCreateNew: cur.CatalogSHA256 == "", BackupDir: s.backupDir, Replacer: s.replacer})
	if result.Outcome != config.SaveVerified {
		return result
	}
	result.CatalogSaved = true
	if _, err := s.publishCandidateLocked(cur.Generation, next, result.NewSHA256, cur.Panels, cur.PanelsSHA256, cur.DanglingPanelRefs); err != nil {
		result.Outcome = config.SaveRecoveryRequired
		result.Err = err
	}
	return result
}
