//go:build windows

package winadapter

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"txp/internal/proto/insertproto"
)

func TestWin32StructSizes(t *testing.T) {
	if got := unsafe.Sizeof(winInput{}); got != 40 {
		t.Fatalf("expected sizeof(INPUT)=40 on amd64, got %d", got)
	}
	if got := unsafe.Sizeof(guiThreadInfo{}); got != 72 {
		t.Fatalf("expected sizeof(GUITHREADINFO)=72 on amd64, got %d", got)
	}
}

func TestClassifyFormatMatrix(t *testing.T) {
	cases := []struct {
		id   uint32
		name string
		want insertproto.ClipboardFormatKind
	}{
		{cfUnicodeText, "CF_UNICODETEXT", insertproto.FormatPlainText},
		{cfText, "CF_TEXT", insertproto.FormatTextVariant},
		{50001, FmtHTML, insertproto.FormatTextVariant},
		{50002, FmtRTF, insertproto.FormatTextVariant},
		{cfDib, "CF_DIB", insertproto.FormatImageDIB},
		{cfBitmap, "CF_BITMAP", insertproto.FormatImageGDI},
		{cfHDrop, "CF_HDROP", insertproto.FormatFileList},
		{50003, FmtExcludeMonitor, insertproto.FormatPrivacyMarker},
		{50004, FmtCanIncludeHistory, insertproto.FormatPrivacyMarker},
		{50005, FmtCanUploadCloud, insertproto.FormatPrivacyMarker},
		{50007, "Chromium internal source URL", insertproto.FormatTextVariant},
		{50008, "Chromium internal source RFH token", insertproto.FormatTextVariant},
		{50009, "vscode-editor-data", insertproto.FormatTextVariant},
		{50010, FmtTXPOperation, insertproto.FormatTextVariant},
		{50006, "Ole Private Data", insertproto.FormatUnknown},
	}
	for _, tc := range cases {
		if got := ClassifyFormat(tc.id, tc.name); got != tc.want {
			t.Errorf("ClassifyFormat(%d, %q) = %s, want %s", tc.id, tc.name, got, tc.want)
		}
	}
}

func TestClipboardSnapshotCallsReportWin32Failures(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if _, err := enumClipboardFormatsLocked(0); !errors.Is(err, insertproto.ErrSnapshotIncomplete) {
		t.Errorf("enumeration without OpenClipboard: %v", err)
	}
	if _, err := globalSizeLocked(0); !errors.Is(err, insertproto.ErrSnapshotIncomplete) {
		t.Errorf("size of an invalid global handle: %v", err)
	}
	discarded, _, err := procGlobalAlloc.Call(gmemMoveable, 0)
	if discarded == 0 {
		t.Fatalf("allocate discarded movable block: %v", err)
	}
	defer procGlobalFree.Call(discarded)
	if _, err := globalSizeLocked(discarded); !errors.Is(err, insertproto.ErrSnapshotIncomplete) {
		t.Errorf("size of a discarded movable block: %v", err)
	}
}

// This test uses the real shared clipboard and is opt-in. The original supported
// clipboard is restored only if no unobserved external revision appeared.
func TestPublishDoesNotAdoptCompetingVersionAfterClose_Win32(t *testing.T) {
	if os.Getenv("TXP_NATIVE_CLIPBOARD_TESTS") != "1" {
		t.Skip("set TXP_NATIVE_CLIPBOARD_TESTS=1 on a Windows desktop")
	}
	rw, err := StartReceiverWindow()
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	clip := NewWinClipboard(rw.OwnerHWND)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	original, err := clip.CaptureSnapshot(ctx, insertproto.DefaultMaxSnapshotBytes)
	if err != nil {
		t.Skipf("cannot safely preserve current clipboard: %v", err)
	}
	var cleanupSeq uint32
	var cleanupOwner uintptr
	defer func() {
		if cleanupSeq == 0 {
			return
		}
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if !openClipboardWithRetry(context.Background(), rw.OwnerHWND) {
			return
		}
		defer procCloseClipboard.Call()
		owner, _, _ := procGetClipboardOwner.Call()
		if SequenceNumber() != cleanupSeq || owner != cleanupOwner {
			return
		}
		if ok, _, _ := procEmptyClipboard.Call(); ok == 0 {
			return
		}
		if err := clip.setPrivacyMarkersLocked(original.Privacy); err != nil {
			t.Errorf("test cleanup privacy: %v", err)
			return
		}
		for _, entry := range original.Entries {
			if err := setRawFormatLocked(entry.FormatID, entry.Data); err != nil {
				t.Errorf("test cleanup: %v", err)
			}
		}
	}()
	for _, sameOwner := range []bool{false, true} {
		t.Run(map[bool]string{false: "different_owner", true: "same_owner_different_publication"}[sameOwner], func(t *testing.T) {
			if result := clip.CopyPermanent(ctx, "before race"); result.Outcome != insertproto.CopySucceeded {
				t.Fatalf("seed: %+v", result)
			}
			cleanupSeq, cleanupOwner = SequenceNumber(), rw.OwnerHWND
			snap, err := clip.CaptureSnapshot(ctx, insertproto.DefaultMaxSnapshotBytes)
			if err != nil {
				t.Fatal(err)
			}
			competitorOwner := rw.OtherHWND
			if sameOwner {
				competitorOwner = rw.OwnerHWND
			}
			competitor := NewWinClipboard(competitorOwner)
			clip.Faults.CompetingAfterClose = func(_ uintptr) {
				if result := competitor.CopyPermanent(ctx, "new external copy"); result.Outcome != insertproto.CopySucceeded {
					t.Errorf("competing publication: %+v", result)
				}
				cleanupSeq, cleanupOwner = SequenceNumber(), competitorOwner
			}
			seq, dirty, err := clip.PublishTemporary(ctx, snap.Seq, "temporary private expansion")
			clip.Faults.CompetingAfterClose = nil
			if !dirty || !errors.Is(err, insertproto.ErrClipboardCompetingChange) {
				t.Fatalf("race was adopted: seq=%d dirty=%t err=%v", seq, dirty, err)
			}
			if ok, superseded, err := clip.VerifyOwnPublish(seq); ok || !superseded || err != nil {
				t.Fatalf("verification accepted competitor: %t %t %v", ok, superseded, err)
			}
			if outcome := clip.RestoreSnapshot(ctx, seq, snap); outcome != insertproto.ClipboardSuperseded {
				t.Fatalf("restore overwrote competitor: %s", outcome)
			}
			text, hasText, _, err := clip.ReadTextForVariable(ctx)
			if err != nil || !hasText || text != "new external copy" {
				t.Fatalf("competing copy lost: %q, %v", text, err)
			}
		})
	}
}

func TestCurrentContextTracksActualReceiverFocus_Win32(t *testing.T) {
	if os.Getenv("TXP_NATIVE_INPUT_TESTS") != "1" {
		t.Skip("set TXP_NATIVE_INPUT_TESTS=1 on an interactive Windows desktop")
	}
	rw, err := StartReceiverWindow()
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	provider := NewWinContextProvider()
	for _, field := range []int{0, 1} {
		if !rw.Activate(field) {
			t.Skip("Windows refused test foreground activation")
		}
		current, err := provider.CurrentContext()
		want := rw.FieldA
		if field == 1 {
			want = rw.FieldB
		}
		if err != nil || current.WindowID != rw.MainHWND || current.FocusControlID != want {
			t.Fatalf("actual focus not captured: %+v err=%v", current, err)
		}
	}
}

func TestIsPasswordControl_Win32(t *testing.T) {
	if IsPasswordControl(0) {
		t.Fatal("null HWND must not report as password control")
	}
	rw, err := StartReceiverWindow()
	if err != nil {
		t.Fatalf("StartReceiverWindow failed: %v", err)
	}
	defer rw.Close()

	if IsPasswordControl(rw.FieldA) {
		t.Fatal("standard EDIT control FieldA must not report as password control")
	}
	// Apply ES_PASSWORD (0x0020) style via SendMessage EM_SETPASSWORDCHAR (0x00CC) on FieldB and verify detection.
	const emSetPasswordChar = 0x00CC
	done := make(chan struct{})
	rw.runOnThread(func() {
		procSendMessage.Call(rw.FieldB, emSetPasswordChar, '*', 0)
		close(done)
	})
	<-done
	if !IsPasswordControl(rw.FieldB) {
		t.Fatal("EDIT control with EM_SETPASSWORDCHAR='*' must be recognized as password control")
	}
}
