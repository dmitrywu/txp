package trigger

import (
	"sync"
	"testing"

	"txp/internal/model"
	"txp/internal/proto/insertproto"
)

func makeTpl(id, alias string, mode model.ActivationMode, enabled bool) model.Template {
	txt := "body"
	return model.Template{
		ID:          id,
		Name:        alias,
		Description: "",
		Triggers:    []string{alias},
		Enabled:     enabled,
		Activation:  mode,
		Source:      model.NewInlineSource(txt),
		RenderMode:  model.RenderV1,
		Tags:        []string{},
	}
}

func TestMatchedTriggerClearsTypedPrefix(t *testing.T) {
	for _, mode := range []model.ActivationMode{model.ActivationImmediate, model.ActivationTab} {
		t.Run(string(mode), func(t *testing.T) {
			rec := NewRecognizer(BuildIndex(&model.Catalog{Templates: []model.Template{
				makeTpl("first", ":x", mode, true),
				makeTpl("second", ":anchor", model.ActivationImmediate, true),
			}}))
			match, fired := rec.FeedText(":a:x")
			if mode == model.ActivationImmediate {
				if !fired || match.TemplateID != "first" {
					t.Fatalf("immediate match: %+v, fired=%t", match, fired)
				}
			} else {
				if fired {
					t.Fatalf("match before confirmation: %+v", match)
				}
				out := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseDown, false)
				if !out.Absorb || out.Match == nil || out.Match.TemplateID != "first" {
					t.Fatalf("confirmed match: %+v", out)
				}
				for _, phase := range []insertproto.KeyPhase{insertproto.PhaseRepeat, insertproto.PhaseUp} {
					if out := rec.OnConfirmKey(insertproto.ConfirmTab, phase, false); !out.Absorb || out.Match != nil {
						t.Fatalf("confirmation phase %v: %+v", phase, out)
					}
				}
			}
			if match, fired := rec.FeedText("nchor"); fired {
				t.Fatalf("typed suffix matched across replacement: %+v", match)
			}
			if match, fired := rec.FeedText(":anchor"); !fired || match.TemplateID != "second" {
				t.Fatalf("new alias after replacement: %+v, fired=%t", match, fired)
			}
		})
	}
}

func TestReloadPreservesPartialAliasForSameRules(t *testing.T) {
	cat := &model.Catalog{Templates: []model.Template{
		makeTpl("one", ":hello", model.ActivationTab, true),
		makeTpl("two", ":other", model.ActivationImmediate, true),
	}}
	rec := NewRecognizer(BuildIndex(cat))
	rec.FeedText(":hel")
	cat.Templates[0].Name = "New editor label"
	cat.Templates[0].Source = model.NewInlineSource("Changed file/body content")
	cat.Templates[0], cat.Templates[1] = cat.Templates[1], cat.Templates[0]
	rec.SwapIndex(BuildIndex(cat))
	if rec.BufferLen() != 4 {
		t.Fatal("metadata/content/order reload lost the partial alias")
	}
	rec.FeedText("lo")
	out := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseDown, false)
	if out.Match == nil || out.Match.TemplateID != "one" || !out.Absorb {
		t.Fatalf("same-rule reload broke completion: %+v", out)
	}
	// An actual rule change clears history but must not leak the release of an
	// already swallowed confirmation key.
	cat.Templates[1].Triggers = []string{":changed"}
	rec.SwapIndex(BuildIndex(cat))
	if up := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseUp, false); !up.Absorb {
		t.Fatal("rule change leaked the absorbed confirmation release")
	}
	rec.FeedText(":cha")
	cat.Templates[1].Enabled = false
	rec.SwapIndex(BuildIndex(cat))
	if rec.BufferLen() != 0 {
		t.Fatal("changed matching rules retained obsolete alias history")
	}
}

func TestRecognizerConcurrentReloadPauseAndInput(t *testing.T) {
	cat := &model.Catalog{Templates: []model.Template{makeTpl("one", ":race", model.ActivationTab, true)}}
	first, second := BuildIndex(cat), BuildIndex(cat)
	rec := NewRecognizer(first)
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				switch worker {
				case 0:
					rec.FeedText(":race")
					rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseDown, false)
					rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseRepeat, true)
					rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseUp, true)
				case 1:
					rec.SwapIndex(second)
					rec.SwapIndex(first)
				case 2:
					rec.SetPaused(i%2 == 0)
					_ = rec.IsPaused()
				case 3:
					rec.OnBackspace()
					rec.OnForeignSyntheticInput()
					_ = rec.BufferLen()
				}
			}
		}(worker)
	}
	wg.Wait()
	if got := rec.BufferLen(); got > first.MaxRuneLen() {
		t.Fatalf("recognizer buffer grew beyond index bound: %d", got)
	}
}

func TestPhysicalHookPhasesRemainAbsorbedAcrossResetAndPause(t *testing.T) {
	for _, key := range []struct {
		vk      uint32
		confirm insertproto.ConfirmKey
		mode    model.ActivationMode
	}{
		{0x20, insertproto.ConfirmSpace, model.ActivationSpace},
		{0x09, insertproto.ConfirmTab, model.ActivationTab},
		{0x0D, insertproto.ConfirmEnter, model.ActivationEnter},
	} {
		rec := NewRecognizer(BuildIndex(&model.Catalog{Templates: []model.Template{makeTpl("one", ":go", key.mode, true)}}))
		var phases insertproto.KeyPhaseTracker
		rec.FeedText(":go")
		out := rec.OnConfirmKey(key.confirm, phases.Observe(key.vk, true), false)
		if out.Match == nil || !out.Absorb {
			t.Fatalf("down: %+v", out)
		}
		rec.Reset() // e.g. focus changes while key is held
		rec.SetPaused(true)
		for i := 0; i < 3; i++ {
			out = rec.OnConfirmKey(key.confirm, phases.Observe(key.vk, true), true)
			if !out.Absorb || out.Match != nil {
				t.Fatalf("repeat escaped after reset/pause: %+v", out)
			}
		}
		out = rec.OnConfirmKey(key.confirm, phases.Observe(key.vk, false), true)
		if !out.Absorb || out.Match != nil {
			t.Fatalf("release escaped: %+v", out)
		}
		out = rec.OnConfirmKey(key.confirm, phases.Observe(key.vk, true), false)
		if out.Absorb {
			t.Fatal("fresh unmatched key stayed swallowed")
		}
	}
}

func TestRecognizer_FiveModesLongestSuffixAndConflicts(t *testing.T) {
	cat := &model.Catalog{
		SchemaVersion: 1,
		LibraryID:     "7c5c919a-d208-4fe3-bacc-9fbe1f7f0327",
		Templates: []model.Template{
			makeTpl("11111111-1111-4111-8111-111111111111", "sum", model.ActivationImmediate, true),
			makeTpl("22222222-2222-4222-8222-222222222222", ":sum", model.ActivationImmediate, true), // longest suffix wins
			makeTpl("33333333-3333-4333-8333-333333333333", ":stst", model.ActivationTab, true),
			makeTpl("44444444-4444-4444-8444-444444444444", ":stst_v", model.ActivationImmediate, true),
			makeTpl("55555555-5555-4555-8555-555555555555", ":sp", model.ActivationSpace, true),
			makeTpl("66666666-6666-4666-8666-666666666666", ":en", model.ActivationEnter, true),
			makeTpl("77777777-7777-4777-8777-777777777777", ":man", model.ActivationManual, true),
			makeTpl("88888888-8888-4888-8888-888888888888", ":off", model.ActivationImmediate, false),
		},
	}
	idx := BuildIndex(cat)
	if len(idx.Overlaps) == 0 {
		t.Fatalf("expected simultaneous overlap diagnostic between sum and :sum")
	}
	if idx.MaxRuneLen() != len([]rune(":stst_v")) {
		t.Fatalf("expected maxRuneLen=%d, got %d", len([]rune(":stst_v")), idx.MaxRuneLen())
	}

	rec := NewRecognizer(idx)

	// Simultaneous immediate suffix: typing ":sum" triggers ":sum" (4) instead of "sum" (3) on last char?
	// Note: typing ":" -> "s" -> "u" -> "m": on "m", buffer is ":sum", longest match ":sum" wins!
	if _, ok := rec.FeedText(":su"); ok {
		t.Fatal("should not match :su")
	}
	m, ok := rec.FeedText("m")
	if !ok || m.Alias != ":sum" || m.Backspaces != 4 {
		t.Fatalf("expected longest immediate match :sum (bs=4), got %+v ok=%t", m, ok)
	}

	// Tab confirmation cycle: :stst + Tab (down/repeat/up all absorbed).
	if _, ok := rec.FeedText(":stst"); ok {
		t.Fatal("tab trigger must not fire immediately")
	}
	down := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseDown, false)
	if !down.Absorb || down.Match == nil || down.Match.Alias != ":stst" || down.Match.Backspaces != 5 {
		t.Fatalf("expected Tab down match, got %+v", down)
	}
	if rep := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseRepeat, false); !rep.Absorb || rep.Match != nil {
		t.Fatalf("expected Tab repeat absorbed without re-firing: %+v", rep)
	}
	if up := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseUp, false); !up.Absorb || up.Match != nil {
		t.Fatalf("expected Tab up absorbed without re-firing: %+v", up)
	}

	// Prefix still works for longer immediate trigger :stst_v when Tab is NOT pressed.
	mLong, ok := rec.FeedText(":stst_v")
	if !ok || mLong.Alias != ":stst_v" {
		t.Fatalf("expected :stst_v immediate match, got %+v ok=%t", mLong, ok)
	}

	// Space & Enter confirmations.
	_, _ = rec.FeedText(":sp")
	sp := rec.OnConfirmKey(insertproto.ConfirmSpace, insertproto.PhaseDown, false)
	if !sp.Absorb || sp.Match == nil || sp.Match.Alias != ":sp" {
		t.Fatalf("expected Space match, got %+v", sp)
	}
	_ = rec.OnConfirmKey(insertproto.ConfirmSpace, insertproto.PhaseUp, false)

	_, _ = rec.FeedText(":en")
	en := rec.OnConfirmKey(insertproto.ConfirmEnter, insertproto.PhaseDown, false)
	if !en.Absorb || en.Match == nil || en.Match.Alias != ":en" {
		t.Fatalf("expected Enter match, got %+v", en)
	}
	_ = rec.OnConfirmKey(insertproto.ConfirmEnter, insertproto.PhaseUp, false)

	// Manual & disabled excluded.
	if _, ok := rec.FeedText(":man"); ok {
		t.Fatal("manual template must not trigger from typing")
	}
	if _, ok := rec.FeedText(":off"); ok {
		t.Fatal("disabled template must not trigger")
	}

	// Backspace, foreign synthetic input, pause, and busy executor.
	rec.Reset()
	_, _ = rec.FeedText(":stst")
	rec.OnBackspace()
	if rec.BufferLen() != 4 {
		t.Fatalf("expected buffer len 4 after backspace, got %d", rec.BufferLen())
	}
	rec.OnForeignSyntheticInput()
	if rec.BufferLen() != 0 {
		t.Fatalf("foreign synthetic input must reset buffer, got %d", rec.BufferLen())
	}

	_, _ = rec.FeedText(":stst")
	busy := rec.OnConfirmKey(insertproto.ConfirmTab, insertproto.PhaseDown, true)
	if busy.Match != nil || busy.Absorb {
		t.Fatalf("busy executor must reject without absorbing/queuing: %+v", busy)
	}
	if rec.BufferLen() != 0 {
		t.Fatalf("buffer should reset on non-absorbed confirm key")
	}

	rec.SetPaused(true)
	if _, ok := rec.FeedText(":sum"); ok {
		t.Fatal("paused recognizer must not auto-trigger")
	}
}
