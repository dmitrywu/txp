package model

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
)

const SchemaVersion = 1

type ActivationMode string

const (
	ActivationImmediate ActivationMode = "immediate"
	ActivationSpace     ActivationMode = "space"
	ActivationTab       ActivationMode = "tab"
	ActivationEnter     ActivationMode = "enter"
	ActivationManual    ActivationMode = "manual"
)

func (m ActivationMode) IsValid() bool {
	switch m {
	case ActivationImmediate, ActivationSpace, ActivationTab, ActivationEnter, ActivationManual:
		return true
	default:
		return false
	}
}

type RenderMode string

const (
	RenderLiteral RenderMode = "literal"
	RenderLegacy  RenderMode = "legacy"
	RenderV1      RenderMode = "v1"
)

func (m RenderMode) IsValid() bool {
	switch m {
	case RenderLiteral, RenderLegacy, RenderV1:
		return true
	default:
		return false
	}
}

type SourceKind string

const (
	SourceInline SourceKind = "inline"
	SourceFile   SourceKind = "file"
)

// Source represents either an inline text payload or a local file path.
// Exactly one branch is valid at a time.
type Source struct {
	Kind SourceKind
	Text *string
	Path *string
}

func NewInlineSource(text string) Source {
	return Source{Kind: SourceInline, Text: &text}
}

func NewFileSource(path string) Source {
	return Source{Kind: SourceFile, Path: &path}
}

func (s Source) MarshalJSON() ([]byte, error) {
	switch s.Kind {
	case SourceInline:
		text := ""
		if s.Text != nil {
			text = *s.Text
		}
		return json.Marshal(struct {
			Kind SourceKind `json:"kind"`
			Text string     `json:"text"`
		}{Kind: SourceInline, Text: text})
	case SourceFile:
		path := ""
		if s.Path != nil {
			path = *s.Path
		}
		return json.Marshal(struct {
			Kind SourceKind `json:"kind"`
			Path string     `json:"path"`
		}{Kind: SourceFile, Path: path})
	default:
		return nil, fmt.Errorf("invalid source kind %q", s.Kind)
	}
}

// Template is the canonical unit of the TXP library.
type Template struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Triggers    []string       `json:"triggers"`
	Shortcut    *string        `json:"shortcut"`
	Enabled     bool           `json:"enabled"`
	Activation  ActivationMode `json:"activation"`
	Source      Source         `json:"source"`
	RenderMode  RenderMode     `json:"render_mode"`
	Category    *string        `json:"category"`
	Tags        []string       `json:"tags"`
	Icon        *string        `json:"icon"`
	Favorite    bool           `json:"favorite"`
}

// NewTemplate creates a Template with v1 defaults (UUID v4, enabled=true, immediate, v1).
func NewTemplate(name string, src Source) (Template, error) {
	id, err := NewUUIDv4()
	if err != nil {
		return Template{}, err
	}
	return Template{
		ID:          id,
		Name:        strings.TrimSpace(name),
		Description: "",
		Triggers:    []string{},
		Shortcut:    nil,
		Enabled:     true,
		Activation:  ActivationImmediate,
		Source:      src,
		RenderMode:  RenderV1,
		Category:    nil,
		Tags:        []string{},
		Icon:        nil,
		Favorite:    false,
	}, nil
}

// Catalog represents data/catalog.json.
type Catalog struct {
	SchemaVersion int        `json:"schema_version"`
	LibraryID     string     `json:"library_id"`
	Templates     []Template `json:"templates"`
}

// Cell represents one slot inside a Panel grid.
type Cell struct {
	TemplateID *string `json:"template_id"`
	Label      *string `json:"label"`
	Icon       *string `json:"icon"`
}

// Placement defines a panel rectangle in DIP relative to a monitor work area.
type Placement struct {
	Monitor *string `json:"monitor"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
}

// Panel represents a quick-access template grid referencing Template IDs.
type Panel struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Rows        int        `json:"rows"`
	Columns     int        `json:"columns"`
	Cells       []Cell     `json:"cells"`
	Hotkey      *string    `json:"hotkey"`
	Placement   *Placement `json:"placement"`
	AlwaysOnTop bool       `json:"always_on_top"`
	AutoHide    bool       `json:"auto_hide"`
	Opacity     float64    `json:"opacity"`
	ShowLabels  bool       `json:"show_labels"`
}

// PanelsFile represents data/panels.json.
type PanelsFile struct {
	SchemaVersion int     `json:"schema_version"`
	LibraryID     string  `json:"library_id"`
	Panels        []Panel `json:"panels"`
}

// StatsEntry holds aggregated counters for one template without private history.
type StatsEntry struct {
	TemplateID           string  `json:"template_id"`
	DispatchedInsertions int64   `json:"dispatched_insertions"`
	CopyCount            int64   `json:"copy_count"`
	LastUsedAt           *string `json:"last_used_at"`
}

// StatisticsFile represents data/statistics.json.
type StatisticsFile struct {
	SchemaVersion int          `json:"schema_version"`
	LibraryID     string       `json:"library_id"`
	Entries       []StatsEntry `json:"entries"`
}

// NewUUIDv4 generates a lowercase RFC 4122 version-4 UUID.
func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// IsValidUUIDv4 verifies exact 36-char lowercase UUID v4 format.
func IsValidUUIDv4(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		case 14:
			if c != '4' {
				return false
			}
		case 19:
			if c != '8' && c != '9' && c != 'a' && c != 'b' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
	}
	return true
}
