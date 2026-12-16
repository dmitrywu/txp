package insertproto

import "time"

// InputStatus reports whether editing SendInput events were dispatched.
// Dispatched means the OS input API accepted the events, not that the target app processed them.
type InputStatus string

const (
	InputNotDispatched      InputStatus = "not_dispatched"
	InputDispatched         InputStatus = "dispatched"
	InputPartialOrUncertain InputStatus = "partial_or_uncertain"
)

// ClipboardOutcome reports what happened to the system clipboard during Insert.
type ClipboardOutcome string

const (
	ClipboardUnchanged     ClipboardOutcome = "unchanged"
	ClipboardRestored      ClipboardOutcome = "restored"
	ClipboardSuperseded    ClipboardOutcome = "superseded"
	ClipboardRestoreFailed ClipboardOutcome = "restore_failed"
)

// InputCleanupOutcome reports bounded cleanup of TXP's own unfinished key presses.
type InputCleanupOutcome string

const (
	InputCleanupNotNeeded InputCleanupOutcome = "not_needed"
	InputCleanupReleased  InputCleanupOutcome = "released"
	InputCleanupUncertain InputCleanupOutcome = "uncertain"
)

// PostActionOutcome reports optional Enter/cursor post-actions.
type PostActionOutcome string

const (
	PostActionNotRequested PostActionOutcome = "not_requested"
	PostActionSkipped      PostActionOutcome = "skipped"
	PostActionDispatched   PostActionOutcome = "dispatched"
	PostActionFailed       PostActionOutcome = "failed"
)

// CopyOutcome reports the outcome of an explicit Copy operation.
type CopyOutcome string

const (
	CopySucceeded          CopyOutcome = "copied"
	CopyNotCopied          CopyOutcome = "not_copied"
	CopyPartialOrUncertain CopyOutcome = "partial_or_uncertain"
)

// ClipboardFormatKind classifies clipboard formats for the preservation matrix.
type ClipboardFormatKind string

const (
	FormatPlainText     ClipboardFormatKind = "plain_text"
	FormatTextVariant   ClipboardFormatKind = "text_variant"
	FormatImageDIB      ClipboardFormatKind = "image_dib"
	FormatImageGDI      ClipboardFormatKind = "image_gdi_handle"
	FormatFileList      ClipboardFormatKind = "file_list"
	FormatPrivacyMarker ClipboardFormatKind = "privacy_marker"
	FormatUnknown       ClipboardFormatKind = "unknown"
)

// ClipboardEntry holds an independently copied clipboard format payload.
type ClipboardEntry struct {
	FormatID   uint32
	FormatName string
	Kind       ClipboardFormatKind
	Data       []byte
}

// PrivacyFlags captures Windows clipboard history/cloud/monitor exclusion attributes.
type PrivacyFlags struct {
	ExcludeFromMonitor bool
	HasHistoryFlag     bool
	HistoryValue       uint32
	HasCloudFlag       bool
	CloudValue         uint32
}

// ClipboardSnapshot is a consistent copy of supported clipboard formats and sequence version.
type ClipboardSnapshot struct {
	Seq     uint32
	Empty   bool
	HasText bool
	Text    string
	Entries []ClipboardEntry
	Privacy PrivacyFlags
}

// TargetContext identifies the target input field and input generation for context validation.
type TargetContext struct {
	WindowID       uintptr
	ProcessID      uint32
	ThreadID       uint32
	FocusControlID uintptr
	InputGen       uint64
	NavGen         uint64
}

// HeldModifiers represents physical modifier keys currently held by the user.
type HeldModifiers struct {
	Ctrl  bool
	Alt   bool
	Shift bool
	Win   bool
}

// Any reports whether any modifier key is held.
func (h HeldModifiers) Any() bool {
	return h.Ctrl || h.Alt || h.Shift || h.Win
}

// InsertRequest describes a single prepared insert operation.
type InsertRequest struct {
	TemplateID          string
	Backspaces          int
	RenderedText        string
	UseClipboardVar     bool
	RenderWithClipboard func(clipText string) (text string, cursorSteps int, cursorSupported bool, err error)
	HasActiveCursor     bool
	CursorTailSteps     int
	CursorSupported     bool
	AllowEnter          bool
	Target              TargetContext
	RestoreDelay        time.Duration
	ModifierWait        time.Duration
	CleanupTimeout      time.Duration
}

// InsertReport captures the composite outcome of an Insert attempt without storing private text.
type InsertReport struct {
	Input           InputStatus
	Clipboard       ClipboardOutcome
	InputCleanup    InputCleanupOutcome
	PostAction      PostActionOutcome
	EventsPlanned   int
	EventsAccepted  int
	TargetDelivered bool // Always false unless verified out-of-band by a test harness.
	Reason          string
	BusyRejected    bool
}

// CopyReport captures the composite outcome of an explicit Copy command.
type CopyReport struct {
	Outcome      CopyOutcome
	Reason       string
	BusyRejected bool
}
