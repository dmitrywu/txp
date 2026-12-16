package core

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"txp/internal/config"
	"txp/internal/model"
)

func usageFixture(t *testing.T) (string, string, string, string) {
	t.Helper()
	id := func() string {
		uuid, err := model.NewUUIDv4()
		if err != nil {
			t.Fatal(err)
		}
		return uuid
	}
	dir := t.TempDir()
	return filepath.Join(dir, "statistics.json"), id(), id(), id()
}

func TestResetRefusesCountersOwnedByADifferentLibrary(t *testing.T) {
	path, first, second, tpl := usageFixture(t)
	tracker := NewStatsTracker(path, "", first, true, nil)
	if err := tracker.RecordCopySucceeded(tpl, time.Now()); err != nil {
		t.Fatal(err)
	}
	foreign := NewStatsTracker(path, "", second, false, nil)
	if err := foreign.Reset(); !errors.Is(err, ErrStatsLibraryChanged) {
		t.Fatalf("reset for different library: %v", err)
	}
	data, err := tracker.Load()
	if err != nil || len(data.Entries) != 1 || data.Entries[0].CopyCount != 1 {
		t.Fatalf("original counters changed: %v", err)
	}
}

type rejectUsageWrite struct{}

func (rejectUsageWrite) ReplaceFile(string, string, string) error {
	return errors.New("test disk failure")
}

func TestFailedUsageSaveDoesNotCountOperationOnNextSuccess(t *testing.T) {
	path, lib, _, tpl := usageFixture(t)
	tracker := NewStatsTracker(path, "", lib, true, nil)
	if err := tracker.RecordCopySucceeded(tpl, time.Now()); err != nil {
		t.Fatal(err)
	}
	tracker.replacer = rejectUsageWrite{}
	if err := tracker.RecordCopySucceeded(tpl, time.Now()); err == nil {
		t.Fatal("expected a failed save")
	}
	tracker.replacer = config.OSRenameReplacer{}
	if err := tracker.RecordCopySucceeded(tpl, time.Now()); err != nil {
		t.Fatal(err)
	}
	data, err := tracker.Load()
	if err != nil || len(data.Entries) != 1 || data.Entries[0].CopyCount != 2 {
		t.Fatalf("unexpected count after retry: %+v, %v", data, err)
	}
}
