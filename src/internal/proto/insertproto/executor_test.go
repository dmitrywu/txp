package insertproto

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeContext struct {
	mu      sync.Mutex
	cur     TargetContext
	mods    HeldModifiers
	ctxErr  error
	modsErr error
}

type verifyHookClipboard struct {
	ClipboardPort
	afterVerify func()
}

func (c verifyHookClipboard) VerifyOwnPublish(seq uint32) (bool, bool, error) {
	ok, superseded, err := c.ClipboardPort.VerifyOwnPublish(seq)
	c.afterVerify()
	return ok, superseded, err
}

type dispatchHookInput struct {
	InputPort
	afterDispatch func()
}

func (i dispatchHookInput) DispatchPaste(backspaces int) (int, int, bool, error) {
	sent, planned, ctrl, err := i.InputPort.DispatchPaste(backspaces)
	i.afterDispatch()
	return sent, planned, ctrl, err
}

func TestInsertRevalidatesAfterClipboardVerificationWait(t *testing.T) {
	for _, change := range []string{"focus", "modifier", "cancel"} {
		t.Run(change, func(t *testing.T) {
			ctx := &fakeContext{cur: defaultTarget()}
			clip, inp := newFakeClipboard("original"), &fakeInput{}
			appCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wrapped := verifyHookClipboard{ClipboardPort: clip, afterVerify: func() {
				ctx.mu.Lock()
				defer ctx.mu.Unlock()
				switch change {
				case "focus":
					ctx.cur.FocusControlID++
				case "modifier":
					ctx.mods.Ctrl = true
				case "cancel":
					cancel()
				}
			}}
			exec := NewExecutor(ctx, wrapped, inp, 0)
			rep := exec.ExecuteInsert(appCtx, InsertRequest{RenderedText: "replacement", Backspaces: 4, Target: defaultTarget()})
			if rep.Input != InputNotDispatched || inp.dispatchCalls != 0 || rep.Clipboard != ClipboardRestored {
				t.Fatalf("change during clipboard verification reached input or lost cleanup: %+v", rep)
			}
		})
	}
}

func TestInsertDoesNotSendPostActionWithNewHeldModifiers(t *testing.T) {
	ctx := &fakeContext{cur: defaultTarget()}
	clip, inp := newFakeClipboard("original"), &fakeInput{}
	wrapped := dispatchHookInput{InputPort: inp, afterDispatch: func() {
		ctx.mu.Lock()
		ctx.mods.Shift = true
		ctx.mu.Unlock()
	}}
	exec := NewExecutor(ctx, clip, wrapped, 0)
	rep := exec.ExecuteInsert(context.Background(), InsertRequest{RenderedText: "replacement", Target: defaultTarget(), AllowEnter: true})
	if rep.Input != InputDispatched || rep.PostAction != PostActionSkipped || inp.enterCalls != 0 || rep.Clipboard != ClipboardRestored {
		t.Fatalf("new physical modifier was combined with synthetic Enter: %+v", rep)
	}
}

type admissionClipboard struct {
	ClipboardPort
	shutdownReturned *atomic.Bool
	late             *atomic.Int64
}

func (c admissionClipboard) CopyPermanent(ctx context.Context, text string) CopyReport {
	runtime.Gosched()
	if c.shutdownReturned.Load() {
		c.late.Add(1)
	}
	return c.ClipboardPort.CopyPermanent(ctx, text)
}

func TestShutdownConcurrentAdmissionCannotStartAfterReturn(t *testing.T) {
	for iteration := 0; iteration < 80; iteration++ {
		var returned atomic.Bool
		var late atomic.Int64
		clip := admissionClipboard{ClipboardPort: newFakeClipboard("original"), shutdownReturned: &returned, late: &late}
		exec := NewExecutor(&fakeContext{cur: defaultTarget()}, clip, &fakeInput{}, 0)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 24; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; exec.ExecuteCopy(context.Background(), "copy", false) }()
		}
		close(start)
		if err := exec.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		returned.Store(true)
		wg.Wait()
		if late.Load() != 0 {
			t.Fatal("clipboard mutation started after Shutdown returned")
		}
		if got := exec.ExecuteCopy(context.Background(), "late", false); got.Outcome != CopyNotCopied || got.Reason != "shutting_down" {
			t.Fatalf("shutdown accepted a late request: %+v", got)
		}
	}
}

func (f *fakeContext) CurrentContext() (TargetContext, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cur, f.ctxErr
}

func (f *fakeContext) HeldModifiers() (HeldModifiers, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mods, f.modsErr
}

type fakeClipboard struct {
	mu           sync.Mutex
	seq          uint32
	empty        bool
	entries      []ClipboardEntry
	privacy      PrivacyFlags
	unsupported  bool
	incomplete   bool
	snapshotHook func(ctx context.Context) error

	failAfterEmptyText    bool
	failAfterEmptyPrivacy bool
	failBeforeEmpty       bool
	failRestore           bool
	competingBeforePub    bool
	competingBeforeDisp   bool
	competingBeforeRest   bool

	emptyCalls   int
	restoreCalls int
	copyCalls    int
	lastTempText string
	lastPubFlags PrivacyFlags
}

func newFakeClipboard(text string, entries ...ClipboardEntry) *fakeClipboard {
	fc := &fakeClipboard{seq: 1}
	if text == "" && len(entries) == 0 {
		fc.empty = true
		return fc
	}
	if text != "" {
		fc.entries = append(fc.entries, ClipboardEntry{
			FormatID: 13, FormatName: "CF_UNICODETEXT", Kind: FormatPlainText, Data: []byte(text),
		})
	}
	fc.entries = append(fc.entries, entries...)
	return fc
}

func (c *fakeClipboard) CaptureSnapshot(ctx context.Context, maxBytes int) (ClipboardSnapshot, error) {
	if c.snapshotHook != nil {
		if err := c.snapshotHook(ctx); err != nil {
			return ClipboardSnapshot{}, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.incomplete {
		return ClipboardSnapshot{}, ErrSnapshotIncomplete
	}
	if c.unsupported {
		return ClipboardSnapshot{}, ErrUnsupportedClipboardFormat
	}
	var total int
	var snap ClipboardSnapshot
	snap.Seq = c.seq
	snap.Empty = c.empty
	snap.Privacy = c.privacy
	for _, e := range c.entries {
		if e.Kind == FormatUnknown || e.Kind == FormatImageGDI {
			return ClipboardSnapshot{}, ErrUnsupportedClipboardFormat
		}
		total += len(e.Data)
		if total > maxBytes {
			return ClipboardSnapshot{}, ErrSnapshotTooLarge
		}
		if e.Kind == FormatPlainText {
			snap.HasText = true
			snap.Text = string(e.Data)
		}
		cp := e
		cp.Data = append([]byte(nil), e.Data...)
		snap.Entries = append(snap.Entries, cp)
	}
	return snap, nil
}

func (c *fakeClipboard) ReadTextForVariable(ctx context.Context) (string, bool, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.entries {
		if e.Kind == FormatPlainText {
			return string(e.Data), true, false, nil
		}
	}
	return "", false, c.empty, nil
}

func (c *fakeClipboard) PublishTemporary(_ context.Context, expectedSeq uint32, text string) (uint32, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failBeforeEmpty {
		return 0, false, ErrClipboardOpenFailed
	}
	if c.competingBeforePub {
		c.seq++
		c.entries = []ClipboardEntry{{FormatID: 13, Kind: FormatPlainText, Data: []byte("other-copy")}}
		c.empty = false
	}
	if c.seq != expectedSeq {
		return 0, false, ErrClipboardCompetingChange
	}
	c.emptyCalls++
	c.seq++
	c.entries = nil
	c.empty = true
	dirtySeq := c.seq

	if c.failAfterEmptyText {
		return dirtySeq, true, errors.New("set_unicode_text_failed")
	}
	c.seq++
	c.entries = []ClipboardEntry{{FormatID: 13, FormatName: "CF_UNICODETEXT", Kind: FormatPlainText, Data: []byte(text)}}
	c.empty = false
	c.lastTempText = text
	if c.failAfterEmptyPrivacy {
		return c.seq, true, errors.New("set_privacy_marker_failed")
	}
	c.lastPubFlags = PrivacyFlags{ExcludeFromMonitor: true, HasHistoryFlag: true, HistoryValue: 0, HasCloudFlag: true, CloudValue: 0}
	return c.seq, true, nil
}

func (c *fakeClipboard) VerifyOwnPublish(expectedSeq uint32) (bool, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.competingBeforeDisp {
		c.seq++
		c.entries = []ClipboardEntry{{FormatID: 13, Kind: FormatPlainText, Data: []byte("user-new-copy")}}
		c.empty = false
	}
	if c.seq != expectedSeq {
		return false, true, nil
	}
	return true, false, nil
}

func (c *fakeClipboard) RestoreSnapshot(_ context.Context, expectedSeq uint32, snap ClipboardSnapshot) ClipboardOutcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restoreCalls++
	if c.competingBeforeRest {
		c.seq++
		c.entries = []ClipboardEntry{{FormatID: 13, Kind: FormatPlainText, Data: []byte("user-during-paste")}}
		c.empty = false
	}
	if c.seq != expectedSeq {
		return ClipboardSuperseded
	}
	if c.failRestore {
		return ClipboardRestoreFailed
	}
	c.seq++
	c.empty = snap.Empty
	c.privacy = snap.Privacy
	c.entries = nil
	for _, e := range snap.Entries {
		cp := e
		cp.Data = append([]byte(nil), e.Data...)
		c.entries = append(c.entries, cp)
	}
	return ClipboardRestored
}

func (c *fakeClipboard) CopyPermanent(_ context.Context, text string) CopyReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.copyCalls++
	if c.failBeforeEmpty {
		return CopyReport{Outcome: CopyNotCopied, Reason: "open_clipboard_failed"}
	}
	c.emptyCalls++
	c.seq++
	if c.failAfterEmptyText || c.failAfterEmptyPrivacy {
		c.entries = nil
		c.empty = true
		return CopyReport{Outcome: CopyPartialOrUncertain, Reason: "partial_publish"}
	}
	c.entries = []ClipboardEntry{{FormatID: 13, Kind: FormatPlainText, Data: []byte(text)}}
	c.empty = false
	return CopyReport{Outcome: CopySucceeded, Reason: "copied"}
}

type fakeInput struct {
	mu             sync.Mutex
	planned        int
	sent           int
	ctrlDownSent   bool
	dispatchErr    error
	cleanupOutcome InputCleanupOutcome
	enterSent      bool
	enterErr       error
	dispatchCalls  int
	cleanupCalls   int
	enterCalls     int
	lastBackspaces int
}

func (i *fakeInput) DispatchPaste(backspaces int) (int, int, bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.dispatchCalls++
	i.lastBackspaces = backspaces
	planned := i.planned
	if planned == 0 {
		planned = backspaces*2 + 4
	}
	sent := i.sent
	if sent == 0 && i.dispatchErr == nil {
		sent = planned
	}
	return sent, planned, i.ctrlDownSent, i.dispatchErr
}

func (i *fakeInput) CleanupCtrlUp() InputCleanupOutcome {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.cleanupCalls++
	if i.cleanupOutcome == "" {
		return InputCleanupReleased
	}
	return i.cleanupOutcome
}

func (i *fakeInput) SendEnter() (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.enterCalls++
	if i.enterErr != nil {
		return false, i.enterErr
	}
	return i.enterSent, nil
}

func (i *fakeInput) MoveCursorLeft(steps int) (bool, error) {
	return true, nil
}

func defaultTarget() TargetContext {
	return TargetContext{WindowID: 100, ProcessID: 10, ThreadID: 20, FocusControlID: 101, InputGen: 1, NavGen: 1}
}

func TestActivationLifecycle_ConfirmKeyAndImmediate(t *testing.T) {
	var tracker ActivationTracker
	for _, key := range []ConfirmKey{ConfirmSpace, ConfirmTab, ConfirmEnter} {
		down := tracker.HandleConfirmKey(key, PhaseDown, true, false)
		if !down.Absorb || !down.TriggerFired || down.Replay {
			t.Fatalf("%s down unexpected: %+v", key, down)
		}
		rep := tracker.HandleConfirmKey(key, PhaseRepeat, false, false)
		if !rep.Absorb || rep.TriggerFired || rep.Replay {
			t.Fatalf("%s repeat unexpected: %+v", key, rep)
		}
		up := tracker.HandleConfirmKey(key, PhaseUp, false, false)
		if !up.Absorb || up.TriggerFired || up.Replay || tracker.IsAbsorbing() {
			t.Fatalf("%s up unexpected: %+v", key, up)
		}
	}

	// Busy executor does not absorb/queue/replay confirmation key.
	busyRes := tracker.HandleConfirmKey(ConfirmTab, PhaseDown, true, true)
	if busyRes.TriggerFired || busyRes.Replay {
		t.Fatalf("busy confirm key should not trigger or queue replay: %+v", busyRes)
	}
}

func TestInsert_ContextChangesAndTwoFields(t *testing.T) {
	base := defaultTarget()
	cases := []struct {
		name   string
		mutate func(*TargetContext)
	}{
		{"continued_typing", func(tc *TargetContext) { tc.InputGen++ }},
		{"navigation", func(tc *TargetContext) { tc.NavGen++ }},
		{"focus_window_change", func(tc *TargetContext) { tc.WindowID = 999 }},
		{"two_fields_same_window", func(tc *TargetContext) { tc.FocusControlID = 102 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &fakeContext{cur: base}
			tc.mutate(&ctx.cur)
			clip := newFakeClipboard("orig")
			inp := &fakeInput{}
			exec := NewExecutor(ctx, clip, inp, 0)

			rep := exec.ExecuteInsert(context.Background(), InsertRequest{
				TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base,
			})
			if rep.Input != InputNotDispatched || rep.Clipboard != ClipboardUnchanged || inp.dispatchCalls != 0 || clip.emptyCalls != 0 {
				t.Fatalf("expected clean cancel before publish, got %+v (dispatch=%d empty=%d)", rep, inp.dispatchCalls, clip.emptyCalls)
			}
		})
	}
}

func TestInsert_AdmissionBusyModifiersAndCancel(t *testing.T) {
	base := defaultTarget()
	ctx := &fakeContext{cur: base}
	gate := make(chan struct{})
	clip := newFakeClipboard("orig")
	clip.snapshotHook = func(context.Context) error {
		<-gate
		return nil
	}
	inp := &fakeInput{}
	exec := NewExecutor(ctx, clip, inp, 0)

	done := make(chan InsertReport, 1)
	go func() {
		done <- exec.ExecuteInsert(context.Background(), InsertRequest{
			TemplateID: "t1", Backspaces: 2, RenderedText: "first", Target: base,
		})
	}()
	// Wait until first request is inside snapshot.
	for !exec.IsBusy() {
		time.Sleep(time.Millisecond)
	}
	second := exec.ExecuteInsert(context.Background(), InsertRequest{
		TemplateID: "t2", Backspaces: 2, RenderedText: "queued?", Target: base,
	})
	if !second.BusyRejected || second.Input != InputNotDispatched {
		t.Fatalf("expected busy rejection without queuing, got %+v", second)
	}
	close(gate)
	first := <-done
	if first.Input != InputDispatched || first.Clipboard != ClipboardRestored {
		t.Fatalf("first insert failed: %+v", first)
	}

	// Held modifiers rejected without releasing user modifiers.
	ctxMods := &fakeContext{cur: base, mods: HeldModifiers{Shift: true}}
	execMods := NewExecutor(ctxMods, newFakeClipboard("orig"), &fakeInput{}, 0)
	modRep := execMods.ExecuteInsert(context.Background(), InsertRequest{
		TemplateID: "t1", Backspaces: 2, RenderedText: "hello", Target: base, ModifierWait: 10 * time.Millisecond,
	})
	if modRep.Input != InputNotDispatched || modRep.Clipboard != ClipboardUnchanged || modRep.InputCleanup != InputCleanupNotNeeded {
		t.Fatalf("held modifiers should reject cleanly without modifier key-up, got %+v", modRep)
	}
}

func TestInsert_PartialDispatchAfterCtrlDown(t *testing.T) {
	base := defaultTarget()
	for _, cleanupResult := range []InputCleanupOutcome{InputCleanupReleased, InputCleanupUncertain} {
		t.Run(string(cleanupResult), func(t *testing.T) {
			ctx := &fakeContext{cur: base}
			clip := newFakeClipboard("orig")
			inp := &fakeInput{
				planned:        12,
				sent:           9, // e.g., 8 backspace events + Ctrl-down accepted, V failed
				ctrlDownSent:   true,
				dispatchErr:    errors.New("sendinput_blocked"),
				cleanupOutcome: cleanupResult,
			}
			exec := NewExecutor(ctx, clip, inp, 0)
			rep := exec.ExecuteInsert(context.Background(), InsertRequest{
				TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base, AllowEnter: true,
			})
			if rep.Input != InputPartialOrUncertain || rep.InputCleanup != cleanupResult {
				t.Fatalf("unexpected partial dispatch report: %+v", rep)
			}
			if rep.PostAction != PostActionSkipped || inp.enterCalls != 0 {
				t.Fatalf("Auto Enter must be forbidden after partial dispatch: %+v", rep)
			}
			if rep.Clipboard != ClipboardRestored || inp.cleanupCalls != 1 {
				t.Fatalf("expected clipboard restore and single bounded ctrl-up cleanup, got %+v", rep)
			}
		})
	}
}

func TestInsert_CompetingCopies(t *testing.T) {
	base := defaultTarget()

	t.Run("before_first_publish", func(t *testing.T) {
		clip := newFakeClipboard("orig")
		clip.competingBeforePub = true
		inp := &fakeInput{}
		exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{
			TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base,
		})
		if rep.Input != InputNotDispatched || rep.Clipboard != ClipboardUnchanged || clip.emptyCalls != 0 || inp.dispatchCalls != 0 {
			t.Fatalf("competing copy before publish must abort before EmptyClipboard and Backspace: %+v", rep)
		}
	})

	t.Run("between_publish_and_dispatch", func(t *testing.T) {
		clip := newFakeClipboard("orig")
		clip.competingBeforeDisp = true
		inp := &fakeInput{}
		exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{
			TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base,
		})
		if rep.Input != InputNotDispatched || rep.Clipboard != ClipboardSuperseded || inp.dispatchCalls != 0 {
			t.Fatalf("competing copy before dispatch must cancel before Backspace and keep user copy: %+v", rep)
		}
		if string(clip.entries[0].Data) != "user-new-copy" {
			t.Fatalf("user's new copy was overwritten: %q", string(clip.entries[0].Data))
		}
	})

	t.Run("before_restore", func(t *testing.T) {
		clip := newFakeClipboard("orig")
		clip.competingBeforeRest = true
		inp := &fakeInput{}
		exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{
			TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base,
		})
		if rep.Input != InputDispatched || rep.Clipboard != ClipboardSuperseded {
			t.Fatalf("competing copy before restore must report superseded: %+v", rep)
		}
		if string(clip.entries[0].Data) != "user-during-paste" {
			t.Fatalf("user's new copy was overwritten by restore: %q", string(clip.entries[0].Data))
		}
	})
}

func TestInsert_IncompletePublishAfterEmptyClipboard(t *testing.T) {
	base := defaultTarget()
	for _, tc := range []struct {
		name        string
		failText    bool
		failPrivacy bool
	}{
		{"fail_text_after_empty", true, false},
		{"fail_privacy_after_text", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clip := newFakeClipboard("orig")
			clip.failAfterEmptyText = tc.failText
			clip.failAfterEmptyPrivacy = tc.failPrivacy
			inp := &fakeInput{}
			exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)

			rep := exec.ExecuteInsert(context.Background(), InsertRequest{
				TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base,
			})
			if rep.Input != InputNotDispatched || inp.dispatchCalls != 0 {
				t.Fatalf("incomplete publish must forbid Dispatch: %+v", rep)
			}
			if rep.Clipboard != ClipboardRestored || clip.restoreCalls != 1 {
				t.Fatalf("incomplete publish after EmptyClipboard must still trigger Cleanup restore: %+v", rep)
			}
		})
	}
}

func TestInsert_LateReadAndShutdownCleanup(t *testing.T) {
	base := defaultTarget()

	t.Run("late_read_cancelled_no_late_paste", func(t *testing.T) {
		appCtx, cancel := context.WithCancel(context.Background())
		readDone := make(chan struct{})
		clip := newFakeClipboard("orig")
		clip.snapshotHook = func(context.Context) error {
			<-readDone
			return nil
		}
		inp := &fakeInput{}
		exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)

		resCh := make(chan InsertReport, 1)
		go func() {
			resCh <- exec.ExecuteInsert(appCtx, InsertRequest{
				TemplateID: "t1", Backspaces: 4, RenderedText: "hello", Target: base,
			})
		}()
		for !exec.IsBusy() {
			time.Sleep(time.Millisecond)
		}
		cancel()
		// Even after logical cancel, second caller cannot spawn a parallel executor.
		second := exec.ExecuteInsert(context.Background(), InsertRequest{
			TemplateID: "t2", Backspaces: 4, RenderedText: "hello2", Target: base,
		})
		if !second.BusyRejected {
			t.Fatalf("expected busy rejection while native read is still blocked")
		}
		close(readDone)
		rep := <-resCh
		if rep.Input != InputNotDispatched || inp.dispatchCalls != 0 || clip.emptyCalls != 0 {
			t.Fatalf("late return after logical cancel must not publish or paste: %+v", rep)
		}
	})

	t.Run("shutdown_waits_for_bounded_cleanup", func(t *testing.T) {
		appCtx, cancel := context.WithCancel(context.Background())
		clip := newFakeClipboard("orig")
		inp := &fakeInput{}
		exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)

		started := make(chan struct{})
		go func() {
			close(started)
			_ = exec.ExecuteInsert(appCtx, InsertRequest{
				TemplateID: "t1", Backspaces: 2, RenderedText: "hello", Target: base, RestoreDelay: 30 * time.Millisecond,
			})
		}()
		<-started
		for {
			clip.mu.Lock()
			published := clip.emptyCalls > 0
			clip.mu.Unlock()
			if published {
				break
			}
			time.Sleep(time.Millisecond)
		}
		cancel() // Global app cancel must not abort bounded clipboard restore!
		shutCtx, shutCancel := context.WithTimeout(context.Background(), time.Second)
		defer shutCancel()
		if err := exec.Shutdown(shutCtx); err != nil {
			t.Fatalf("Shutdown failed: %v", err)
		}
		if clip.restoreCalls != 1 {
			t.Fatalf("expected bounded cleanup restore to finish before Shutdown returned, restoreCalls=%d", clip.restoreCalls)
		}
	})
}

func TestCopy_SeparateFromInsert(t *testing.T) {
	// Copy works with zero TargetContext and performs zero keyboard actions.
	clip := newFakeClipboard("copied-source")
	inp := &fakeInput{}
	exec := NewExecutor(&fakeContext{}, clip, inp, 0)

	okRep := exec.ExecuteCopy(context.Background(), "A: {{clipboard}}", true)
	if okRep.Outcome != CopySucceeded || inp.dispatchCalls != 0 || inp.enterCalls != 0 {
		t.Fatalf("unexpected CopySucceeded result: %+v", okRep)
	}
	if string(clip.entries[0].Data) != "A: copied-source" {
		t.Fatalf("clipboard var not substituted in Copy: %q", string(clip.entries[0].Data))
	}

	clip.failBeforeEmpty = true
	notCopied := exec.ExecuteCopy(context.Background(), "plain", false)
	if notCopied.Outcome != CopyNotCopied {
		t.Fatalf("expected CopyNotCopied, got %+v", notCopied)
	}

	clip.failBeforeEmpty = false
	clip.failAfterEmptyText = true
	partial := exec.ExecuteCopy(context.Background(), "plain", false)
	if partial.Outcome != CopyPartialOrUncertain {
		t.Fatalf("expected CopyPartialOrUncertain, got %+v", partial)
	}
}

func TestClipboardFormatMatrix(t *testing.T) {
	base := defaultTarget()

	t.Run("plain_text_preserved", func(t *testing.T) {
		clip := newFakeClipboard("привет мир")
		exec := NewExecutor(&fakeContext{cur: base}, clip, &fakeInput{}, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{TemplateID: "t", Backspaces: 1, RenderedText: "X", Target: base})
		if rep.Clipboard != ClipboardRestored || string(clip.entries[0].Data) != "привет мир" {
			t.Fatalf("plain text not restored: %+v", rep)
		}
	})

	t.Run("multiple_text_representations_preserved", func(t *testing.T) {
		clip := newFakeClipboard("plain",
			ClipboardEntry{FormatID: 49300, FormatName: "HTML Format", Kind: FormatTextVariant, Data: []byte("<b>plain</b>")},
			ClipboardEntry{FormatID: 49301, FormatName: "Rich Text Format", Kind: FormatTextVariant, Data: []byte(`{\rtf1 plain}`)},
		)
		exec := NewExecutor(&fakeContext{cur: base}, clip, &fakeInput{}, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{TemplateID: "t", Backspaces: 1, RenderedText: "X", Target: base})
		if rep.Clipboard != ClipboardRestored || len(clip.entries) != 3 {
			t.Fatalf("multiple text representations lost: %+v entries=%d", rep, len(clip.entries))
		}
	})

	t.Run("image_dib_preserved", func(t *testing.T) {
		clip := newFakeClipboard("", ClipboardEntry{FormatID: 8, FormatName: "CF_DIB", Kind: FormatImageDIB, Data: []byte{1, 2, 3, 4}})
		exec := NewExecutor(&fakeContext{cur: base}, clip, &fakeInput{}, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{TemplateID: "t", Backspaces: 1, RenderedText: "X", Target: base})
		if rep.Clipboard != ClipboardRestored || len(clip.entries) != 1 || clip.entries[0].Kind != FormatImageDIB {
			t.Fatalf("DIB image not preserved: %+v", rep)
		}
	})

	t.Run("file_list_preserved", func(t *testing.T) {
		clip := newFakeClipboard("", ClipboardEntry{FormatID: 15, FormatName: "CF_HDROP", Kind: FormatFileList, Data: []byte("C:\\test.txt\x00\x00")})
		exec := NewExecutor(&fakeContext{cur: base}, clip, &fakeInput{}, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{TemplateID: "t", Backspaces: 1, RenderedText: "X", Target: base})
		if rep.Clipboard != ClipboardRestored || len(clip.entries) != 1 || clip.entries[0].Kind != FormatFileList {
			t.Fatalf("file list not preserved: %+v", rep)
		}
	})

	t.Run("unknown_format_refused_before_empty", func(t *testing.T) {
		clip := newFakeClipboard("text", ClipboardEntry{FormatID: 50000, FormatName: "CustomOpaque", Kind: FormatUnknown, Data: []byte{9, 9}})
		inp := &fakeInput{}
		exec := NewExecutor(&fakeContext{cur: base}, clip, inp, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{TemplateID: "t", Backspaces: 1, RenderedText: "X", Target: base})
		if rep.Input != InputNotDispatched || rep.Clipboard != ClipboardUnchanged || clip.emptyCalls != 0 || inp.dispatchCalls != 0 {
			t.Fatalf("unknown format must fail before EmptyClipboard: %+v", rep)
		}
	})

	t.Run("privacy_markers_preserved_and_temp_published_private", func(t *testing.T) {
		clip := newFakeClipboard("secret")
		clip.privacy = PrivacyFlags{ExcludeFromMonitor: true, HasHistoryFlag: true, HistoryValue: 0, HasCloudFlag: true, CloudValue: 0}
		exec := NewExecutor(&fakeContext{cur: base}, clip, &fakeInput{}, 0)
		rep := exec.ExecuteInsert(context.Background(), InsertRequest{TemplateID: "t", Backspaces: 1, RenderedText: "temp", Target: base})
		if rep.Clipboard != ClipboardRestored {
			t.Fatalf("expected restore, got %+v", rep)
		}
		if !clip.lastPubFlags.ExcludeFromMonitor || !clip.lastPubFlags.HasHistoryFlag || clip.lastPubFlags.HistoryValue != 0 || !clip.lastPubFlags.HasCloudFlag || clip.lastPubFlags.CloudValue != 0 {
			t.Fatalf("temp publish missing privacy flags: %+v", clip.lastPubFlags)
		}
		if !clip.privacy.ExcludeFromMonitor || !clip.privacy.HasHistoryFlag || clip.privacy.HistoryValue != 0 || !clip.privacy.HasCloudFlag || clip.privacy.CloudValue != 0 {
			t.Fatalf("restored clipboard lost original privacy flags: %+v", clip.privacy)
		}
	})
}
