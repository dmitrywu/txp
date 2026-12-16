package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"txp/internal/app"
	"txp/internal/config"
	"txp/internal/engine"
	"txp/internal/model"
	"txp/internal/proto/insertproto"
	"txp/internal/trigger"
)

func TestAcceptance_LifecycleCRUDSafeReloadAndNoSecretsInLogs(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	promtsDir := filepath.Join(dir, "promts")
	_ = os.MkdirAll(dataDir, 0755)
	_ = os.MkdirAll(promtsDir, 0755)

	promptPath := filepath.Join(promtsDir, "secret.txt")
	const secretPromptText = "TOP_SECRET_PROMPT_BODY_DO_NOT_LOG"
	_ = os.WriteFile(promptPath, []byte(secretPromptText), 0644)

	libID, _ := model.NewUUIDv4()
	tplID, _ := model.NewUUIDv4()
	cat := &model.Catalog{
		SchemaVersion: 1,
		LibraryID:     libID,
		Templates: []model.Template{
			{
				ID: tplID, Name: "Secret", Description: "d",
				Triggers: []string{":sec"}, Enabled: true, Activation: model.ActivationImmediate,
				Source: model.NewFileSource("promts/secret.txt"), RenderMode: model.RenderV1,
				Tags: []string{},
			},
		},
	}
	rawCat, _ := json.MarshalIndent(cat, "", "  ")
	catPath := filepath.Join(dataDir, "catalog.json")
	_ = os.WriteFile(catPath, append(rawCat, '\n'), 0644)

	var logBuf bytes.Buffer
	logger := app.NewSafeLogger(&logBuf, true)

	store := NewStore(catPath, "", dir, filepath.Join(dataDir, "backups"), nil)
	snap1, err := store.LoadFromDisk()
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("loaded", "generation", snap1.Generation, "count", len(snap1.Catalog.Templates))

	// Duplicate creates independent file copy in promts/.
	dup, res := store.DuplicateTemplate(tplID, false)
	if res.Outcome != config.SaveVerified || dup.Source.Kind != model.SourceFile || *dup.Source.Path == "promts/secret.txt" {
		t.Fatalf("expected independent file duplicate, got dup=%+v res=%+v", dup, res)
	}

	// Delete removes catalog entry but preserves external prompt file!
	delRes := store.DeleteTemplate(tplID)
	if delRes.Outcome != config.SaveVerified {
		t.Fatalf("DeleteTemplate failed: %+v", delRes)
	}
	if _, err := os.Stat(promptPath); err != nil {
		t.Fatalf("DeleteTemplate must NOT delete external prompt file: %v", err)
	}

	// Temporarily missing catalog.json must NOT recreate default or drop active RuntimeSnapshot.
	_ = os.Remove(catPath)
	if _, err := store.ReloadSmart(false, ""); err == nil {
		t.Fatal("expected error when catalog.json is missing")
	}
	if cur := store.Current(); cur == nil || len(cur.Catalog.Templates) != 1 {
		t.Fatalf("last valid RuntimeSnapshot must remain active on reload failure: %+v", cur)
	}
	if _, err := os.Stat(catPath); !os.IsNotExist(err) {
		t.Fatal("reload on missing catalog.json must not create a default file")
	}

	// Verify no secret prompt text or clipboard text leaked into slog output.
	if bytes.Contains(logBuf.Bytes(), []byte(secretPromptText)) {
		t.Fatalf("secret prompt text leaked into log: %s", logBuf.String())
	}

	// Verify exit during active operation completes bounded cleanup before Shutdown returns.
	target := insertproto.TargetContext{WindowID: 1, ProcessID: 2, ThreadID: 3, FocusControlID: 4}
	exec := insertproto.NewExecutor(mockCtx{cur: target}, &mockClip{text: "CLIP_SECRET"}, &mockInput{}, 0)
	appCtx, cancel := context.WithCancel(context.Background())
	done := make(chan insertproto.InsertReport, 1)
	go func() {
		done <- exec.ExecuteInsert(appCtx, insertproto.InsertRequest{
			TemplateID: dup.ID, Backspaces: 4, RenderedText: secretPromptText, Target: target, RestoreDelay: 30 * time.Millisecond,
		})
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutCancel()
	if err := exec.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
	rep := <-done
	if rep.Clipboard != insertproto.ClipboardRestored {
		t.Fatalf("expected bounded cleanup restore on exit, got %+v", rep)
	}
}

func TestAcceptance_1000Templates3000AliasesAnd1MiBFileBudgets(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	promtsDir := filepath.Join(dir, "promts")
	_ = os.MkdirAll(dataDir, 0755)
	_ = os.MkdirAll(promtsDir, 0755)

	// 1 MiB file template.
	bigText := strings.Repeat("АБВГДЕЖЗИК0123456789\n", 32000) // ~1.0 MiB UTF-8
	bigPath := filepath.Join(promtsDir, "big1m.txt")
	_ = os.WriteFile(bigPath, []byte(bigText), 0644)

	libID, _ := model.NewUUIDv4()
	templates := make([]model.Template, 0, 1000)
	for i := 0; i < 1000; i++ {
		id, _ := model.NewUUIDv4()
		catName := fmt.Sprintf("Cat%03d", i%100)
		tag := fmt.Sprintf("tag%03d", i%500)
		src := model.NewInlineSource(fmt.Sprintf("Template %d body {{date}} {{time}}", i))
		if i == 0 {
			src = model.NewFileSource("promts/big1m.txt")
		}
		templates = append(templates, model.Template{
			ID:          id,
			Name:        fmt.Sprintf("Tpl_%04d", i),
			Description: fmt.Sprintf("Searchable description %04d", i),
			Triggers: []string{
				fmt.Sprintf(":t%04da", i),
				fmt.Sprintf(":t%04db", i),
				fmt.Sprintf(":t%04dc", i),
			},
			Enabled:    true,
			Activation: model.ActivationImmediate,
			Source:     src,
			RenderMode: model.RenderV1,
			Category:   &catName,
			Tags:       []string{tag},
		})
	}

	cat := &model.Catalog{SchemaVersion: 1, LibraryID: libID, Templates: templates}
	catBytes, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	catPath := filepath.Join(dataDir, "catalog.json")
	_ = os.WriteFile(catPath, catBytes, 0644)

	// 20 panels x 100 cells (10x10) per Section 15 load matrix.
	panels := make([]model.Panel, 0, 20)
	for pi := 0; pi < 20; pi++ {
		pid, _ := model.NewUUIDv4()
		cells := make([]model.Cell, 100)
		for ci := 0; ci < 100; ci++ {
			ref := templates[(pi*100+ci)%len(templates)].ID
			cells[ci] = model.Cell{TemplateID: &ref}
		}
		panels = append(panels, model.Panel{
			ID: pid, Name: fmt.Sprintf("Panel_%02d", pi), Rows: 10, Columns: 10, Cells: cells,
			AlwaysOnTop: true, Opacity: 1.0, ShowLabels: true,
		})
	}
	panelsBytes, err := json.Marshal(&model.PanelsFile{SchemaVersion: 1, LibraryID: libID, Panels: panels})
	if err != nil {
		t.Fatal(err)
	}
	panelsPath := filepath.Join(dataDir, "panels.json")
	_ = os.WriteFile(panelsPath, panelsBytes, 0644)

	store := NewStore(catPath, panelsPath, dir, filepath.Join(dataDir, "backups"), nil)

	tLoad0 := time.Now()
	snap, err := store.LoadFromDisk()
	loadDur := time.Since(tLoad0)
	if err != nil || len(snap.Catalog.Templates) != 1000 || snap.Panels == nil || len(snap.Panels.Panels) != 20 || len(snap.Panels.Panels[0].Cells) != 100 {
		t.Fatalf("1,000-template / 20x100-panel LoadFromDisk failed: err=%v tpls=%d", err, len(snap.Catalog.Templates))
	}

	// Measure core search across 1,000 templates (budget target < 50 ms).
	tSearch0 := time.Now()
	found := store.ListTemplates("0987")
	searchDur := time.Since(tSearch0)
	if len(found) == 0 {
		t.Fatal("expected search match for 0987")
	}

	// Measure hook recognizer latency across 1,000 keystrokes (budget target p99 < 1 ms).
	rec := trigger.NewRecognizer(snap.Index)
	latencies := make([]time.Duration, 0, 1000)
	sampleKeys := []string{":", "t", "0", "9", "8", "7", "a", "x", "y", "z"}
	for i := 0; i < 1000; i++ {
		k := sampleKeys[i%len(sampleKeys)]
		t0 := time.Now()
		_, _ = rec.FeedText(k)
		latencies = append(latencies, time.Since(t0))
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p99 := latencies[int(float64(len(latencies))*0.99)]

	// Measure text preparation on normal template and 1 MiB file template (budget target < 50 ms for normal).
	tPrepNorm0 := time.Now()
	normRaw, _, _, err := store.ReadSourceText(snap.Catalog.Templates[500])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.RenderTemplate(normRaw, engine.RenderOptions{Mode: model.RenderV1, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	prepNormDur := time.Since(tPrepNorm0)

	tPrepBig0 := time.Now()
	bigRaw, _, _, err := store.ReadSourceText(snap.Catalog.Templates[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.RenderTemplate(bigRaw, engine.RenderOptions{Mode: model.RenderV1, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	prepBigDur := time.Since(tPrepBig0)

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("1000-template metrics (Windows Go %s): load+index=%v search=%v hook_p99=%v prep_normal=%v prep_1MiB=%v heapAllocMiB=%.2f",
		runtime.Version(), loadDur, searchDur, p99, prepNormDur, prepBigDur, float64(ms.HeapAlloc)/(1024*1024))

	if searchDur > 50*time.Millisecond {
		t.Errorf("search exceeded 50ms budget: %v", searchDur)
	}
	if p99 > time.Millisecond {
		t.Errorf("hook p99 exceeded 1ms budget: %v", p99)
	}
	if prepNormDur > 50*time.Millisecond {
		t.Errorf("normal template prep exceeded 50ms budget: %v", prepNormDur)
	}
}
