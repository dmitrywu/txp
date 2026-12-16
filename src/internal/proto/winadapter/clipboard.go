//go:build windows

package winadapter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"txp/internal/proto/insertproto"
)

var (
	user32                     = windows.NewLazySystemDLL("user32.dll")
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard          = user32.NewProc("OpenClipboard")
	procCloseClipboard         = user32.NewProc("CloseClipboard")
	procEmptyClipboard         = user32.NewProc("EmptyClipboard")
	procEnumClipboardFormats   = user32.NewProc("EnumClipboardFormats")
	procGetClipboardData       = user32.NewProc("GetClipboardData")
	procSetClipboardData       = user32.NewProc("SetClipboardData")
	procRegisterClipboardFmt   = user32.NewProc("RegisterClipboardFormatW")
	procGetClipboardFormatName = user32.NewProc("GetClipboardFormatNameW")
	procGetClipboardSeqNum     = user32.NewProc("GetClipboardSequenceNumber")
	procGetClipboardOwner      = user32.NewProc("GetClipboardOwner")

	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	procGlobalSize   = kernel32.NewProc("GlobalSize")
)

const (
	cfText         = 1
	cfBitmap       = 2
	cfMetafilePict = 3
	cfOemText      = 7
	cfDib          = 8
	cfPalette      = 9
	cfEnhMetafile  = 14
	cfHDrop        = 15
	cfLocale       = 16
	cfDibV5        = 17
	cfUnicodeText  = 13
	cfOwnerDisplay = 0x0080

	gmemMoveable = 0x0002
)

// Well-known Windows registered format names used in clipboard matrix and privacy rules.
const (
	FmtHTML                = "HTML Format"
	FmtRTF                 = "Rich Text Format"
	FmtRTFNoObj            = "Rich Text Format Without Objects"
	FmtPreferredDropEffect = "Preferred DropEffect"
	FmtExcludeMonitor      = "ExcludeClipboardContentFromMonitorProcessing"
	FmtCanIncludeHistory   = "CanIncludeInClipboardHistory"
	FmtCanUploadCloud      = "CanUploadClipboardDataToCloudClipboard"
	FmtTXPOperation        = "TXP.TemporaryPublication.v1"
)

// ClipboardFaults allows deterministic fault injection against the real Win32 clipboard adapter.
type ClipboardFaults struct {
	FailBeforeEmpty       bool
	FailAfterEmptyText    bool
	FailAfterEmptyPrivacy bool
	FailRestore           bool
	CompetingBeforePub    func(owner uintptr)
	CompetingBeforeDisp   func(owner uintptr)
	CompetingBeforeRest   func(owner uintptr)
	CompetingAfterClose   func(owner uintptr) // race between publication close and version acceptance
}

// WinClipboard implements insertproto.ClipboardPort using real Win32 clipboard APIs.
type WinClipboard struct {
	owner uintptr

	mu     sync.Mutex
	Faults ClipboardFaults

	fmtExcludeMonitor uint32
	fmtCanHistory     uint32
	fmtCanCloud       uint32
	fmtOperation      uint32
	publicationToken  [16]byte
	publicationMarked bool
	publicationActive bool
}

// NewWinClipboard creates a Win32 clipboard adapter bound to a stable owner HWND.
func NewWinClipboard(ownerHWND uintptr) *WinClipboard {
	return &WinClipboard{
		owner:             ownerHWND,
		fmtExcludeMonitor: RegisterFormat(FmtExcludeMonitor),
		fmtCanHistory:     RegisterFormat(FmtCanIncludeHistory),
		fmtCanCloud:       RegisterFormat(FmtCanUploadCloud),
		fmtOperation:      RegisterFormat(FmtTXPOperation),
	}
}

// RegisterFormat registers (or retrieves) a Windows clipboard format ID.
func RegisterFormat(name string) uint32 {
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	r, _, _ := procRegisterClipboardFmt.Call(uintptr(unsafe.Pointer(ptr)))
	return uint32(r)
}

// FormatName returns a human-readable clipboard format name.
func FormatName(id uint32) string {
	switch id {
	case cfText:
		return "CF_TEXT"
	case cfBitmap:
		return "CF_BITMAP"
	case cfMetafilePict:
		return "CF_METAFILEPICT"
	case cfOemText:
		return "CF_OEMTEXT"
	case cfDib:
		return "CF_DIB"
	case cfPalette:
		return "CF_PALETTE"
	case cfUnicodeText:
		return "CF_UNICODETEXT"
	case cfEnhMetafile:
		return "CF_ENHMETAFILE"
	case cfHDrop:
		return "CF_HDROP"
	case cfLocale:
		return "CF_LOCALE"
	case cfDibV5:
		return "CF_DIBV5"
	case cfOwnerDisplay:
		return "CF_OWNERDISPLAY"
	}
	var buf [256]uint16
	n, _, _ := procGetClipboardFormatName.Call(uintptr(id), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return fmt.Sprintf("CF_%d", id)
	}
	return syscall.UTF16ToString(buf[:n])
}

// ClassifyFormat classifies a Win32 clipboard format into the preservation matrix.
func ClassifyFormat(id uint32, name string) insertproto.ClipboardFormatKind {
	switch id {
	case cfUnicodeText:
		return insertproto.FormatPlainText
	case cfText, cfOemText, cfLocale:
		return insertproto.FormatTextVariant
	case cfDib, cfDibV5:
		return insertproto.FormatImageDIB
	case cfBitmap, cfMetafilePict, cfPalette, cfEnhMetafile, cfOwnerDisplay:
		return insertproto.FormatImageGDI
	case cfHDrop:
		return insertproto.FormatFileList
	}
	switch name {
	case FmtTXPOperation, FmtHTML, FmtRTF, FmtRTFNoObj,
		"Chromium internal source URL",
		"Chromium internal source RFH token",
		"chromium/x-internal-source-url",
		"chromium/x-renderer-taint",
		"chromium/x-source-url",
		"chromium/x-web-custom-data",
		"org.chromium.source-url",
		"vscode-editor-data",
		"text/html",
		"text/plain",
		"text/x-moz-url",
		"text/_moz_htmlcontext",
		"text/_moz_htmlinfo",
		"application/x-moz-nativehtml",
		"UniformResourceLocator",
		"UniformResourceLocatorW",
		"ClipboardHistoryItemId",
		"EnterpriseDataProtectionId":
		return insertproto.FormatTextVariant
	case FmtPreferredDropEffect,
		"Performed DropEffect",
		"Logical Performed DropEffect",
		"Paste Succeeded",
		"Shell IDList Array",
		"Shell Object Offsets",
		"FileName",
		"FileNameW",
		"UsingDefaultDragImage",
		"DragImageBits",
		"DragContext",
		"DropDescription",
		"DragWindow":
		return insertproto.FormatFileList
	case FmtExcludeMonitor, FmtCanIncludeHistory, FmtCanUploadCloud:
		return insertproto.FormatPrivacyMarker
	default:
		return insertproto.FormatUnknown
	}
}

func openClipboardWithRetry(ctx context.Context, owner uintptr) bool {
	for i := 0; i < 6; i++ {
		if ctx.Err() != nil {
			return false
		}
		ret, _, _ := procOpenClipboard.Call(owner)
		if ret != 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func SequenceNumber() uint32 {
	r, _, _ := procGetClipboardSeqNum.Call()
	return uint32(r)
}

// The Go Windows syscall trampoline clears the thread's last error before the
// call and captures it on return, so zero with ERROR_SUCCESS is distinguishable.
func enumClipboardFormatsLocked(previous uint32) (uint32, error) {
	next, _, lastErr := procEnumClipboardFormats.Call(uintptr(previous))
	if next == 0 && lastErr != windows.ERROR_SUCCESS {
		return 0, fmt.Errorf("%w: EnumClipboardFormats: %w", insertproto.ErrSnapshotIncomplete, lastErr)
	}
	return uint32(next), nil
}

func globalSizeLocked(handle uintptr) (uintptr, error) {
	size, _, lastErr := procGlobalSize.Call(handle)
	if size != 0 {
		return size, nil
	}
	if lastErr != windows.ERROR_SUCCESS {
		return 0, fmt.Errorf("%w: GlobalSize: %w", insertproto.ErrSnapshotIncomplete, lastErr)
	}
	// A discarded movable block can have zero size with no Win32 error.
	return 0, fmt.Errorf("%w: GlobalSize returned no data", insertproto.ErrSnapshotIncomplete)
}

// CaptureSnapshot reads all supported formats into independent Go byte slices
// and captures a consistent GetClipboardSequenceNumber after all formats (including delayed render) are read.
func (w *WinClipboard) CaptureSnapshot(ctx context.Context, maxBytes int) (insertproto.ClipboardSnapshot, error) {
	if w.owner == 0 {
		return insertproto.ClipboardSnapshot{}, errors.New("missing clipboard owner hwnd")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardWithRetry(ctx, w.owner) {
		return insertproto.ClipboardSnapshot{}, insertproto.ErrClipboardOpenFailed
	}
	defer procCloseClipboard.Call()

	seqBefore := SequenceNumber()
	var formatIDs []uint32
	hasDIB := false
	var fmtID uint32
	for {
		if ctx.Err() != nil {
			return insertproto.ClipboardSnapshot{}, ctx.Err()
		}
		next, err := enumClipboardFormatsLocked(fmtID)
		if err != nil {
			return insertproto.ClipboardSnapshot{}, err
		}
		fmtID = next
		if fmtID == 0 {
			break
		}
		if fmtID == cfDib || fmtID == cfDibV5 {
			hasDIB = true
		}
		formatIDs = append(formatIDs, fmtID)
	}

	var snap insertproto.ClipboardSnapshot
	var totalBytes int
	formatCount := len(formatIDs)

	for _, fmtID := range formatIDs {
		if ctx.Err() != nil {
			return insertproto.ClipboardSnapshot{}, ctx.Err()
		}
		// Windows synthesizes CF_BITMAP from CF_DIB/CF_DIBV5 automatically and will re-synthesize
		// it upon restoring CF_DIB/CF_DIBV5. Standalone CF_BITMAP without DIB remains rejected.
		if fmtID == cfBitmap && hasDIB {
			continue
		}
		name := FormatName(fmtID)
		kind := ClassifyFormat(fmtID, name)
		if kind == insertproto.FormatUnknown || kind == insertproto.FormatImageGDI {
			return insertproto.ClipboardSnapshot{}, fmt.Errorf("%w: %s (%d)", insertproto.ErrUnsupportedClipboardFormat, name, fmtID)
		}

		// Note: GetClipboardData may trigger delayed rendering (WM_RENDERFORMAT) synchronously.
		hData, _, _ := procGetClipboardData.Call(uintptr(fmtID))
		if hData == 0 {
			return insertproto.ClipboardSnapshot{}, fmt.Errorf("%w: GetClipboardData(%s) returned 0", insertproto.ErrSnapshotIncomplete, name)
		}
		sz, err := globalSizeLocked(hData)
		if err != nil {
			return insertproto.ClipboardSnapshot{}, fmt.Errorf("%s: %w", name, err)
		}
		if totalBytes > maxBytes || sz > uintptr(maxBytes-totalBytes) {
			return insertproto.ClipboardSnapshot{}, insertproto.ErrSnapshotTooLarge
		}

		p, _, _ := procGlobalLock.Call(hData)
		if p == 0 {
			return insertproto.ClipboardSnapshot{}, fmt.Errorf("%w: GlobalLock(%s) failed", insertproto.ErrSnapshotIncomplete, name)
		}
		src := unsafe.Slice((*byte)(unsafe.Pointer(p)), int(sz))
		payload := bytes.Clone(src)
		procGlobalUnlock.Call(hData)
		totalBytes += len(payload)

		if kind == insertproto.FormatPrivacyMarker {
			switch name {
			case FmtExcludeMonitor:
				snap.Privacy.ExcludeFromMonitor = true
			case FmtCanIncludeHistory:
				snap.Privacy.HasHistoryFlag = true
				if len(payload) >= 4 {
					snap.Privacy.HistoryValue = binary.LittleEndian.Uint32(payload[:4])
				}
			case FmtCanUploadCloud:
				snap.Privacy.HasCloudFlag = true
				if len(payload) >= 4 {
					snap.Privacy.CloudValue = binary.LittleEndian.Uint32(payload[:4])
				}
			}
			continue
		}

		if fmtID == cfUnicodeText && len(payload) >= 2 {
			u16 := unsafe.Slice((*uint16)(unsafe.Pointer(&payload[0])), len(payload)/2)
			snap.HasText = true
			snap.Text = syscall.UTF16ToString(u16)
		}

		snap.Entries = append(snap.Entries, insertproto.ClipboardEntry{
			FormatID:   fmtID,
			FormatName: name,
			Kind:       kind,
			Data:       payload,
		})
	}

	seqAfter := SequenceNumber()
	if seqAfter != seqBefore {
		return insertproto.ClipboardSnapshot{}, fmt.Errorf("%w: sequence changed during snapshot (%d -> %d)", insertproto.ErrSnapshotIncomplete, seqBefore, seqAfter)
	}
	snap.Seq = seqAfter
	snap.Empty = formatCount == 0
	return snap, nil
}

// ReadTextForVariable reads only CF_UNICODETEXT for {{clipboard}} in Copy operations.
func (w *WinClipboard) ReadTextForVariable(ctx context.Context) (string, bool, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardWithRetry(ctx, w.owner) {
		return "", false, false, insertproto.ErrClipboardOpenFailed
	}
	defer procCloseClipboard.Call()

	first, err := enumClipboardFormatsLocked(0)
	if err != nil {
		return "", false, false, err
	}
	if first == 0 {
		return "", false, true, nil
	}
	hData, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hData == 0 {
		return "", false, false, nil
	}
	sz, err := globalSizeLocked(hData)
	if err != nil {
		return "", false, false, err
	}
	if sz < 2 {
		return "", true, false, nil
	}
	p, _, _ := procGlobalLock.Call(hData)
	if p == 0 {
		return "", false, false, insertproto.ErrSnapshotIncomplete
	}
	defer procGlobalUnlock.Call(hData)
	src := unsafe.Slice((*uint16)(unsafe.Pointer(p)), int(sz)/2)
	return syscall.UTF16ToString(src), true, false, nil
}

// PublishTemporary verifies the initial sequence inside OpenClipboard, empties the clipboard,
// writes CF_UNICODETEXT + Windows privacy exclusion markers, and tracks dirty state from EmptyClipboard.
func (w *WinClipboard) PublishTemporary(ctx context.Context, expectedSeq uint32, text string) (uint32, bool, error) {
	w.mu.Lock()
	faults := w.Faults
	w.mu.Unlock()

	if faults.FailBeforeEmpty {
		return 0, false, insertproto.ErrClipboardOpenFailed
	}
	if faults.CompetingBeforePub != nil {
		faults.CompetingBeforePub(w.owner)
	}
	if w.fmtOperation == 0 {
		return 0, false, errors.New("temporary clipboard format registration failed")
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return 0, false, err
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardWithRetry(ctx, w.owner) {
		return 0, false, insertproto.ErrClipboardOpenFailed
	}

	if SequenceNumber() != expectedSeq {
		procCloseClipboard.Call()
		return 0, false, insertproto.ErrClipboardCompetingChange
	}

	ret, _, _ := procEmptyClipboard.Call()
	if ret == 0 {
		procCloseClipboard.Call()
		return 0, false, errors.New("EmptyClipboard failed")
	}

	// The operation marker is written first so even an incomplete publication can
	// be identified during bounded cleanup. It is never treated as user content.
	var pubErr error
	marked := false
	if err := setRawFormatLocked(w.fmtOperation, token[:]); err != nil {
		pubErr = err
	} else {
		marked = true
	}
	w.mu.Lock()
	w.publicationToken, w.publicationMarked, w.publicationActive = token, marked, true
	w.mu.Unlock()
	if pubErr != nil {
		// No text was written. Preserve the observed empty/partial revision for
		// cleanup; do not adopt an unverified revision after closing.
	} else if faults.FailAfterEmptyPrivacy {
		pubErr = errors.New("injected_fail_after_empty_privacy")
	} else if err := w.setPrivacyMarkersLocked(insertproto.PrivacyFlags{
		ExcludeFromMonitor: true,
		HasHistoryFlag:     true, HistoryValue: 0,
		HasCloudFlag: true, CloudValue: 0,
	}); err != nil {
		pubErr = err
	} else if faults.FailAfterEmptyText {
		pubErr = errors.New("injected_fail_after_empty_text")
	} else if err := setUnicodeTextLocked(text); err != nil {
		pubErr = err
	}

	// Closing can materialize auxiliary formats. Never blindly sample the global
	// sequence after releasing the clipboard: another process may already own it.
	beforeClose := SequenceNumber()
	procCloseClipboard.Call()
	if faults.CompetingAfterClose != nil {
		faults.CompetingAfterClose(w.owner)
	}
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 50*time.Millisecond)
	defer cancel()
	if !openClipboardWithRetry(verifyCtx, w.owner) {
		return beforeClose, true, errors.Join(pubErr, insertproto.ErrClipboardOpenFailed)
	}
	defer procCloseClipboard.Call()
	if !w.ownsTemporaryLocked() || (!marked && SequenceNumber() != beforeClose) {
		return beforeClose, true, insertproto.ErrClipboardCompetingChange
	}
	return SequenceNumber(), true, pubErr
}

// VerifyOwnPublish opens the clipboard immediately prior to Dispatch to verify no external app replaced it.
func (w *WinClipboard) VerifyOwnPublish(expectedSeq uint32) (bool, bool, error) {
	w.mu.Lock()
	faults := w.Faults
	w.mu.Unlock()

	if faults.CompetingBeforeDisp != nil {
		faults.CompetingBeforeDisp(w.owner)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardWithRetry(context.Background(), w.owner) {
		return false, false, insertproto.ErrClipboardOpenFailed
	}
	defer procCloseClipboard.Call()

	if SequenceNumber() != expectedSeq || !w.ownsTemporaryLocked() {
		return false, true, nil
	}
	return true, false, nil
}

// RestoreSnapshot checks sequence ownership inside OpenClipboard and restores saved formats and privacy flags.
func (w *WinClipboard) RestoreSnapshot(ctx context.Context, expectedSeq uint32, snap insertproto.ClipboardSnapshot) insertproto.ClipboardOutcome {
	w.mu.Lock()
	faults := w.Faults
	w.mu.Unlock()

	if faults.CompetingBeforeRest != nil {
		faults.CompetingBeforeRest(w.owner)
	}
	if faults.FailRestore {
		return insertproto.ClipboardRestoreFailed
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardWithRetry(ctx, w.owner) {
		return insertproto.ClipboardRestoreFailed
	}
	defer procCloseClipboard.Call()

	if SequenceNumber() != expectedSeq || !w.ownsTemporaryLocked() {
		return insertproto.ClipboardSuperseded
	}

	ret, _, _ := procEmptyClipboard.Call()
	if ret == 0 {
		return insertproto.ClipboardRestoreFailed
	}
	w.mu.Lock()
	w.publicationActive = false
	w.mu.Unlock()
	if snap.Empty {
		return insertproto.ClipboardRestored
	}

	// If a privacy marker cannot be restored, leave the protected content unpublished.
	if err := w.setPrivacyMarkersLocked(snap.Privacy); err != nil {
		return insertproto.ClipboardRestoreFailed
	}
	for _, entry := range snap.Entries {
		if err := setRawFormatLocked(entry.FormatID, entry.Data); err != nil {
			return insertproto.ClipboardRestoreFailed
		}
	}
	return insertproto.ClipboardRestored
}

// CopyPermanent implements explicit Copy with distinct copied / not_copied / partial_or_uncertain outcomes.
func (w *WinClipboard) CopyPermanent(ctx context.Context, text string) insertproto.CopyReport {
	w.mu.Lock()
	faults := w.Faults
	w.mu.Unlock()

	if faults.FailBeforeEmpty {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "open_clipboard_failed"}
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openClipboardWithRetry(ctx, w.owner) {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "open_clipboard_failed"}
	}
	defer procCloseClipboard.Call()

	ret, _, _ := procEmptyClipboard.Call()
	if ret == 0 {
		return insertproto.CopyReport{Outcome: insertproto.CopyNotCopied, Reason: "empty_clipboard_failed"}
	}
	w.mu.Lock()
	w.publicationActive = false
	w.mu.Unlock()
	if faults.FailAfterEmptyText {
		return insertproto.CopyReport{Outcome: insertproto.CopyPartialOrUncertain, Reason: "injected_fail_after_empty"}
	}
	if err := setUnicodeTextLocked(text); err != nil {
		return insertproto.CopyReport{Outcome: insertproto.CopyPartialOrUncertain, Reason: err.Error()}
	}
	return insertproto.CopyReport{Outcome: insertproto.CopySucceeded, Reason: "copied"}
}

func setUnicodeTextLocked(text string) error {
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return err
	}
	bytes := unsafe.Slice((*byte)(unsafe.Pointer(&u16[0])), len(u16)*2)
	return setRawFormatLocked(cfUnicodeText, bytes)
}

func (w *WinClipboard) setPrivacyMarkersLocked(p insertproto.PrivacyFlags) error {
	if (p.ExcludeFromMonitor && w.fmtExcludeMonitor == 0) || (p.HasHistoryFlag && w.fmtCanHistory == 0) || (p.HasCloudFlag && w.fmtCanCloud == 0) {
		return errors.New("clipboard privacy format registration failed")
	}
	if p.ExcludeFromMonitor {
		if err := setDWORDFormatLocked(w.fmtExcludeMonitor, 1); err != nil {
			return err
		}
	}
	if p.HasHistoryFlag {
		if err := setDWORDFormatLocked(w.fmtCanHistory, p.HistoryValue); err != nil {
			return err
		}
	}
	if p.HasCloudFlag {
		if err := setDWORDFormatLocked(w.fmtCanCloud, p.CloudValue); err != nil {
			return err
		}
	}
	return nil
}

func setDWORDFormatLocked(fmtID uint32, val uint32) error {
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], val)
	return setRawFormatLocked(fmtID, buf[:])
}

func setRawFormatLocked(fmtID uint32, data []byte) error {
	allocLen := len(data)
	if allocLen == 0 {
		allocLen = 1
	}
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(allocLen))
	if hMem == 0 {
		return errors.New("GlobalAlloc failed")
	}
	pMem, _, _ := procGlobalLock.Call(hMem)
	if pMem == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("GlobalLock failed")
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(pMem)), allocLen)
	if len(data) > 0 {
		copy(dst, data)
	} else {
		dst[0] = 0
	}
	procGlobalUnlock.Call(hMem)

	ret, _, _ := procSetClipboardData.Call(uintptr(fmtID), hMem)
	if ret == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("SetClipboardData(%d) failed", fmtID)
	}
	return nil
}

// ownsTemporaryLocked requires an open clipboard on the current thread. The
// sequence alone identifies a shared version, not its author. Owner + a random
// operation marker also distinguishes multiple publications by the same HWND.
func (w *WinClipboard) ownsTemporaryLocked() bool {
	owner, _, _ := procGetClipboardOwner.Call()
	if owner != w.owner || owner == 0 {
		return false
	}
	w.mu.Lock()
	token, marked, active := w.publicationToken, w.publicationMarked, w.publicationActive
	w.mu.Unlock()
	if !active {
		return false
	}
	if !marked {
		// Marker allocation failed immediately after EmptyClipboard. Callers must
		// additionally require the pre-close sequence for this cleanup-only case.
		return true
	}
	h, _, _ := procGetClipboardData.Call(uintptr(w.fmtOperation))
	if h == 0 {
		return false
	}
	sz, _, _ := procGlobalSize.Call(h)
	if sz < uintptr(len(token)) {
		return false
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return false
	}
	defer procGlobalUnlock.Call(h)
	data := unsafe.Slice((*byte)(unsafe.Pointer(p)), len(token))
	return bytes.Equal(data, token[:])
}
