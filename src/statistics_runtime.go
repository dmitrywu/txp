package main

import (
	"sort"
	"strings"
	"time"

	"txp/internal/core"
	"txp/internal/gui"
)

func libraryID(store *core.Store) string {
	snapshot := store.Current()
	if snapshot == nil || snapshot.Catalog == nil {
		return ""
	}
	return snapshot.Catalog.LibraryID
}

func usageRows(store *core.Store, stats *core.StatsTracker) ([]gui.UsageRow, error) {
	file, err := stats.Load()
	if err != nil {
		return nil, err
	}
	names := make(map[string]string)
	if snapshot := store.Current(); snapshot != nil && snapshot.Catalog != nil {
		for _, template := range snapshot.Catalog.Templates {
			names[template.ID] = template.Name
		}
	}
	rows := make([]gui.UsageRow, 0, len(file.Entries))
	for _, entry := range file.Entries {
		name := names[entry.TemplateID]
		if name == "" {
			name = "Удалённый шаблон"
		}
		last := ""
		if entry.LastUsedAt != nil {
			if when, err := time.Parse(time.RFC3339, *entry.LastUsedAt); err == nil {
				last = when.Local().Format("02.01.2006 15:04")
			}
		}
		rows = append(rows, gui.UsageRow{Name: name, Insertions: entry.DispatchedInsertions, Copies: entry.CopyCount, LastUse: last})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Insertions != rows[j].Insertions {
			return rows[i].Insertions > rows[j].Insertions
		}
		if rows[i].Copies != rows[j].Copies {
			return rows[i].Copies > rows[j].Copies
		}
		return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name)
	})
	return rows, nil
}
