package engine

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"txp/internal/model"
)

var (
	ErrInvalidTextUTF8       = errors.New("template text must be valid UTF-8 without NUL")
	ErrMultipleCursors       = errors.New("v1 template allows at most one active {{cursor}}")
	ErrClipboardValueMissing = errors.New("clipboard snapshot required for {{clipboard}}")
	ErrEmptyRenderedOutput   = errors.New("rendered output is empty")
)

type RenderOptions struct {
	Mode          model.RenderMode
	Now           time.Time
	ClipboardText *string
	ForCopy       bool
	Preview       bool
}

type RenderResult struct {
	Text            string
	NeedsClipboard  bool
	HasActiveCursor bool
	CursorTailRunes int
	CursorSupported bool
	Unsupported     bool
}

// InspectTemplate parses variables without requiring live clipboard data (used for Preview/planning).
func InspectTemplate(raw string, mode model.RenderMode) (RenderResult, error) {
	dummy := ""
	return renderInternal(raw, RenderOptions{
		Mode:          mode,
		Now:           time.Now(),
		ClipboardText: &dummy,
		Preview:       true,
	})
}

// RenderTemplate evaluates raw template text using the selected render_mode and fixed snapshots.
func RenderTemplate(raw string, opts RenderOptions) (RenderResult, error) {
	res, err := renderInternal(raw, opts)
	if err != nil {
		return RenderResult{}, err
	}
	if !opts.Preview && res.Text == "" {
		return RenderResult{}, ErrEmptyRenderedOutput
	}
	return res, nil
}

func renderInternal(raw string, opts RenderOptions) (RenderResult, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return RenderResult{}, ErrInvalidTextUTF8
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	switch opts.Mode {
	case model.RenderLiteral:
		return RenderResult{Text: raw}, nil

	case model.RenderLegacy:
		dateStr := now.Format("2006-01-02")
		timeStr := now.Format("15:04:05")
		out := raw
		if strings.Contains(out, "{{date}}") {
			out = strings.ReplaceAll(out, "{{date}}", dateStr)
		}
		if strings.Contains(out, "{{time}}") {
			out = strings.ReplaceAll(out, "{{time}}", timeStr)
		}
		return RenderResult{Text: out}, nil

	case model.RenderV1:
		return renderV1(raw, now, opts)

	default:
		return RenderResult{Unsupported: true}, errors.New("unsupported render_mode: " + string(opts.Mode))
	}
}

func renderV1(raw string, now time.Time, opts RenderOptions) (RenderResult, error) {
	dateStr := now.Format("2006-01-02")
	timeStr := now.Format("15:04:05")

	var b strings.Builder
	b.Grow(len(raw))
	var res RenderResult
	cursorCount := 0
	cursorOutByte := -1

	for i := 0; i < len(raw); {
		idx := strings.Index(raw[i:], "{{")
		if idx < 0 {
			b.WriteString(raw[i:])
			break
		}
		b.WriteString(raw[i : i+idx])
		start := i + idx
		closeRel := strings.Index(raw[start+2:], "}}")
		if closeRel < 0 {
			// Unclosed "{{": keep remaining literal.
			b.WriteString(raw[start:])
			break
		}
		body := raw[start+2 : start+2+closeRel]
		// Nested "{{" inside block means the outer "{{" was literal text up to the inner "{{".
		if nested := strings.Index(body, "{{"); nested >= 0 {
			b.WriteString(raw[start : start+2+nested])
			i = start + 2 + nested
			continue
		}
		if strings.ContainsRune(body, '{') || strings.ContainsRune(body, '}') {
			b.WriteString(raw[start : start+2+closeRel+2])
			i = start + 2 + closeRel + 2
			continue
		}

		if strings.HasPrefix(body, "!") {
			// Escape rule: {{!BODY}} outputs {{BODY}} literally without re-parsing.
			b.WriteString("{{")
			b.WriteString(body[1:])
			b.WriteString("}}")
			i = start + 2 + closeRel + 2
			continue
		}

		switch body {
		case "date":
			b.WriteString(dateStr)
		case "time":
			b.WriteString(timeStr)
		case "clipboard":
			res.NeedsClipboard = true
			if opts.ClipboardText == nil {
				if !opts.Preview {
					return RenderResult{}, ErrClipboardValueMissing
				}
			} else {
				if !utf8.ValidString(*opts.ClipboardText) || strings.ContainsRune(*opts.ClipboardText, 0) {
					return RenderResult{}, ErrInvalidTextUTF8
				}
				b.WriteString(*opts.ClipboardText)
			}
		case "cursor":
			cursorCount++
			if cursorCount > 1 {
				return RenderResult{}, ErrMultipleCursors
			}
			if !opts.ForCopy {
				res.HasActiveCursor = true
				cursorOutByte = b.Len()
			}
		default:
			// Unknown variable names remain literal.
			b.WriteString(raw[start : start+2+closeRel+2])
		}
		i = start + 2 + closeRel + 2
	}

	res.Text = b.String()
	if res.HasActiveCursor && cursorOutByte >= 0 && cursorOutByte <= len(res.Text) {
		steps, ok := CountCursorLeftSteps(res.Text[cursorOutByte:])
		res.CursorTailRunes = steps
		res.CursorSupported = ok
	}
	return res, nil
}

// CountCursorLeftSteps computes VK_LEFT steps for the tail after {{cursor}}.
// Returns supported=false for complex grapheme clusters (combining marks, ZWJ, astral runes)
// so TXP never moves the caret by a known-wrong step count.
func CountCursorLeftSteps(tail string) (int, bool) {
	norm := strings.ReplaceAll(tail, "\r\n", "\n")
	steps := 0
	for _, r := range norm {
		if r > 0xFFFF || r == 0x200D || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Me, r) {
			return 0, false
		}
		steps++
	}
	return steps, true
}
