package engine

import (
	"errors"
	"testing"
	"time"

	"txp/internal/model"
)

func TestRenderTemplate_LiteralLegacyAndV1(t *testing.T) {
	fixedNow := time.Date(2026, 12, 11, 14, 5, 9, 0, time.Local)
	clipVal := "CLIP_{{cursor}}_{{date}}"

	// literal: nothing interpreted.
	lit, err := RenderTemplate("{{date}} {{cursor}} {{!date}}", RenderOptions{Mode: model.RenderLiteral, Now: fixedNow})
	if err != nil || lit.Text != "{{date}} {{cursor}} {{!date}}" || lit.HasActiveCursor {
		t.Fatalf("literal mismatch: %+v err=%v", lit, err)
	}

	// legacy: only {{date}} and {{time}}, even inside extra braces; new markers stay literal.
	leg, err := RenderTemplate("{{{date}}} {{time}} {{cursor}} {{clipboard}} {{!date}}", RenderOptions{Mode: model.RenderLegacy, Now: fixedNow})
	if err != nil || leg.Text != "{2026-12-11} 14:05:09 {{cursor}} {{clipboard}} {{!date}}" || leg.HasActiveCursor {
		t.Fatalf("legacy mismatch: %+v err=%v", leg, err)
	}

	// v1: escape rules, backslash preserved, clipboard output NOT re-parsed!
	v1, err := RenderTemplate(`C:\txp {{date}} {{!date}} {{!!date}} {{!cursor}} {{!clipboard}} {{! unknown }} {{Date}} {{clipboard}}`,
		RenderOptions{Mode: model.RenderV1, Now: fixedNow, ClipboardText: &clipVal})
	want := `C:\txp 2026-12-11 {{date}} {{!date}} {{cursor}} {{clipboard}} {{ unknown }} {{Date}} CLIP_{{cursor}}_{{date}}`
	if err != nil || v1.Text != want || !v1.NeedsClipboard || v1.HasActiveCursor {
		t.Fatalf("v1 mismatch: got=%q want=%q res=%+v err=%v", v1.Text, want, v1, err)
	}

	// v1 escaped clipboard alone does NOT require reading clipboard for variable.
	escClip, err := RenderTemplate("{{!clipboard}}", RenderOptions{Mode: model.RenderV1, Now: fixedNow})
	if err != nil || escClip.Text != "{{clipboard}}" || escClip.NeedsClipboard {
		t.Fatalf("escaped clipboard should not require clipboard read: %+v err=%v", escClip, err)
	}

	// v1 active cursor computes tail and Copy strips cursor without cursor movement.
	cur, err := RenderTemplate("ab{{cursor}}cd", RenderOptions{Mode: model.RenderV1, Now: fixedNow})
	if err != nil || cur.Text != "abcd" || !cur.HasActiveCursor || cur.CursorTailRunes != 2 {
		t.Fatalf("cursor mismatch: %+v err=%v", cur, err)
	}
	copyCur, err := RenderTemplate("ab{{cursor}}cd", RenderOptions{Mode: model.RenderV1, Now: fixedNow, ForCopy: true})
	if err != nil || copyCur.Text != "abcd" || copyCur.HasActiveCursor {
		t.Fatalf("copy should strip cursor without active cursor move: %+v err=%v", copyCur, err)
	}

	// Multiple active cursors rejected; NUL rejected; empty output rejected.
	if _, err := RenderTemplate("{{cursor}}x{{cursor}}", RenderOptions{Mode: model.RenderV1, Now: fixedNow}); !errors.Is(err, ErrMultipleCursors) {
		t.Fatalf("expected ErrMultipleCursors, got %v", err)
	}
	if _, err := RenderTemplate("a\x00b", RenderOptions{Mode: model.RenderV1, Now: fixedNow}); !errors.Is(err, ErrInvalidTextUTF8) {
		t.Fatalf("expected ErrInvalidTextUTF8, got %v", err)
	}
	if _, err := RenderTemplate("{{cursor}}", RenderOptions{Mode: model.RenderV1, Now: fixedNow}); !errors.Is(err, ErrEmptyRenderedOutput) {
		t.Fatalf("expected ErrEmptyRenderedOutput, got %v", err)
	}
}
