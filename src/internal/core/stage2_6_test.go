package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"txp/internal/config"
	"txp/internal/engine"
	"txp/internal/model"
	"txp/internal/proto/insertproto"
)

func TestStage2_6_PanelsStatsImportConvertAndCursor(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	promtsDir := filepath.Join(dir, "promts")
	importDir := filepath.Join(dir, "inbox")
	_ = os.MkdirAll(dataDir, 0755)
	_ = os.MkdirAll(promtsDir, 0755)
	_ = os.MkdirAll(importDir, 0755)

	_ = os.WriteFile(filepath.Join(importDir, "alpha.txt"), []byte("Alpha body"), 0644)
	_ = os.WriteFile(filepath.Join(importDir, "beta.md"), []byte("# Beta"), 0644)
	_ = os.WriteFile(filepath.Join(importDir, "ignore.bin"), []byte("skip"), 0644)

	libID, _ := model.NewUUIDv4()
	tplID, _ := model.NewUUIDv4()
	cat := &model.Catalog{
		SchemaVersion: 1,
		LibraryID:     libID,
		Templates: []model.Template{
			{
				ID: tplID, Name: "Base", Description: "d",
				Triggers: []string{":base"}, Enabled: true, Activation: model.ActivationImmediate,
				Source: model.NewInlineSource("Hello {{cursor}}world!"), RenderMode: model.RenderV1,
				Tags: []string{"Work"}, Favorite: true,
			},
		},
	}
	rawCat, _ := json.MarshalIndent(cat, "", "  ")
	catPath := filepath.Join(dataDir, "catalog.json")
	panelsPath := filepath.Join(dataDir, "panels.json")
	statsPath := filepath.Join(dataDir, "statistics.json")
	_ = os.WriteFile(catPath, append(rawCat, '\n'), 0644)

	store := NewStore(catPath, panelsPath, dir, filepath.Join(dataDir, "backups"), nil)
	if _, err := store.LoadFromDisk(); err != nil {
		t.Fatal(err)
	}

	// Stage 6: explicit folder import (.txt/.md only), skips already-imported on repeat.
	imp1 := store.ImportFromFolder(importDir)
	if imp1.Save.Outcome != config.SaveVerified || imp1.Imported != 2 || imp1.Skipped != 0 {
		t.Fatalf("unexpected import summary: %+v", imp1)
	}
	imp2 := store.ImportFromFolder(importDir)
	if imp2.Imported != 0 || imp2.Skipped != 2 {
		t.Fatalf("second import should skip existing files: %+v", imp2)
	}

	// Stage 2: Inline -> File -> Inline preserves content & original file.
	if res := store.ConvertInlineToFile(tplID, "promts/base.txt"); res.Outcome != config.SaveVerified {
		t.Fatalf("ConvertInlineToFile failed: %+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(promtsDir, "base.txt")); err != nil || string(b) != "Hello {{cursor}}world!" {
		t.Fatalf("converted file mismatch: %q err=%v", string(b), err)
	}
	if res := store.ConvertFileToInline(tplID); res.Outcome != config.SaveVerified {
		t.Fatalf("ConvertFileToInline failed: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(promtsDir, "base.txt")); err != nil {
		t.Fatalf("ConvertFileToInline must keep external file intact: %v", err)
	}

	// Stage 6: FilterTemplates by favorite/tag/query + MoveTemplate reorder.
	if favs := store.FilterTemplates(FilterOptions{OnlyFavs: true, Tag: "work"}); len(favs) != 1 || favs[0].ID != tplID {
		t.Fatalf("FilterTemplates favorite+tag failed: %+v", favs)
	}
	if res := store.MoveTemplate(tplID, 1); res.Outcome != config.SaveVerified {
		t.Fatalf("MoveTemplate failed: %+v", res)
	}
	if store.Current().Catalog.Templates[1].ID != tplID {
		t.Fatalf("expected moved template at index 1")
	}

	// Stage 4: Panels CRUD, resize guard against dropping occupied cells, and monitor placement clamping.
	panel, pRes := store.CreatePanel("Main", 2, 2)
	if pRes.Outcome != config.SaveVerified {
		t.Fatalf("CreatePanel failed: %+v", pRes)
	}
	if r := store.SetPanelCell(panel.ID, 1, 1, model.Cell{TemplateID: &tplID}); r.Outcome != config.SaveVerified {
		t.Fatalf("SetPanelCell failed: %+v", r)
	}
	if r := store.ResizePanel(panel.ID, 1, 1, false); !errors.Is(r.Err, ErrPanelResizeWouldDrop) {
		t.Fatalf("expected ErrPanelResizeWouldDrop when shrinking over occupied cell, got %+v", r)
	}
	if r := store.ResizePanel(panel.ID, 1, 1, true); r.Outcome != config.SaveVerified {
		t.Fatalf("ResizePanel with explicit clear failed: %+v", r)
	}
	clamped := ClampPlacement(&model.Placement{X: 9999, Y: -50, Width: 300, Height: 200}, []MonitorRect{
		{ID: "mon1", Left: 0, Top: 0, Right: 1920, Bottom: 1040},
	})
	if clamped.X != 1620 || clamped.Y != 0 {
		t.Fatalf("ClampPlacement unexpected: %+v", clamped)
	}

	// Stage 2/6: Statistics opt-in + corruption refusal + reset.
	stats := NewStatsTracker(statsPath, filepath.Join(dataDir, "backups"), libID, false, nil)
	_ = stats.RecordInsertDispatched(tplID, time.Now())
	if _, err := os.Stat(statsPath); !os.IsNotExist(err) {
		t.Fatal("disabled stats must not create statistics.json")
	}
	stats.SetEnabled(true)
	if err := stats.RecordInsertDispatched(tplID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := stats.RecordCopySucceeded(tplID, time.Now()); err != nil {
		t.Fatal(err)
	}
	sf, err := stats.Load()
	if err != nil || len(sf.Entries) != 1 || sf.Entries[0].DispatchedInsertions != 1 || sf.Entries[0].CopyCount != 1 {
		t.Fatalf("unexpected stats after recording: sf=%+v err=%v", sf, err)
	}
	// Corrupted stats must not be silently overwritten.
	_ = os.WriteFile(statsPath, []byte(`{corrupt`), 0644)
	if _, err := stats.Load(); err == nil {
		t.Fatal("expected error loading corrupt statistics.json")
	}
	if err := stats.RecordInsertDispatched(tplID, time.Now()); err == nil {
		t.Fatal("corrupt stats must refuse overwrite")
	}
	if err := stats.Reset(); err != nil {
		t.Fatal(err)
	}

	// Stage 5: Cursor positioning moves by exact tail steps on supported BMP text and skips unsupported astral tail.
	target := insertproto.TargetContext{WindowID: 1, ProcessID: 2, ThreadID: 3, FocusControlID: 4}
	inp := &mockInput{}
	exec := insertproto.NewExecutor(mockCtx{cur: target}, &mockClip{text: "orig"}, inp, 0)
	rep, err := store.ExecuteTemplateInsert(context.Background(), exec, tplID, 5, target, true)
	if err != nil || rep.PostAction != insertproto.PostActionDispatched || inp.cursorSteps != 6 || inp.enterCalled {
		t.Fatalf("expected 6 VK_LEFT steps for 'world!' and no Enter, got rep=%+v steps=%d enter=%t err=%v", rep, inp.cursorSteps, inp.enterCalled, err)
	}

	if _, ok := engine.CountCursorLeftSteps("🚀"); ok {
		t.Fatal("astral emoji tail should report CursorSupported=false")
	}
}
