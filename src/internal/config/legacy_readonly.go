package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"txp/internal/model"
)

// ParseLegacyReadOnly parses a legacy config.txt without ever creating a default file when missing.
func ParseLegacyReadOnly(path string) ([]Trigger, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if !utf8.Valid(raw) {
		return nil, nil, ErrInvalidUTF8
	}
	triggers, err := parse(strings.NewReader(string(raw)))
	if err != nil {
		return nil, nil, err
	}
	return triggers, raw, nil
}

// LegacyToCatalog projects legacy config.txt entries into an in-memory v1 Catalog (RenderLegacy)
// without rewriting any files on disk.
func LegacyToCatalog(legacyPath string) (*model.Catalog, []byte, error) {
	catalog, raw, _, err := ReadLegacyLibrary(legacyPath, "")
	return catalog, raw, err
}

// ReadLegacyLibrary projects TXT using a saved owner when present. Its boolean
// reports whether the library ID is already recorded beside the JSON target.
func ReadLegacyLibrary(legacyPath, catalogPath string) (*model.Catalog, []byte, bool, error) {
	entries, raw, err := ParseLegacyReadOnly(legacyPath)
	if err != nil {
		return nil, nil, false, err
	}
	var owner legacyOwner
	if catalogPath != "" {
		owner, err = readLegacyOwner(legacyPath, catalogPath)
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, false, err
		}
	}
	libID := owner.LibraryID
	if libID == "" {
		abs, err := filepath.Abs(legacyPath)
		if err != nil {
			return nil, nil, false, err
		}
		libID = legacyProjectionID("library\x00" + strings.ToLower(filepath.Clean(abs)))
	}
	occurrences := make(map[string]int)

	templates := make([]model.Template, 0, len(entries))
	for i, e := range entries {
		// Trigger identity is independent of text, names and shortcut edits. The
		// occurrence disambiguates manual entries without writing IDs into legacy TXT.
		identity := e.Trigger
		occurrences[identity]++
		id := legacyProjectionID(fmt.Sprintf("%s\x00%s\x00%d", libID, identity, occurrences[identity]))
		var sc *string
		if s := strings.ToUpper(strings.TrimSpace(e.ShortcutKey)); len(s) == 1 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= '0' && s[0] <= '9')) {
			v := s
			sc = &v
		}
		mode := model.ActivationImmediate
		if e.Trigger == "" {
			mode = model.ActivationManual
		} else {
			for j, other := range entries {
				if i != j && other.Trigger != "" && strings.HasPrefix(other.Trigger, e.Trigger) && other.Trigger != e.Trigger {
					mode = model.ActivationTab
					break
				}
			}
		}
		name := strings.TrimSpace(strings.TrimPrefix(e.Trigger, ":"))
		if name == "" {
			name = strings.TrimSpace(e.Trigger)
		}
		if name == "" {
			name = fmt.Sprintf("Template %d", i+1)
		}

		var src model.Source
		srcTrim := strings.TrimSpace(e.Source)
		if srcTrim == "" || strings.EqualFold(srcTrim, "replace") {
			src = model.NewInlineSource(e.Replace)
		} else {
			resolved := ResolveLegacySourcePath(legacyPath, srcTrim)
			src = model.NewFileSource(resolved)
		}
		var trigs []string
		if e.Trigger != "" {
			trigs = []string{e.Trigger}
		} else {
			trigs = []string{}
		}
		templates = append(templates, model.Template{
			ID:          id,
			Name:        name,
			Description: e.Description,
			Triggers:    trigs,
			Shortcut:    sc,
			Enabled:     true,
			Activation:  mode,
			Source:      src,
			RenderMode:  model.RenderLegacy,
			Tags:        []string{},
		})
	}
	return &model.Catalog{
		SchemaVersion: model.SchemaVersion,
		LibraryID:     libID,
		Templates:     templates,
	}, raw, owner.LibraryID != "", nil
}

// Legacy projection IDs are deterministic UUID-shaped identifiers.
func legacyProjectionID(key string) string {
	b := sha256.Sum256([]byte(key))
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
