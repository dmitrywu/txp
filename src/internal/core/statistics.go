package core

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"

	"txp/internal/config"
	"txp/internal/model"
)

var ErrStatsLibraryChanged = errors.New("statistics library changed before operation completed")

// StatsTracker manages opt-in aggregated template usage counters (statistics.json).
// Never stores prompt text, clipboard, or target window titles.
type StatsTracker struct {
	mu         sync.Mutex
	path       string
	backupDir  string
	replacer   config.FileReplacer
	libraryID  string
	enabled    bool
	loaded     bool
	file       *model.StatisticsFile
	lastSHA256 string
	corrupt    bool
}

func NewStatsTracker(statsPath, backupDir, libraryID string, enabled bool, replacer config.FileReplacer) *StatsTracker {
	if replacer == nil {
		replacer = config.OSRenameReplacer{}
	}
	return &StatsTracker{
		path:      statsPath,
		backupDir: backupDir,
		replacer:  replacer,
		libraryID: libraryID,
		enabled:   enabled,
	}
}

func (st *StatsTracker) SetEnabled(enabled bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.enabled = enabled
}

// Rebind keeps the tracker pointer stable for workers when migration activates
// another library. Disk counters are never copied between library identities.
func (st *StatsTracker) Rebind(statsPath, backupDir, libraryID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.path == statsPath && st.backupDir == backupDir && st.libraryID == libraryID {
		return
	}
	st.path, st.backupDir, st.libraryID = statsPath, backupDir, libraryID
	st.loaded = false
	st.file = nil
	st.lastSHA256 = ""
	st.corrupt = false
}

func (st *StatsTracker) IsEnabled() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.enabled
}

func (st *StatsTracker) Load() (*model.StatisticsFile, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	loaded, err := st.loadLocked()
	if err != nil {
		return nil, err
	}
	// UI readers may retain this snapshot while a worker records another use.
	// Never expose the mutable cache after releasing the tracker mutex.
	copy := *loaded
	copy.Entries = append([]model.StatsEntry(nil), loaded.Entries...)
	for i := range copy.Entries {
		if loaded.Entries[i].LastUsedAt != nil {
			value := *loaded.Entries[i].LastUsedAt
			copy.Entries[i].LastUsedAt = &value
		}
	}
	return &copy, nil
}

func (st *StatsTracker) loadLocked() (*model.StatisticsFile, error) {
	raw, err := os.ReadFile(st.path)
	if os.IsNotExist(err) {
		st.loaded = true
		st.corrupt = false
		st.lastSHA256 = ""
		st.file = &model.StatisticsFile{
			SchemaVersion: model.SchemaVersion,
			LibraryID:     st.libraryID,
			Entries:       []model.StatsEntry{},
		}
		return st.file, nil
	}
	if err != nil {
		return nil, err
	}
	sf, err := config.ParseStatisticsJSON(raw, st.libraryID)
	if err != nil {
		// Corrupted statistics must NOT be overwritten automatically or block catalog usage.
		st.corrupt = true
		return nil, err
	}
	st.loaded = true
	st.corrupt = false
	st.lastSHA256 = config.SHA256Hex(raw)
	st.file = sf
	return sf, nil
}

// RecordInsertDispatched increments dispatched_insertions ONLY when InsertStatus == dispatched.
func (st *StatsTracker) RecordInsertDispatched(templateID string, at time.Time) error {
	return st.increment("", false, templateID, true, at)
}

// RecordCopySucceeded increments copy_count ONLY when CopyOutcome == copied.
func (st *StatsTracker) RecordCopySucceeded(templateID string, at time.Time) error {
	return st.increment("", false, templateID, false, at)
}

// RecordInsertDispatchedForLibrary rejects an old worker's completion after
// Rebind selected a different library. The check and mutation share one lock.
func (st *StatsTracker) RecordInsertDispatchedForLibrary(expectedLibraryID, templateID string, at time.Time) error {
	return st.increment(expectedLibraryID, true, templateID, true, at)
}

func (st *StatsTracker) RecordCopySucceededForLibrary(expectedLibraryID, templateID string, at time.Time) error {
	return st.increment(expectedLibraryID, true, templateID, false, at)
}

func (st *StatsTracker) increment(expectedLibraryID string, checkLibrary bool, templateID string, isInsert bool, at time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.enabled {
		return nil
	}
	if checkLibrary && expectedLibraryID != st.libraryID {
		return ErrStatsLibraryChanged
	}
	if st.corrupt {
		return errors.New("statistics file is corrupted; refusing automatic overwrite")
	}
	if !st.loaded {
		if _, err := st.loadLocked(); err != nil {
			return err
		}
	}
	if at.IsZero() {
		at = time.Now()
	}
	ts := at.UTC().Format(time.RFC3339)
	next := *st.file
	next.Entries = append([]model.StatsEntry(nil), st.file.Entries...)
	found := false
	for i := range next.Entries {
		if next.Entries[i].TemplateID == templateID {
			if isInsert {
				next.Entries[i].DispatchedInsertions++
			} else {
				next.Entries[i].CopyCount++
			}
			next.Entries[i].LastUsedAt = &ts
			found = true
			break
		}
	}
	if !found {
		entry := model.StatsEntry{TemplateID: templateID, LastUsedAt: &ts}
		if isInsert {
			entry.DispatchedInsertions = 1
		} else {
			entry.CopyCount = 1
		}
		next.Entries = append(next.Entries, entry)
	}
	err := st.saveLocked(&next, st.lastSHA256, st.lastSHA256 != "")
	if err != nil {
		st.loaded = false
	}
	return err
}

// Reset clears statistics entries explicitly (including recovering a corrupt file only on explicit user reset).
func (st *StatsTracker) Reset() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	raw, err := os.ReadFile(st.path)
	exists := !os.IsNotExist(err)
	if err != nil && exists {
		return err
	}
	var hash string
	if exists {
		var owner struct {
			LibraryID string
		}
		var header map[string]json.RawMessage
		if json.Unmarshal(raw, &header) == nil {
			_ = json.Unmarshal(header["library_id"], &owner.LibraryID)
		}
		if owner.LibraryID != "" && owner.LibraryID != st.libraryID {
			return ErrStatsLibraryChanged
		}
		hash = config.SHA256Hex(raw)
	}
	next := &model.StatisticsFile{
		SchemaVersion: model.SchemaVersion,
		LibraryID:     st.libraryID,
		Entries:       []model.StatsEntry{},
	}
	return st.saveLocked(next, hash, exists)
}

func (st *StatsTracker) saveLocked(next *model.StatisticsFile, expected string, existed bool) error {
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := config.ParseStatisticsJSON(data, st.libraryID); err != nil {
		return err
	}
	res := config.SafeSave(config.SafeSaveOptions{
		TargetPath:     st.path,
		Data:           data,
		ExpectedSHA256: expected,
		ExpectedAbsent: !existed,
		AllowCreateNew: !existed,
		BackupDir:      st.backupDir,
		Replacer:       st.replacer,
	})
	if res.Outcome != config.SaveVerified {
		return res.Err
	}
	st.file = next
	st.loaded = true
	st.corrupt = false
	st.lastSHA256 = res.NewSHA256
	return nil
}
