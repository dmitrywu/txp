package insertproto

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const DefaultMaxSnapshotBytes = 16 << 20

var (
	ErrUnsupportedClipboardFormat = errors.New("unsupported clipboard format")
	ErrSnapshotIncomplete         = errors.New("incomplete clipboard snapshot")
	ErrSnapshotTooLarge           = errors.New("clipboard snapshot exceeds size limit")
	ErrClipboardOpenFailed        = errors.New("failed to open clipboard")
	ErrClipboardCompetingChange   = errors.New("clipboard modified by another process")
)

// ContextProvider abstracts target window focus, input generation, and held modifiers.
type ContextProvider interface {
	CurrentContext() (TargetContext, error)
	HeldModifiers() (HeldModifiers, error)
}

// ClipboardPort abstracts consistent snapshot, temporary publish, verification, and restore.
type ClipboardPort interface {
	CaptureSnapshot(ctx context.Context, maxBytes int) (ClipboardSnapshot, error)
	ReadTextForVariable(ctx context.Context) (text string, hasText bool, empty bool, err error)
	PublishTemporary(ctx context.Context, expectedSeq uint32, text string) (publishedSeq uint32, dirty bool, err error)
	VerifyOwnPublish(expectedSeq uint32) (ok bool, superseded bool, err error)
	RestoreSnapshot(ctx context.Context, expectedSeq uint32, snap ClipboardSnapshot) ClipboardOutcome
	CopyPermanent(ctx context.Context, text string) CopyReport
}

// InputPort abstracts SendInput paste dispatch, bounded Ctrl-up cleanup, and Enter dispatch.
type InputPort interface {
	DispatchPaste(backspaces int) (sent int, planned int, ctrlDownSent bool, err error)
	CleanupCtrlUp() InputCleanupOutcome
	SendEnter() (bool, error)
	MoveCursorLeft(steps int) (bool, error)
}

// Executor serializes Insert and Copy operations with single-flight semantics (no queuing).
type Executor struct {
	ctxProvider ContextProvider
	clipboard   ClipboardPort
	input       InputPort
	maxBytes    int

	admission    sync.Mutex // serializes admission with Shutdown before WaitGroup.Add
	busy         atomic.Bool
	shuttingDown atomic.Bool
	wg           sync.WaitGroup
}

// NewExecutor constructs an Executor with the given narrow platform ports.
func NewExecutor(ctxProvider ContextProvider, clipboard ClipboardPort, input InputPort, maxBytes int) *Executor {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxSnapshotBytes
	}
	return &Executor{
		ctxProvider: ctxProvider,
		clipboard:   clipboard,
		input:       input,
		maxBytes:    maxBytes,
	}
}

// IsBusy reports whether the single executor is currently running an operation.
func (e *Executor) IsBusy() bool {
	return e.busy.Load()
}

// Shutdown stops admitting new requests and waits for any active operation and its bounded cleanup.
func (e *Executor) Shutdown(ctx context.Context) error {
	e.admission.Lock()
	e.shuttingDown.Store(true)
	e.admission.Unlock()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ExecuteInsert runs the staged rc2 insertion protocol without queuing concurrent calls.
func (e *Executor) ExecuteInsert(appCtx context.Context, req InsertRequest) (report InsertReport) {
	reason := e.beginOperation()
	if reason == "shutting_down" {
		return InsertReport{
			Input:        InputNotDispatched,
			Clipboard:    ClipboardUnchanged,
			InputCleanup: InputCleanupNotNeeded,
			PostAction:   PostActionNotRequested,
			Reason:       "shutting_down",
		}
	}
	if reason == "executor_busy" {
		return InsertReport{
			Input:        InputNotDispatched,
			Clipboard:    ClipboardUnchanged,
			InputCleanup: InputCleanupNotNeeded,
			PostAction:   PostActionNotRequested,
			Reason:       "executor_busy",
			BusyRejected: true,
		}
	}

	defer e.endOperation()

	report = InsertReport{
		Input:        InputNotDispatched,
		Clipboard:    ClipboardUnchanged,
		InputCleanup: InputCleanupNotNeeded,
		PostAction:   PostActionNotRequested,
	}
	if req.AllowEnter {
		report.PostAction = PostActionSkipped
	}

	if err := e.validateContext(appCtx, req.Target); err != nil {
		report.Reason = err.Error()
		return report
	}

	// Stage: Clipboard snapshot (before any clipboard modification).
	snap, err := e.clipboard.CaptureSnapshot(appCtx, e.maxBytes)
	if err != nil {
		report.Reason = "snapshot_failed: " + err.Error()
		return report
	}
	// Late return after logical cancellation must never continue to publish/paste.
	if appCtx.Err() != nil {
		report.Reason = "cancelled_during_snapshot"
		return report
	}

	// Stage: Render plan using the same snapshot for {{clipboard}}.
	text := req.RenderedText
	if req.UseClipboardVar {
		if !snap.HasText && !snap.Empty {
			report.Reason = "clipboard_var_no_text"
			return report
		}
		if req.RenderWithClipboard != nil {
			var renderErr error
			var cSteps int
			var cSup bool
			text, cSteps, cSup, renderErr = req.RenderWithClipboard(snap.Text)
			if renderErr != nil {
				report.Reason = "render_failed: " + renderErr.Error()
				return report
			}
			req.CursorTailSteps = cSteps
			req.CursorSupported = cSup
		} else {
			text = strings.ReplaceAll(text, "{{clipboard}}", snap.Text)
		}
	}
	if text == "" {
		report.Reason = "empty_rendered_text"
		return report
	}

	// Stage: Revalidate context and held modifiers before touching clipboard.
	if err := e.waitModifiersAndValidate(appCtx, req); err != nil {
		report.Reason = err.Error()
		return report
	}

	// Bounded cleanup context survives global app cancellation once side effects start.
	cleanupTimeout := req.CleanupTimeout
	if cleanupTimeout <= 0 {
		cleanupTimeout = 2 * time.Second
	}
	cleanupBase := context.WithoutCancel(appCtx)

	// Stage: Clipboard publish (first boundary of impact).
	publishedSeq, dirty, err := e.clipboard.PublishTemporary(appCtx, snap.Seq, text)
	if dirty {
		defer func() {
			cCtx, cancel := context.WithTimeout(cleanupBase, cleanupTimeout)
			defer cancel()
			report.Clipboard = e.clipboard.RestoreSnapshot(cCtx, publishedSeq, snap)
		}()
	}
	if err != nil {
		if errors.Is(err, ErrClipboardCompetingChange) && !dirty {
			report.Reason = "competing_copy_before_publish"
		} else {
			report.Reason = "publish_failed: " + err.Error()
		}
		return report
	}

	// Stage: Final verification immediately before first editing SendInput.
	if err := e.validateContext(appCtx, req.Target); err != nil {
		report.Reason = err.Error()
		return report
	}
	mods, err := e.ctxProvider.HeldModifiers()
	if err != nil || mods.Any() {
		report.Reason = "held_modifiers_before_dispatch"
		return report
	}
	ok, superseded, err := e.clipboard.VerifyOwnPublish(publishedSeq)
	if err != nil || !ok {
		if superseded {
			report.Reason = "superseded_before_dispatch"
		} else {
			report.Reason = "verify_publish_failed"
		}
		return report
	}

	if err := e.validateContext(appCtx, req.Target); err != nil {
		report.Reason = err.Error()
		return report
	}
	mods, err = e.ctxProvider.HeldModifiers()
	if err != nil || mods.Any() {
		report.Reason = "held_modifiers_before_dispatch"
		return report
	}

	// Stage: Dispatch (second boundary of impact: editing target input).
	sent, planned, ctrlDownSent, err := e.input.DispatchPaste(req.Backspaces)
	report.EventsPlanned = planned
	report.EventsAccepted = sent
	if sent == 0 {
		report.Input = InputNotDispatched
		if err != nil {
			report.Reason = "dispatch_failed: " + err.Error()
		} else {
			report.Reason = "dispatch_accepted_zero"
		}
		return report
	}
	if sent < planned || err != nil {
		report.Input = InputPartialOrUncertain
		report.Reason = "partial_dispatch"
		if ctrlDownSent {
			report.InputCleanup = e.input.CleanupCtrlUp()
		}
		return report
	}

	report.Input = InputDispatched
	report.Reason = "dispatched"

	// Optional slow-receiver observation window before bounded clipboard cleanup.
	if req.RestoreDelay > 0 {
		select {
		case <-time.After(req.RestoreDelay):
		case <-appCtx.Done():
			// Cancelled while waiting for receiver; cleanup still runs via deferred restore.
		}
	}

	// Stage: Post-actions (Cursor movement OR Auto Enter) — strictly forbidden on partial/error/context change.
	if req.HasActiveCursor {
		if !req.CursorSupported || req.CursorTailSteps < 0 || appCtx.Err() != nil {
			report.PostAction = PostActionSkipped
		} else if req.CursorTailSteps == 0 {
			report.PostAction = PostActionNotRequested
		} else if err := e.validatePostAction(appCtx, req.Target); err != nil {
			report.PostAction = PostActionSkipped
		} else {
			moved, err := e.input.MoveCursorLeft(req.CursorTailSteps)
			if err != nil || !moved {
				report.PostAction = PostActionFailed
			} else {
				report.PostAction = PostActionDispatched
			}
		}
	} else if req.AllowEnter {
		if appCtx.Err() != nil {
			report.PostAction = PostActionSkipped
		} else if err := e.validatePostAction(appCtx, req.Target); err != nil {
			report.PostAction = PostActionSkipped
		} else {
			sentEnter, err := e.input.SendEnter()
			if err != nil || !sentEnter {
				report.PostAction = PostActionFailed
			} else {
				report.PostAction = PostActionDispatched
			}
		}
	}

	return report
}

// ExecuteCopy runs an explicit Copy operation without requiring a target window or SendInput.
func (e *Executor) ExecuteCopy(appCtx context.Context, text string, useClipboardVar bool) CopyReport {
	if appCtx.Err() != nil {
		return CopyReport{Outcome: CopyNotCopied, Reason: "cancelled_or_shutting_down"}
	}
	if reason := e.beginOperation(); reason != "" {
		return CopyReport{Outcome: CopyNotCopied, Reason: reason, BusyRejected: reason == "executor_busy"}
	}
	defer e.endOperation()

	if useClipboardVar {
		clipText, hasText, empty, err := e.clipboard.ReadTextForVariable(appCtx)
		if err != nil {
			return CopyReport{Outcome: CopyNotCopied, Reason: "read_clipboard_failed: " + err.Error()}
		}
		if appCtx.Err() != nil {
			return CopyReport{Outcome: CopyNotCopied, Reason: "cancelled_during_read"}
		}
		if !hasText && !empty {
			return CopyReport{Outcome: CopyNotCopied, Reason: "clipboard_var_no_text"}
		}
		text = strings.ReplaceAll(text, "{{clipboard}}", clipText)
	}
	if text == "" {
		return CopyReport{Outcome: CopyNotCopied, Reason: "empty_rendered_text"}
	}
	return e.clipboard.CopyPermanent(appCtx, text)
}

func (e *Executor) validateContext(ctx context.Context, expected TargetContext) error {
	if ctx.Err() != nil {
		return errors.New("cancelled")
	}
	if expected.WindowID == 0 {
		return errors.New("missing_target_window")
	}
	cur, err := e.ctxProvider.CurrentContext()
	if err != nil {
		return errors.New("context_unavailable")
	}
	if cur.WindowID != expected.WindowID ||
		cur.ProcessID != expected.ProcessID ||
		cur.ThreadID != expected.ThreadID ||
		cur.FocusControlID != expected.FocusControlID ||
		cur.InputGen != expected.InputGen ||
		cur.NavGen != expected.NavGen {
		return errors.New("context_changed")
	}
	return nil
}

func (e *Executor) waitModifiersAndValidate(ctx context.Context, req InsertRequest) error {
	deadline := time.Now().Add(req.ModifierWait)
	for {
		if err := e.validateContext(ctx, req.Target); err != nil {
			return err
		}
		mods, err := e.ctxProvider.HeldModifiers()
		if err != nil {
			return errors.New("modifiers_unavailable")
		}
		if !mods.Any() {
			return nil
		}
		if req.ModifierWait <= 0 || time.Now().After(deadline) {
			return errors.New("held_modifiers")
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-ctx.Done():
			return errors.New("cancelled")
		}
	}
}

// beginOperation never queues: the mutex only protects the admission decision,
// not clipboard or input work. Once Shutdown returns, no late Add can appear.
func (e *Executor) beginOperation() string {
	e.admission.Lock()
	defer e.admission.Unlock()
	if e.shuttingDown.Load() {
		return "shutting_down"
	}
	if !e.busy.CompareAndSwap(false, true) {
		return "executor_busy"
	}
	e.wg.Add(1)
	return ""
}

func (e *Executor) endOperation() {
	e.admission.Lock()
	e.busy.Store(false)
	e.wg.Done()
	e.admission.Unlock()
}

func (e *Executor) validatePostAction(ctx context.Context, expected TargetContext) error {
	if err := e.validateContext(ctx, expected); err != nil {
		return err
	}
	mods, err := e.ctxProvider.HeldModifiers()
	if err != nil || mods.Any() {
		return errors.New("held_modifiers_before_post_action")
	}
	return nil
}
