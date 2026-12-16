package core

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"txp/internal/config"
	"txp/internal/model"
)

// LoadLegacyCompatibility activates the legacy projection and its panel sidecar.
func (s *Store) LoadLegacyCompatibility(legacyTXTPath string) (*RuntimeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Load() == nil {
		// With no last-good snapshot, retain the requested startup target even
		// when its first read fails. Recovery and the watcher must retry TXT.
		s.activeLegacy, s.initialized, s.legacyPath = true, true, legacyTXTPath
	}
	return s.loadLegacyLocked(legacyTXTPath)
}

func (s *Store) loadLegacyLocked(path string) (*RuntimeSnapshot, error) {
	cat, raw, hasOwner, err := config.ReadLegacyLibrary(path, s.catalogPath)
	if err != nil {
		return nil, err
	}
	pf, panHash, dangling, err := readPanelsFile(s.panelsPath, cat)
	if err != nil {
		return nil, err
	}
	cur := s.current.Load()
	sameLegacy := cur != nil && s.activeLegacy && s.legacyPath == path
	if sameLegacy && cur.Catalog.LibraryID != cat.LibraryID {
		return nil, ErrEditConflict
	}
	if !hasOwner && s.catalogPath != "" {
		if errs := model.ValidateCatalog(cat); len(errs) != 0 {
			return nil, errs[0]
		}
		if err := config.SaveLegacyOwner(path, s.catalogPath, cat.LibraryID, s.replacer); err != nil {
			return nil, err
		}
	}
	hash := config.SHA256Hex(raw)
	if sameLegacy {
		if cur.CatalogSHA256 == hash && cur.PanelsSHA256 == panHash {
			return cur, nil
		}
		if reflect.DeepEqual(cur.Catalog, cat) && reflect.DeepEqual(cur.Panels, pf) {
			refreshed := *cur
			refreshed.CatalogSHA256 = hash
			refreshed.PanelsSHA256 = panHash
			refreshed.LoadedAt = time.Now()
			s.current.Store(&refreshed)
			return &refreshed, nil
		}
	}
	snap, err := s.publishCandidateLocked(0, cat, hash, pf, panHash, dangling)
	if err == nil {
		s.activeLegacy = true
		s.initialized = true
		s.legacyPath = path
	}
	return snap, err
}

// ReloadCurrent reloads the active library; successful migration changes that
// choice once, so a watcher cannot restore the old legacy projection later.
func (s *Store) ReloadCurrent() (*RuntimeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadCurrentLocked()
}

func (s *Store) reloadCurrentLocked() (*RuntimeSnapshot, error) {
	if s.activeLegacy {
		return s.loadLegacyLocked(s.legacyPath)
	}
	snap, err := s.loadJSONLocked()
	if err == nil {
		s.initialized = true
	}
	return snap, err
}

// ReloadSmart retains compatibility with old callers. Startup hints are only
// used before an active library has been selected.
func (s *Store) ReloadSmart(isLegacyTXT bool, legacyTXTPath string) (*RuntimeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initialized && isLegacyTXT {
		return s.loadLegacyLocked(legacyTXTPath)
	}
	return s.reloadCurrentLocked()
}

// ActivateCatalog switches paths and mode only after both JSON files validate.
func (s *Store) ActivateCatalog(catalogPath, panelsPath, backupDir string) (*RuntimeSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(catalogPath) == "" {
		return nil, errors.New("catalog path is empty")
	}
	oldCat, oldPanels, oldBackup := s.catalogPath, s.panelsPath, s.backupDir
	s.catalogPath, s.panelsPath, s.backupDir = catalogPath, panelsPath, backupDir
	if s.backupDir == "" {
		s.backupDir = filepath.Join(filepath.Dir(catalogPath), "backups")
	}
	snap, err := s.loadJSONLocked()
	if err != nil {
		s.catalogPath, s.panelsPath, s.backupDir = oldCat, oldPanels, oldBackup
		return nil, err
	}
	s.activeLegacy = false
	s.initialized = true
	return snap, nil
}

func (s *Store) IsLegacy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeLegacy
}

func (s *Store) ActiveCatalogPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeCatalogPathLocked()
}

func (s *Store) activeCatalogPathLocked() string {
	if s.activeLegacy {
		return s.legacyPath
	}
	return s.catalogPath
}

func (s *Store) BackupDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backupDir
}

func (s *Store) StatsPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return filepath.Join(filepath.Dir(s.catalogPath), "statistics.json")
}

// WatchPaths returns the current library metadata and file sources. Missing
// paths remain included so a newly created source or panels file is detected.
func (s *Store) WatchPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var paths []string
	seen := make(map[string]bool)
	add := func(path string) {
		if path == "" {
			return
		}
		key := strings.ToLower(filepath.Clean(path))
		if !seen[key] {
			seen[key] = true
			paths = append(paths, path)
		}
	}
	add(s.activeCatalogPathLocked())
	add(s.panelsPath)
	if s.activeLegacy && s.catalogPath != "" {
		add(config.LegacyOwnerPath(s.catalogPath))
	}
	if cur := s.current.Load(); cur != nil && cur.Catalog != nil {
		for _, t := range cur.Catalog.Templates {
			if t.Source.Kind == model.SourceFile && t.Source.Path != nil {
				add(s.ResolveSourcePath(*t.Source.Path))
			}
		}
	}
	return paths
}
