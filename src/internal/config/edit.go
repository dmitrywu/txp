package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"txp/internal/model"
)

// Edit holds the catalog and text as they were when the editor opened.
type Edit struct {
	Trigger
	Text          string
	path          string
	index         int
	catalog       string
	original      string
	replacer      FileReplacer
	pendingSource string
	pendingSHA256 string
}

func OpenEdit(path string, index int, expected Trigger) (*Edit, error) {
	return OpenEditFromSnapshot(path, index, expected, "")
}

// OpenEditFromSnapshot binds the legacy row index to the exact snapshot read
// by the picker. Identical rows at different positions cannot replace it.
func OpenEditFromSnapshot(path string, index int, expected Trigger, expectedSHA string) (*Edit, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if expectedSHA != "" && SHA256Hex(raw) != expectedSHA {
		return nil, errors.New("каталог изменился, выберите шаблон заново")
	}
	entries, err := parse(strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= len(entries) {
		return nil, errors.New("каталог изменился, выберите шаблон заново")
	}
	entry := entries[index]
	expected.ReplaceText = ""
	if entry != expected {
		return nil, errors.New("каталог изменился, выберите шаблон заново")
	}
	edit := &Edit{Trigger: entry, path: path, index: index, catalog: string(raw)}
	edit.original = entry.Replace
	if edit.FileBacked() {
		text, err := ReadLimitedSource(ResolveLegacySourcePath(path, entry.Source), DefaultMaxSourceBytes)
		if err != nil {
			return nil, err
		}
		edit.original = string(text)
	}
	if !utf8.ValidString(edit.original) || strings.ContainsRune(edit.original, 0) {
		return nil, errors.New("редактор поддерживает текст UTF-8 без нулевых символов")
	}
	edit.Text = strings.ReplaceAll(strings.TrimPrefix(edit.original, "\ufeff"), "\r\n", "\n")
	return edit, nil
}

// SetReplacer lets the desktop use its native verified replacement adapter.
func (e *Edit) SetReplacer(replacer FileReplacer) { e.replacer = replacer }

func (e *Edit) FileBacked() bool {
	return e.Source != "" && !strings.EqualFold(e.Source, "replace")
}

func (e *Edit) Save(text string) error {
	if text == e.Text {
		return nil
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("редактор поддерживает текст UTF-8 без нулевых символов")
	}
	if err := unchanged(e.path, e.catalog); err != nil {
		return err
	}
	data := text
	if strings.Contains(e.original, "\r\n") {
		data = strings.ReplaceAll(strings.ReplaceAll(data, "\r\n", "\n"), "\n", "\r\n")
	}
	if strings.HasPrefix(e.original, "\ufeff") && !strings.HasPrefix(data, "\ufeff") {
		data = "\ufeff" + data
	}
	if len(data) > DefaultMaxSourceBytes {
		return ErrSourceTooLarge
	}
	if e.FileBacked() {
		path := ResolveLegacySourcePath(e.path, e.Source)
		result := SafeSave(SafeSaveOptions{TargetPath: path, Data: []byte(data), ExpectedSHA256: SHA256Hex([]byte(e.original)), Replacer: e.replacer})
		if result.Outcome != SaveVerified {
			return fmt.Errorf("save source (%s): %w", result.Outcome, result.Err)
		}
	} else if err := e.saveInlineAsFile(data); err != nil {
		return err
	}
	e.Text, e.original = text, data
	return nil
}

// An external text file can represent any template without reinterpreting
// lines such as "source:" or "[trigger]:" as catalog fields.
func (e *Edit) saveInlineAsFile(data string) error {
	dir := filepath.Join(filepath.Dir(e.path), "promts")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	source := e.pendingSource
	if source == "" {
		id, err := model.NewUUIDv4()
		if err != nil {
			return err
		}
		source = filepath.ToSlash(filepath.Join("promts", "txp-template-"+id+".txt"))
	}
	sourcePath := ResolveLegacySourcePath(e.path, source)
	result := SafeSave(SafeSaveOptions{TargetPath: sourcePath, Data: []byte(data), ExpectedSHA256: e.pendingSHA256, ExpectedAbsent: e.pendingSHA256 == "", AllowCreateNew: e.pendingSHA256 == "", Replacer: e.replacer})
	if result.Outcome != SaveVerified {
		return fmt.Errorf("save new source (%s): %w", result.Outcome, result.Err)
	}
	e.pendingSource = source
	e.pendingSHA256 = result.NewSHA256
	lines := strings.SplitAfter(e.catalog, "\n")
	section, insertAt, sourceAt := -1, len(lines), -1
	for i, line := range lines {
		if strings.HasPrefix(line, "[trigger]:") {
			section++
			if section > e.index {
				insertAt = i
				break
			}
		}
		if section == e.index && strings.HasPrefix(line, "source:") {
			sourceAt = i
		}
	}
	eol := "\n"
	if strings.Contains(e.catalog, "\r\n") {
		eol = "\r\n"
	}
	field := "source: " + source + eol
	if sourceAt >= 0 {
		lines[sourceAt] = field
	} else {
		if insertAt > 0 && !strings.HasSuffix(lines[insertAt-1], "\n") && lines[insertAt-1] != "" {
			field = eol + field
		}
		lines = append(append(append([]string(nil), lines[:insertAt]...), field), lines[insertAt:]...)
	}
	catalog := strings.Join(lines, "")
	result = SafeSave(SafeSaveOptions{TargetPath: e.path, Data: []byte(catalog), ExpectedSHA256: SHA256Hex([]byte(e.catalog)), Replacer: e.replacer})
	if result.Outcome != SaveVerified {
		return fmt.Errorf("text saved at %s; legacy catalog not confirmed (%s): %w", sourcePath, result.Outcome, result.Err)
	}
	e.Source, e.catalog = source, catalog
	e.pendingSource, e.pendingSHA256 = "", ""
	return nil
}

func unchanged(path, snapshot string) error {
	hash, exists, err := FileSHA256(path)
	if err != nil {
		return err
	}
	if !exists {
		return os.ErrNotExist
	}
	if hash != SHA256Hex([]byte(snapshot)) {
		return fmt.Errorf("%s изменён на диске. Откройте шаблон заново", filepath.Base(path))
	}
	return nil
}

// WriteAtomic keeps the legacy utility API with backup and readback verification.
func WriteAtomic(path, contents string) error {
	hash, exists, err := FileSHA256(path)
	if err != nil {
		return err
	}
	result := SafeSave(SafeSaveOptions{TargetPath: path, Data: []byte(contents), ExpectedSHA256: hash, ExpectedAbsent: !exists, AllowCreateNew: !exists})
	if result.Outcome != SaveVerified {
		return fmt.Errorf("save (%s): %w", result.Outcome, result.Err)
	}
	return nil
}
