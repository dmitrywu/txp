package model

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type ValidationError struct {
	Code    string
	Path    string
	Message string
}

func (e ValidationError) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s (%s): %s", e.Code, e.Path, e.Message)
}

type TriggerConflictKind string

const (
	ConflictDuplicate      TriggerConflictKind = "duplicate"
	ConflictEarlyImmediate TriggerConflictKind = "early_immediate"
)

type TriggerConflict struct {
	Kind      TriggerConflictKind
	AliasA    string
	TemplateA string
	AliasB    string
	TemplateB string
}

var rfc3339ProfileRe = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

var winDeviceNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

func ValidateCatalog(c *Catalog) []ValidationError {
	if c == nil {
		return []ValidationError{{Code: "nil_catalog", Message: "catalog is nil"}}
	}
	var errs []ValidationError
	if c.SchemaVersion != SchemaVersion {
		errs = append(errs, ValidationError{Code: "unsupported_schema_version", Path: "schema_version", Message: fmt.Sprintf("got %d, want %d", c.SchemaVersion, SchemaVersion)})
	}
	if !IsValidUUIDv4(c.LibraryID) {
		errs = append(errs, ValidationError{Code: "invalid_library_id", Path: "library_id", Message: "must be lowercase UUID v4"})
	}

	seenIDs := make(map[string]int, len(c.Templates))
	seenShortcuts := make(map[string]int)

	for i, tpl := range c.Templates {
		p := fmt.Sprintf("templates[%d]", i)
		if !IsValidUUIDv4(tpl.ID) {
			errs = append(errs, ValidationError{Code: "invalid_template_id", Path: p + ".id", Message: "must be lowercase UUID v4"})
		} else if prev, dup := seenIDs[tpl.ID]; dup {
			errs = append(errs, ValidationError{Code: "duplicate_template_id", Path: p + ".id", Message: fmt.Sprintf("duplicates templates[%d].id", prev)})
		} else {
			seenIDs[tpl.ID] = i
		}

		if !validMetadataLabel(tpl.Name) {
			errs = append(errs, ValidationError{Code: "invalid_name", Path: p + ".name", Message: "must be non-empty without leading/trailing whitespace"})
		}
		if tpl.Category != nil && !validMetadataLabel(*tpl.Category) {
			errs = append(errs, ValidationError{Code: "invalid_category", Path: p + ".category", Message: "must be non-empty without leading/trailing whitespace"})
		}

		seenTags := make([]string, 0, len(tpl.Tags))
		for ti, tag := range tpl.Tags {
			tp := fmt.Sprintf("%s.tags[%d]", p, ti)
			if !validMetadataLabel(tag) {
				errs = append(errs, ValidationError{Code: "invalid_tag", Path: tp, Message: "must be non-empty without leading/trailing whitespace"})
				continue
			}
			for _, prevTag := range seenTags {
				if strings.EqualFold(prevTag, tag) {
					errs = append(errs, ValidationError{Code: "duplicate_tag", Path: tp, Message: fmt.Sprintf("case-insensitive duplicate of %q", prevTag)})
					break
				}
			}
			seenTags = append(seenTags, tag)
		}

		if tpl.Shortcut != nil {
			sc := *tpl.Shortcut
			if !isValidShortcut(sc) {
				errs = append(errs, ValidationError{Code: "invalid_shortcut", Path: p + ".shortcut", Message: "must be single ASCII A-Z or 0-9"})
			} else if tpl.Enabled {
				if prev, dup := seenShortcuts[sc]; dup {
					errs = append(errs, ValidationError{Code: "duplicate_enabled_shortcut", Path: p + ".shortcut", Message: fmt.Sprintf("duplicates templates[%d].shortcut", prev)})
				} else {
					seenShortcuts[sc] = i
				}
			}
		}

		if !tpl.Activation.IsValid() {
			errs = append(errs, ValidationError{Code: "invalid_activation", Path: p + ".activation", Message: fmt.Sprintf("unknown activation %q", tpl.Activation)})
		}
		if !tpl.RenderMode.IsValid() {
			errs = append(errs, ValidationError{Code: "invalid_render_mode", Path: p + ".render_mode", Message: fmt.Sprintf("unknown render_mode %q", tpl.RenderMode)})
		}

		errs = append(errs, validateSource(p+".source", tpl.Source)...)
		if tpl.Icon != nil && !IsSafeLocalPath(*tpl.Icon) {
			errs = append(errs, ValidationError{Code: "invalid_icon_path", Path: p + ".icon", Message: "must be a safe local path"})
		}

		seenAliases := make(map[string]struct{}, len(tpl.Triggers))
		for ai, alias := range tpl.Triggers {
			ap := fmt.Sprintf("%s.triggers[%d]", p, ai)
			if errMsg := ValidateTriggerAlias(alias); errMsg != "" {
				errs = append(errs, ValidationError{Code: "invalid_trigger_alias", Path: ap, Message: errMsg})
				continue
			}
			if _, dup := seenAliases[alias]; dup {
				errs = append(errs, ValidationError{Code: "duplicate_template_alias", Path: ap, Message: fmt.Sprintf("duplicate alias %q within template", alias)})
			} else {
				seenAliases[alias] = struct{}{}
			}
		}
	}

	for _, conf := range CheckTriggerConflicts(c.Templates) {
		errs = append(errs, ValidationError{
			Code:    "trigger_" + string(conf.Kind),
			Path:    "templates",
			Message: fmt.Sprintf("%s between %q (%s) and %q (%s)", conf.Kind, conf.AliasA, conf.TemplateA, conf.AliasB, conf.TemplateB),
		})
	}
	return errs
}

func validateSource(path string, src Source) []ValidationError {
	switch src.Kind {
	case SourceInline:
		if src.Text == nil || src.Path != nil {
			return []ValidationError{{Code: "invalid_source", Path: path, Message: "inline source requires only text"}}
		}
		if strings.ContainsRune(*src.Text, 0) {
			return []ValidationError{{Code: "nul_in_inline_text", Path: path + ".text", Message: "inline text must not contain NUL"}}
		}
		return nil
	case SourceFile:
		if src.Path == nil || src.Text != nil {
			return []ValidationError{{Code: "invalid_source", Path: path, Message: "file source requires only path"}}
		}
		if !IsSafeLocalPath(*src.Path) {
			return []ValidationError{{Code: "invalid_file_path", Path: path + ".path", Message: "must be a non-empty local file path"}}
		}
		return nil
	default:
		return []ValidationError{{Code: "invalid_source_kind", Path: path + ".kind", Message: fmt.Sprintf("unknown source kind %q", src.Kind)}}
	}
}

// ValidateTriggerAlias enforces 1..128 Unicode code points and forbids whitespace/control runes.
func ValidateTriggerAlias(alias string) string {
	if alias == "" {
		return "trigger alias must not be empty"
	}
	if !utf8.ValidString(alias) {
		return "trigger alias must be valid UTF-8"
	}
	count := 0
	for _, r := range alias {
		count++
		if count > 128 {
			return "trigger alias exceeds 128 Unicode code points"
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "trigger alias must not contain whitespace or control characters"
		}
	}
	return ""
}

// CheckTriggerConflicts checks duplicate active aliases and early_immediate prefix-suffix collisions
// per DATA-CONTRACT.md §2.
func CheckTriggerConflicts(templates []Template) []TriggerConflict {
	type activeAlias struct {
		tplID string
		alias string
		runes []rune
		mode  ActivationMode
	}
	var active []activeAlias
	for _, tpl := range templates {
		if !tpl.Enabled || tpl.Activation == ActivationManual {
			continue
		}
		for _, alias := range tpl.Triggers {
			active = append(active, activeAlias{
				tplID: tpl.ID,
				alias: alias,
				runes: []rune(alias),
				mode:  tpl.Activation,
			})
		}
	}

	var conflicts []TriggerConflict
	seen := make(map[string]struct{})
	add := func(c TriggerConflict) {
		key := string(c.Kind) + "\x00" + c.AliasA + "\x00" + c.TemplateA + "\x00" + c.AliasB + "\x00" + c.TemplateB
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			conflicts = append(conflicts, c)
		}
	}

	for i, a := range active {
		for j, b := range active {
			if i == j {
				continue
			}
			if a.alias == b.alias {
				if a.tplID != b.tplID {
					add(TriggerConflict{Kind: ConflictDuplicate, AliasA: a.alias, TemplateA: a.tplID, AliasB: b.alias, TemplateB: b.tplID})
				}
				continue
			}
			if a.mode != ActivationImmediate {
				continue
			}
			end := len(b.runes)
			if b.mode != ActivationImmediate {
				end = len(b.runes) + 1
			}
			for k := 1; k < end; k++ {
				if runesHasSuffix(b.runes[:k], a.runes) {
					add(TriggerConflict{Kind: ConflictEarlyImmediate, AliasA: a.alias, TemplateA: a.tplID, AliasB: b.alias, TemplateB: b.tplID})
					break
				}
			}
		}
	}
	return conflicts
}

func runesHasSuffix(haystack, suffix []rune) bool {
	if len(suffix) == 0 || len(haystack) < len(suffix) {
		return false
	}
	off := len(haystack) - len(suffix)
	for i := range suffix {
		if haystack[off+i] != suffix[i] {
			return false
		}
	}
	return true
}

func ValidatePanels(pf *PanelsFile, catalog *Catalog) ([]ValidationError, []string) {
	if pf == nil {
		return []ValidationError{{Code: "nil_panels", Message: "panels file is nil"}}, nil
	}
	var errs []ValidationError
	var dangling []string

	if pf.SchemaVersion != SchemaVersion {
		errs = append(errs, ValidationError{Code: "unsupported_schema_version", Path: "schema_version", Message: fmt.Sprintf("got %d, want %d", pf.SchemaVersion, SchemaVersion)})
	}
	if !IsValidUUIDv4(pf.LibraryID) {
		errs = append(errs, ValidationError{Code: "invalid_library_id", Path: "library_id", Message: "must be lowercase UUID v4"})
	}
	if catalog != nil && pf.LibraryID != catalog.LibraryID {
		errs = append(errs, ValidationError{Code: "library_id_mismatch", Path: "library_id", Message: fmt.Sprintf("panels %s != catalog %s", pf.LibraryID, catalog.LibraryID)})
	}

	knownTemplates := make(map[string]struct{})
	if catalog != nil {
		for _, t := range catalog.Templates {
			knownTemplates[t.ID] = struct{}{}
		}
	}

	seenPanels := make(map[string]int, len(pf.Panels))
	for i, panel := range pf.Panels {
		p := fmt.Sprintf("panels[%d]", i)
		if !IsValidUUIDv4(panel.ID) {
			errs = append(errs, ValidationError{Code: "invalid_panel_id", Path: p + ".id", Message: "must be lowercase UUID v4"})
		} else if prev, dup := seenPanels[panel.ID]; dup {
			errs = append(errs, ValidationError{Code: "duplicate_panel_id", Path: p + ".id", Message: fmt.Sprintf("duplicates panels[%d].id", prev)})
		} else {
			seenPanels[panel.ID] = i
		}
		if !validMetadataLabel(panel.Name) {
			errs = append(errs, ValidationError{Code: "invalid_panel_name", Path: p + ".name", Message: "must be non-empty without leading/trailing whitespace"})
		}
		if panel.Rows < 1 || panel.Rows > 16 {
			errs = append(errs, ValidationError{Code: "invalid_rows", Path: p + ".rows", Message: "must be 1..16"})
		}
		if panel.Columns < 1 || panel.Columns > 16 {
			errs = append(errs, ValidationError{Code: "invalid_columns", Path: p + ".columns", Message: "must be 1..16"})
		}
		if len(panel.Cells) != panel.Rows*panel.Columns {
			errs = append(errs, ValidationError{Code: "grid_size_mismatch", Path: p + ".cells", Message: fmt.Sprintf("got %d cells, want %d", len(panel.Cells), panel.Rows*panel.Columns)})
		}
		if panel.Opacity <= 0 || panel.Opacity > 1 {
			errs = append(errs, ValidationError{Code: "invalid_opacity", Path: p + ".opacity", Message: "must be in (0, 1]"})
		}
		if panel.Hotkey != nil && strings.TrimSpace(*panel.Hotkey) == "" {
			errs = append(errs, ValidationError{Code: "invalid_hotkey", Path: p + ".hotkey", Message: "hotkey string must not be empty"})
		}
		if panel.Placement != nil {
			if panel.Placement.Monitor != nil && *panel.Placement.Monitor == "" {
				errs = append(errs, ValidationError{Code: "invalid_monitor", Path: p + ".placement.monitor", Message: "monitor ID must not be empty"})
			}
			if panel.Placement.Width <= 0 || panel.Placement.Height <= 0 {
				errs = append(errs, ValidationError{Code: "invalid_placement_size", Path: p + ".placement", Message: "width and height must be > 0"})
			}
		}
		for ci, cell := range panel.Cells {
			cp := fmt.Sprintf("%s.cells[%d]", p, ci)
			if cell.TemplateID == nil {
				if cell.Label != nil || cell.Icon != nil {
					errs = append(errs, ValidationError{Code: "nonempty_empty_cell", Path: cp, Message: "empty cell must have null label and icon"})
				}
				continue
			}
			if !IsValidUUIDv4(*cell.TemplateID) {
				errs = append(errs, ValidationError{Code: "invalid_cell_template_id", Path: cp + ".template_id", Message: "must be lowercase UUID v4"})
				continue
			}
			if cell.Icon != nil && !IsSafeLocalPath(*cell.Icon) {
				errs = append(errs, ValidationError{Code: "invalid_cell_icon", Path: cp + ".icon", Message: "must be a safe local path"})
			}
			if catalog != nil {
				if _, ok := knownTemplates[*cell.TemplateID]; !ok {
					dangling = append(dangling, fmt.Sprintf("%s: missing template %s", cp, *cell.TemplateID))
				}
			}
		}
	}
	return errs, dangling
}

func ValidateStatistics(sf *StatisticsFile, expectedLibraryID string) []ValidationError {
	if sf == nil {
		return []ValidationError{{Code: "nil_statistics", Message: "statistics file is nil"}}
	}
	var errs []ValidationError
	if sf.SchemaVersion != SchemaVersion {
		errs = append(errs, ValidationError{Code: "unsupported_schema_version", Path: "schema_version", Message: fmt.Sprintf("got %d, want %d", sf.SchemaVersion, SchemaVersion)})
	}
	if !IsValidUUIDv4(sf.LibraryID) {
		errs = append(errs, ValidationError{Code: "invalid_library_id", Path: "library_id", Message: "must be lowercase UUID v4"})
	}
	if expectedLibraryID != "" && sf.LibraryID != expectedLibraryID {
		errs = append(errs, ValidationError{Code: "library_id_mismatch", Path: "library_id", Message: fmt.Sprintf("statistics %s != catalog %s", sf.LibraryID, expectedLibraryID)})
	}
	seen := make(map[string]int, len(sf.Entries))
	for i, e := range sf.Entries {
		ep := fmt.Sprintf("entries[%d]", i)
		if !IsValidUUIDv4(e.TemplateID) {
			errs = append(errs, ValidationError{Code: "invalid_template_id", Path: ep + ".template_id", Message: "must be lowercase UUID v4"})
		} else if prev, dup := seen[e.TemplateID]; dup {
			errs = append(errs, ValidationError{Code: "duplicate_statistics_entry", Path: ep + ".template_id", Message: fmt.Sprintf("duplicates entries[%d]", prev)})
		} else {
			seen[e.TemplateID] = i
		}
		if e.DispatchedInsertions < 0 {
			errs = append(errs, ValidationError{Code: "negative_count", Path: ep + ".dispatched_insertions", Message: "must be >= 0"})
		}
		if e.CopyCount < 0 {
			errs = append(errs, ValidationError{Code: "negative_count", Path: ep + ".copy_count", Message: "must be >= 0"})
		}
		if e.LastUsedAt != nil && !IsValidRFC3339Profile(*e.LastUsedAt) {
			errs = append(errs, ValidationError{Code: "invalid_timestamp", Path: ep + ".last_used_at", Message: "must match RFC 3339 profile with valid calendar date"})
		}
	}
	return errs
}

func IsValidRFC3339Profile(ts string) bool {
	if !rfc3339ProfileRe.MatchString(ts) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil
}

func validMetadataLabel(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	if strings.TrimSpace(s) != s {
		return false
	}
	return !strings.ContainsRune(s, 0)
}

func isValidShortcut(s string) bool {
	if len(s) != 1 {
		return false
	}
	c := s[0]
	return (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// IsSafeLocalPath rejects empty strings, NUL, URL schemes, and Windows reserved device names.
func IsSafeLocalPath(p string) bool {
	if p == "" || !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
		return false
	}
	if strings.TrimSpace(p) == "" {
		return false
	}
	lower := strings.ToLower(p)
	for _, scheme := range []string{"http://", "https://", "file://", "powershell:", "cmd:", "ms-"} {
		if strings.HasPrefix(lower, scheme) {
			return false
		}
	}
	if strings.HasPrefix(lower, `\\.\`) || strings.HasPrefix(lower, `\\?\`) {
		return false
	}
	base := filepath.Base(strings.ReplaceAll(p, "\\", "/"))
	stem := strings.ToUpper(strings.TrimSuffix(base, filepath.Ext(base)))
	if _, reserved := winDeviceNames[stem]; reserved {
		return false
	}
	return true
}
