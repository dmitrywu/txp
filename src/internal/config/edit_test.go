package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditPreservesCatalogAndMultilineText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.txt")
	original := "; заголовок\r\n[trigger]: :edit\r\nkey: E\r\nsource: replace\r\nreplace: Старое\r\n\r\n[trigger]: :keep\r\nreplace: Соседний\r\n"
	if err := os.WriteFile(path, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	entries, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := OpenEdit(path, 0, entries[0])
	if err != nil {
		t.Fatal(err)
	}
	text := "Первая\n\n[trigger]: текст\nsource: текст\n"
	if err := edit.Save(text); err != nil {
		t.Fatal(err)
	}
	after, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if after[0].ReplaceText != text || after[0].ShortcutKey != "E" || after[1] != entries[1] {
		t.Fatalf("unexpected catalog after save: %#v", after)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Replace(string(raw), "source: "+edit.Source, "source: replace", 1); got != original {
		t.Fatalf("unrelated catalog data changed: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, edit.Source), []byte("Внешняя правка"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := edit.Save("Другая правка"); err == nil {
		t.Fatal("save overwrote an externally changed file")
	}
}

func TestLegacyEditResolvesAbsoluteAndWindowsStyleSources(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "custom.txt")
		file := filepath.Join(dir, "promts", "p.txt")
		auditWrite(t, file, "\ufefforiginal\r\nline")
		source := "promts\\p.txt"
		if absolute {
			source = file
		}
		auditWrite(t, path, "[trigger]: :a\nsource: "+source+"\n")
		entries, _, err := ParseLegacyReadOnly(path)
		if err != nil {
			t.Fatal(err)
		}
		edit, err := OpenEdit(path, 0, entries[0])
		if err != nil || edit.Text != "original\nline" {
			t.Fatalf("open source %q: edit=%+v, err=%v", source, edit, err)
		}
		if err := edit.Save("new\ntext"); err != nil {
			t.Fatal(err)
		}
		if raw, _ := os.ReadFile(file); string(raw) != "\ufeffnew\r\ntext" {
			t.Fatalf("legacy BOM/CRLF or target path changed: %q", raw)
		}
		if err := edit.Save(strings.Repeat("x", DefaultMaxSourceBytes+1)); !errors.Is(err, ErrSourceTooLarge) {
			t.Fatalf("legacy editor accepted unreadable file: %v", err)
		}
		if loaded, err := Load(path); err != nil || loaded[0].ReplaceText != "\ufeffnew\r\ntext" {
			t.Fatalf("legacy runtime and editor resolve different files: %v", err)
		}
	}
}

type legacyCatalogFailure struct{ path string }

func (r legacyCatalogFailure) ReplaceFile(target, temp, backup string) error {
	if target == r.path {
		return errors.New("simulated legacy catalog failure")
	}
	return (OSRenameReplacer{}).ReplaceFile(target, temp, backup)
}

func TestLegacyInlinePartialSaveRetainsSourceAndCanRetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.txt")
	auditWrite(t, path, "[trigger]: :a\nreplace: old text\n")
	entries, _, err := ParseLegacyReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := OpenEdit(path, 0, entries[0])
	if err != nil {
		t.Fatal(err)
	}
	edit.SetReplacer(legacyCatalogFailure{path: path})
	if err := edit.Save("new\ntext"); err == nil || edit.pendingSource == "" {
		t.Fatalf("expected retryable partial save, err=%v", err)
	}
	pending := edit.pendingSource
	if text, err := os.ReadFile(ResolveLegacySourcePath(path, pending)); err != nil || string(text) != "new\ntext" {
		t.Fatalf("partial save discarded completed source: %q, %v", text, err)
	}
	edit.SetReplacer(nil)
	if err := edit.Save("new\ntext"); err != nil || edit.Source != pending || edit.pendingSource != "" {
		t.Fatalf("legacy partial save cannot be retried: %v", err)
	}
	if files, err := os.ReadDir(filepath.Join(dir, "promts")); err != nil {
		t.Fatal(err)
	} else {
		count := 0
		for _, f := range files {
			if !f.IsDir() {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("retry created orphaned source files: %d", count)
		}
	}
}
