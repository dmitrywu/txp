package gui

import (
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestNativeEditorUnicodeAndLongText(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	class, _ := syscall.UTF16PtrFromString("STATIC")
	parent, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), 0,
		WS_POPUP, 0, 0, 500, 300, 0, 0, 0, 0)
	if parent == 0 {
		t.Skipf("Win32 desktop unavailable: %v", err)
	}
	defer editorDestroyWindow.Call(parent)

	body := editorControl(syscall.Handle(parent), "EDIT", "", editorEditStyle, 0)
	if body == 0 {
		t.Fatal("cannot create native multiline edit")
	}
	procSendMessage.Call(uintptr(body), editorLimitText, editorTextLimit, 0)
	want := strings.Repeat("Шаблон 🚀\n", 60000) + "вторая строка"
	if !editorSetControlText(body, strings.ReplaceAll(want, "\n", "\r\n")) {
		t.Fatal("cannot set large Unicode text")
	}
	text, err := editorReadControl(body, editorTextLimit)
	if err != nil {
		t.Fatal(err)
	}
	if got := editorNormalize(text); got != want {
		t.Fatalf("round trip changed the text: got %d bytes, want %d", len(got), len(want))
	}

	start := editorUTF16Length("Шаблон ")
	end := editorUTF16Length("Шаблон 🚀")
	procSendMessage.Call(uintptr(body), editorSetSel, start, end)
	var actualStart, actualEnd uint32
	procSendMessage.Call(uintptr(body), editorGetSel, uintptr(unsafe.Pointer(&actualStart)), uintptr(unsafe.Pointer(&actualEnd)))
	if text[editorByteOffset(text, actualStart):editorByteOffset(text, actualEnd)] != "🚀" {
		t.Fatalf("unexpected selection at UTF-16 offsets %d:%d", actualStart, actualEnd)
	}
}
