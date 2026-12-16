package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"txp/internal/model"
)

const DefaultMaxJSONBytes = 16 << 20

var (
	ErrJSONTooLarge       = errors.New("json input exceeds size limit")
	ErrInvalidUTF8        = errors.New("json input is not valid UTF-8")
	ErrUnpairedSurrogate  = errors.New("json contains unpaired UTF-16 surrogate escape")
	ErrDuplicateJSONKey   = errors.New("json contains duplicate object property")
	ErrTrailingJSON       = errors.New("json contains trailing tokens")
	ErrMissingRequiredKey = errors.New("json object missing required property")
)

// nullableField distinguishes an omitted JSON property from an explicit JSON null.
type nullableField[T any] struct {
	Present bool
	Value   *T
}

func (n *nullableField[T]) UnmarshalJSON(data []byte) error {
	n.Present = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		n.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

// strictInt64 rejects floats, strings, booleans, and int64 overflow.
type strictInt64 struct {
	Present bool
	Value   int64
}

func (s *strictInt64) UnmarshalJSON(data []byte) error {
	s.Present = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" || strings.HasPrefix(trimmed, "\"") {
		return fmt.Errorf("expected integer, got %s", trimmed)
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid integer %s: %w", trimmed, err)
	}
	s.Value = v
	return nil
}

// strictInt rejects floats, strings, and overflow for integer fields like schema_version/rows/columns.
type strictInt struct {
	Present bool
	Value   int
}

func (s *strictInt) UnmarshalJSON(data []byte) error {
	var v strictInt64
	if err := v.UnmarshalJSON(data); err != nil {
		return err
	}
	s.Present = true
	s.Value = int(v.Value)
	if int64(s.Value) != v.Value {
		return fmt.Errorf("integer out of int range: %d", v.Value)
	}
	return nil
}

func checkRawJSON(raw []byte, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxJSONBytes
	}
	if len(raw) > maxBytes {
		return ErrJSONTooLarge
	}
	if !utf8.Valid(raw) {
		return ErrInvalidUTF8
	}
	if err := checkSurrogates(raw); err != nil {
		return err
	}
	return checkUniqueKeysAndSingleDoc(raw)
}

func checkSurrogates(raw []byte) error {
	inString := false
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if !inString {
			if b == '"' {
				inString = true
			}
			continue
		}
		if b == '"' {
			inString = false
			continue
		}
		if b != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			break
		}
		next := raw[i+1]
		if next != 'u' {
			i++ // skip escaped single char (\" \\ \/ etc.)
			continue
		}
		if i+5 >= len(raw) {
			return ErrUnpairedSurrogate
		}
		code, ok := parseHex4(raw[i+2 : i+6])
		if !ok {
			return fmt.Errorf("invalid \\u escape")
		}
		if code >= 0xDC00 && code <= 0xDFFF {
			return ErrUnpairedSurrogate
		}
		if code >= 0xD800 && code <= 0xDBFF {
			if i+11 >= len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return ErrUnpairedSurrogate
			}
			low, ok2 := parseHex4(raw[i+8 : i+12])
			if !ok2 || low < 0xDC00 || low > 0xDFFF {
				return ErrUnpairedSurrogate
			}
			i += 11
			continue
		}
		i += 5
	}
	return nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v uint16
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= uint16(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}

func checkUniqueKeysAndSingleDoc(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkJSONValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return ErrTrailingJSON
	}
	return nil
}

func walkJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch d {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kTok.(string)
			if !ok {
				return fmt.Errorf("expected string key")
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("%w: %q", ErrDuplicateJSONKey, key)
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim('}') {
			return fmt.Errorf("unterminated json object")
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil || endTok != json.Delim(']') {
			return fmt.Errorf("unterminated json array")
		}
	}
	return nil
}

func decodeStrict(raw []byte, dst any, maxBytes int) error {
	if err := checkRawJSON(raw, maxBytes); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return ErrTrailingJSON
	}
	return nil
}

type rawCatalog struct {
	SchemaVersion strictInt      `json:"schema_version"`
	LibraryID     *string        `json:"library_id"`
	Templates     *[]rawTemplate `json:"templates"`
}

type rawSource struct {
	Kind *string `json:"kind"`
	Text *string `json:"text"`
	Path *string `json:"path"`
}

type rawTemplate struct {
	ID          *string               `json:"id"`
	Name        *string               `json:"name"`
	Description *string               `json:"description"`
	Triggers    *[]string             `json:"triggers"`
	Shortcut    nullableField[string] `json:"shortcut"`
	Enabled     *bool                 `json:"enabled"`
	Activation  *string               `json:"activation"`
	Source      *rawSource            `json:"source"`
	RenderMode  *string               `json:"render_mode"`
	Category    nullableField[string] `json:"category"`
	Tags        *[]string             `json:"tags"`
	Icon        nullableField[string] `json:"icon"`
	Favorite    *bool                 `json:"favorite"`
}

// ParseCatalogJSON strictly parses and validates data/catalog.json bytes without mutating defaults.
func ParseCatalogJSON(raw []byte) (*model.Catalog, error) {
	var rc rawCatalog
	if err := decodeStrict(raw, &rc, DefaultMaxJSONBytes); err != nil {
		return nil, err
	}
	if !rc.SchemaVersion.Present || rc.LibraryID == nil || rc.Templates == nil {
		return nil, fmt.Errorf("%w in catalog root", ErrMissingRequiredKey)
	}
	templates := make([]model.Template, 0, len(*rc.Templates))
	for i, rt := range *rc.Templates {
		if rt.ID == nil || rt.Name == nil || rt.Description == nil || rt.Triggers == nil ||
			!rt.Shortcut.Present || rt.Enabled == nil || rt.Activation == nil || rt.Source == nil ||
			rt.RenderMode == nil || !rt.Category.Present || rt.Tags == nil || !rt.Icon.Present || rt.Favorite == nil {
			return nil, fmt.Errorf("%w in templates[%d]", ErrMissingRequiredKey, i)
		}
		if rt.Source.Kind == nil {
			return nil, fmt.Errorf("%w in templates[%d].source", ErrMissingRequiredKey, i)
		}
		var src model.Source
		switch model.SourceKind(*rt.Source.Kind) {
		case model.SourceInline:
			if rt.Source.Text == nil || rt.Source.Path != nil {
				return nil, fmt.Errorf("templates[%d].source inline requires only text", i)
			}
			src = model.NewInlineSource(*rt.Source.Text)
		case model.SourceFile:
			if rt.Source.Path == nil || rt.Source.Text != nil {
				return nil, fmt.Errorf("templates[%d].source file requires only path", i)
			}
			src = model.NewFileSource(*rt.Source.Path)
		default:
			return nil, fmt.Errorf("templates[%d].source has invalid kind %q", i, *rt.Source.Kind)
		}
		templates = append(templates, model.Template{
			ID:          *rt.ID,
			Name:        *rt.Name,
			Description: *rt.Description,
			Triggers:    append([]string{}, (*rt.Triggers)...),
			Shortcut:    rt.Shortcut.Value,
			Enabled:     *rt.Enabled,
			Activation:  model.ActivationMode(*rt.Activation),
			Source:      src,
			RenderMode:  model.RenderMode(*rt.RenderMode),
			Category:    rt.Category.Value,
			Tags:        append([]string{}, (*rt.Tags)...),
			Icon:        rt.Icon.Value,
			Favorite:    *rt.Favorite,
		})
	}
	cat := &model.Catalog{
		SchemaVersion: rc.SchemaVersion.Value,
		LibraryID:     *rc.LibraryID,
		Templates:     templates,
	}
	if errs := model.ValidateCatalog(cat); len(errs) > 0 {
		return nil, errs[0]
	}
	return cat, nil
}

// ReadCatalogJSON reads a catalog.json file without creating default files when missing.
func ReadCatalogJSON(path string) (*model.Catalog, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	cat, err := ParseCatalogJSON(raw)
	if err != nil {
		return nil, nil, err
	}
	return cat, raw, nil
}

type rawPanelsFile struct {
	SchemaVersion strictInt   `json:"schema_version"`
	LibraryID     *string     `json:"library_id"`
	Panels        *[]rawPanel `json:"panels"`
}

type rawCell struct {
	TemplateID nullableField[string] `json:"template_id"`
	Label      nullableField[string] `json:"label"`
	Icon       nullableField[string] `json:"icon"`
}

type rawPlacement struct {
	Monitor nullableField[string] `json:"monitor"`
	X       *float64              `json:"x"`
	Y       *float64              `json:"y"`
	Width   *float64              `json:"width"`
	Height  *float64              `json:"height"`
}

type rawPanel struct {
	ID          *string                     `json:"id"`
	Name        *string                     `json:"name"`
	Rows        strictInt                   `json:"rows"`
	Columns     strictInt                   `json:"columns"`
	Cells       *[]rawCell                  `json:"cells"`
	Hotkey      nullableField[string]       `json:"hotkey"`
	Placement   nullableField[rawPlacement] `json:"placement"`
	AlwaysOnTop *bool                       `json:"always_on_top"`
	AutoHide    *bool                       `json:"auto_hide"`
	Opacity     *float64                    `json:"opacity"`
	ShowLabels  *bool                       `json:"show_labels"`
}

// ParsePanelsJSON strictly parses and validates data/panels.json bytes.
func ParsePanelsJSON(raw []byte, catalog *model.Catalog) (*model.PanelsFile, []string, error) {
	var rp rawPanelsFile
	if err := decodeStrict(raw, &rp, DefaultMaxJSONBytes); err != nil {
		return nil, nil, err
	}
	if !rp.SchemaVersion.Present || rp.LibraryID == nil || rp.Panels == nil {
		return nil, nil, fmt.Errorf("%w in panels root", ErrMissingRequiredKey)
	}
	panels := make([]model.Panel, 0, len(*rp.Panels))
	for i, p := range *rp.Panels {
		if p.ID == nil || p.Name == nil || !p.Rows.Present || !p.Columns.Present || p.Cells == nil ||
			!p.Hotkey.Present || !p.Placement.Present || p.AlwaysOnTop == nil || p.AutoHide == nil ||
			p.Opacity == nil || p.ShowLabels == nil {
			return nil, nil, fmt.Errorf("%w in panels[%d]", ErrMissingRequiredKey, i)
		}
		var place *model.Placement
		if p.Placement.Value != nil {
			pl := p.Placement.Value
			if !pl.Monitor.Present || pl.X == nil || pl.Y == nil || pl.Width == nil || pl.Height == nil {
				return nil, nil, fmt.Errorf("%w in panels[%d].placement", ErrMissingRequiredKey, i)
			}
			place = &model.Placement{
				Monitor: pl.Monitor.Value,
				X:       *pl.X,
				Y:       *pl.Y,
				Width:   *pl.Width,
				Height:  *pl.Height,
			}
		}
		cells := make([]model.Cell, 0, len(*p.Cells))
		for ci, rc := range *p.Cells {
			if !rc.TemplateID.Present || !rc.Label.Present || !rc.Icon.Present {
				return nil, nil, fmt.Errorf("%w in panels[%d].cells[%d]", ErrMissingRequiredKey, i, ci)
			}
			cells = append(cells, model.Cell{
				TemplateID: rc.TemplateID.Value,
				Label:      rc.Label.Value,
				Icon:       rc.Icon.Value,
			})
		}
		panels = append(panels, model.Panel{
			ID:          *p.ID,
			Name:        *p.Name,
			Rows:        p.Rows.Value,
			Columns:     p.Columns.Value,
			Cells:       cells,
			Hotkey:      p.Hotkey.Value,
			Placement:   place,
			AlwaysOnTop: *p.AlwaysOnTop,
			AutoHide:    *p.AutoHide,
			Opacity:     *p.Opacity,
			ShowLabels:  *p.ShowLabels,
		})
	}
	pf := &model.PanelsFile{
		SchemaVersion: rp.SchemaVersion.Value,
		LibraryID:     *rp.LibraryID,
		Panels:        panels,
	}
	errs, dangling := model.ValidatePanels(pf, catalog)
	if len(errs) > 0 {
		return nil, dangling, errs[0]
	}
	return pf, dangling, nil
}

type rawStatisticsFile struct {
	SchemaVersion strictInt        `json:"schema_version"`
	LibraryID     *string          `json:"library_id"`
	Entries       *[]rawStatsEntry `json:"entries"`
}

type rawStatsEntry struct {
	TemplateID           *string               `json:"template_id"`
	DispatchedInsertions strictInt64           `json:"dispatched_insertions"`
	CopyCount            strictInt64           `json:"copy_count"`
	LastUsedAt           nullableField[string] `json:"last_used_at"`
}

// ParseStatisticsJSON strictly parses and validates data/statistics.json bytes.
func ParseStatisticsJSON(raw []byte, expectedLibraryID string) (*model.StatisticsFile, error) {
	var rs rawStatisticsFile
	if err := decodeStrict(raw, &rs, DefaultMaxJSONBytes); err != nil {
		return nil, err
	}
	if !rs.SchemaVersion.Present || rs.LibraryID == nil || rs.Entries == nil {
		return nil, fmt.Errorf("%w in statistics root", ErrMissingRequiredKey)
	}
	entries := make([]model.StatsEntry, 0, len(*rs.Entries))
	for i, re := range *rs.Entries {
		if re.TemplateID == nil || !re.DispatchedInsertions.Present || !re.CopyCount.Present || !re.LastUsedAt.Present {
			return nil, fmt.Errorf("%w in entries[%d]", ErrMissingRequiredKey, i)
		}
		entries = append(entries, model.StatsEntry{
			TemplateID:           *re.TemplateID,
			DispatchedInsertions: re.DispatchedInsertions.Value,
			CopyCount:            re.CopyCount.Value,
			LastUsedAt:           re.LastUsedAt.Value,
		})
	}
	sf := &model.StatisticsFile{
		SchemaVersion: rs.SchemaVersion.Value,
		LibraryID:     *rs.LibraryID,
		Entries:       entries,
	}
	if errs := model.ValidateStatistics(sf, expectedLibraryID); len(errs) > 0 {
		return nil, errs[0]
	}
	return sf, nil
}
