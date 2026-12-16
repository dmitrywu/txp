package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"txp/internal/config"
	"txp/internal/model"
	"txp/internal/proto/insertproto"
)

func TestStore_StaleGenerationRejectedAndEditSafeSave(t *testing.T) {
	dir := t.TempDir()
	catPath := filepath.Join(dir, "data", "catalog.json")
	promtsDir := filepath.Join(dir, "promts")
	backupDir := filepath.Join(dir, "data", "backups")
	_ = os.MkdirAll(filepath.Dir(catPath), 0755)
	_ = os.MkdirAll(promtsDir, 0755)

	promptFile := filepath.Join(promtsDir, "p.txt")
	_ = os.WriteFile(promptFile, []byte("Line1\r\nLine2"), 0644)

	libID, _ := model.NewUUIDv4()
	tplID, _ := model.NewUUIDv4()
	catJSON := `{
  "schema_version": 1,
  "library_id": "` + libID + `",
  "templates": [
    {
      "id": "` + tplID + `",
      "name": "P",
      "description": "desc",
      "triggers": [":p"],
      "shortcut": "P",
      "enabled": true,
      "activation": "immediate",
      "source": {"kind": "file", "path": "promts/p.txt"},
      "render_mode": "v1",
      "category": null,
      "tags": [],
      "icon": null,
      "favorite": false
    }
  ]
}`
	_ = os.WriteFile(catPath, []byte(catJSON), 0644)

	store := NewStore(catPath, "", dir, backupDir, nil)
	snap1, err := store.LoadFromDisk()
	if err != nil || snap1.Generation != 1 {
		t.Fatalf("LoadFromDisk failed: snap=%+v err=%v", snap1, err)
	}

	// Publish a newer generation (gen 2), then try publishing a delayed candidate based on gen 1 -> must fail!
	snap2, err := store.PublishCandidate(1, snap1.Catalog, snap1.CatalogSHA256, nil, nil)
	if err != nil || snap2.Generation != 2 {
		t.Fatalf("PublishCandidate gen 2 failed: %v", err)
	}
	if _, err := store.PublishCandidate(1, snap1.Catalog, snap1.CatalogSHA256, nil, nil); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("expected ErrStaleGeneration, got %v", err)
	}

	// BeginEdit + SaveEdit preserves CRLF and verifies file via SafeSave.
	sess, err := store.BeginEdit(tplID)
	if err != nil || sess.Text != "Line1\nLine2" || sess.OrigLineEnding != "\r\n" {
		t.Fatalf("BeginEdit unexpected: sess=%+v err=%v", sess, err)
	}
	res := store.SaveEdit(sess, "Updated\nText")
	if res.Outcome != config.SaveVerified {
		t.Fatalf("SaveEdit failed: %+v", res)
	}
	saved, _ := os.ReadFile(promptFile)
	if string(saved) != "Updated\r\nText" {
		t.Fatalf("expected CRLF preserved, got %q", string(saved))
	}

	// Concurrent external edit on promptFile must fail SaveEdit with not_saved_original_intact.
	_ = os.WriteFile(promptFile, []byte("External\r\nChange"), 0644)
	conflictRes := store.SaveEdit(sess, "ShouldFail")
	if conflictRes.Outcome != config.SaveNotSavedIntact {
		t.Fatalf("expected SaveNotSavedIntact on external file edit, got %+v", conflictRes)
	}
	stillExternal, _ := os.ReadFile(promptFile)
	if string(stillExternal) != "External\r\nChange" {
		t.Fatalf("external edit overwritten: %q", string(stillExternal))
	}
}

type mockCtx struct{ cur insertproto.TargetContext }

func (m mockCtx) CurrentContext() (insertproto.TargetContext, error) { return m.cur, nil }
func (m mockCtx) HeldModifiers() (insertproto.HeldModifiers, error) {
	return insertproto.HeldModifiers{}, nil
}

type mockClip struct{ text string }

func (m *mockClip) CaptureSnapshot(context.Context, int) (insertproto.ClipboardSnapshot, error) {
	return insertproto.ClipboardSnapshot{Seq: 1, HasText: true, Text: m.text}, nil
}
func (m *mockClip) ReadTextForVariable(context.Context) (string, bool, bool, error) {
	return m.text, true, false, nil
}
func (m *mockClip) PublishTemporary(context.Context, uint32, string) (uint32, bool, error) {
	return 2, true, nil
}
func (m *mockClip) VerifyOwnPublish(uint32) (bool, bool, error) { return true, false, nil }
func (m *mockClip) RestoreSnapshot(context.Context, uint32, insertproto.ClipboardSnapshot) insertproto.ClipboardOutcome {
	return insertproto.ClipboardRestored
}
func (m *mockClip) CopyPermanent(_ context.Context, t string) insertproto.CopyReport {
	m.text = t
	return insertproto.CopyReport{Outcome: insertproto.CopySucceeded}
}

type mockInput struct {
	enterCalled bool
	cursorSteps int
}

func (m *mockInput) DispatchPaste(int) (int, int, bool, error) { return 4, 4, true, nil }
func (m *mockInput) CleanupCtrlUp() insertproto.InputCleanupOutcome {
	return insertproto.InputCleanupNotNeeded
}
func (m *mockInput) SendEnter() (bool, error)               { m.enterCalled = true; return true, nil }
func (m *mockInput) MoveCursorLeft(steps int) (bool, error) { m.cursorSteps = steps; return true, nil }

func TestStore_ExecuteTemplateInsertAndCopy(t *testing.T) {
	dir := t.TempDir()
	catPath := filepath.Join(dir, "catalog.json")
	libID, _ := model.NewUUIDv4()
	tplClip, _ := model.NewUUIDv4()
	tplMissing, _ := model.NewUUIDv4()

	catJSON := `{
  "schema_version": 1,
  "library_id": "` + libID + `",
  "templates": [
    {
      "id": "` + tplClip + `",
      "name": "ClipEsc",
      "description": "",
      "triggers": [":ce"],
      "shortcut": null,
      "enabled": true,
      "activation": "immediate",
      "source": {"kind": "inline", "text": "{{!clipboard}}={{clipboard}}{{cursor}}!"},
      "render_mode": "v1",
      "category": null,
      "tags": [],
      "icon": null,
      "favorite": false
    },
    {
      "id": "` + tplMissing + `",
      "name": "MissingFile",
      "description": "",
      "triggers": [":mf"],
      "shortcut": null,
      "enabled": true,
      "activation": "immediate",
      "source": {"kind": "file", "path": "promts/does_not_exist.txt"},
      "render_mode": "v1",
      "category": null,
      "tags": [],
      "icon": null,
      "favorite": false
    }
  ]
}`
	_ = os.WriteFile(catPath, []byte(catJSON), 0644)

	store := NewStore(catPath, "", dir, filepath.Join(dir, "backups"), nil)
	if _, err := store.LoadFromDisk(); err != nil {
		t.Fatal(err)
	}

	target := insertproto.TargetContext{WindowID: 1, ProcessID: 2, ThreadID: 3, FocusControlID: 4}
	clip := &mockClip{text: "USER_VAL"}
	inp := &mockInput{}
	exec := insertproto.NewExecutor(mockCtx{cur: target}, clip, inp, 0)

	// Insert with {{cursor}} forbids Auto Enter and dispatches cursor left step.
	rep, err := store.ExecuteTemplateInsert(context.Background(), exec, tplClip, 3, target, true)
	if err != nil || rep.Input != insertproto.InputDispatched || rep.PostAction != insertproto.PostActionDispatched || inp.cursorSteps != 1 || inp.enterCalled {
		t.Fatalf("unexpected insert result: rep=%+v err=%v steps=%d enterCalled=%t", rep, err, inp.cursorSteps, inp.enterCalled)
	}

	// Copy strips active {{cursor}} and substitutes {{!clipboard}} vs {{clipboard}} cleanly.
	crep, err := store.ExecuteTemplateCopy(context.Background(), exec, tplClip, clip.ReadTextForVariable)
	if err != nil || crep.Outcome != insertproto.CopySucceeded || clip.text != "{{clipboard}}=USER_VAL!" {
		t.Fatalf("unexpected copy result: crep=%+v err=%v text=%q", crep, err, clip.text)
	}

	// Missing source file refuses instead of substituting file path as text.
	mrep, err := store.ExecuteTemplateInsert(context.Background(), exec, tplMissing, 3, target, false)
	if err == nil || mrep.Input != insertproto.InputNotDispatched || mrep.Clipboard != insertproto.ClipboardUnchanged {
		t.Fatalf("missing source must refuse cleanly: rep=%+v err=%v", mrep, err)
	}
}
