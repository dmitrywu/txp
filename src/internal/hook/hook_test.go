package hook

import (
	"testing"
	"unsafe"
)

func TestTranslateKeyColonOnUSLayout(t *testing.T) {
	getLayouts := user32.NewProc("GetKeyboardLayoutList")
	count, _, err := getLayouts.Call(0, 0)
	if count == 0 {
		t.Fatalf("GetKeyboardLayoutList: %v", err)
	}
	layouts := make([]uintptr, count)
	count, _, err = getLayouts.Call(count, uintptr(unsafe.Pointer(&layouts[0])))
	if count == 0 {
		t.Fatalf("GetKeyboardLayoutList: %v", err)
	}
	var usLayout uintptr
	for _, layout := range layouts[:count] {
		if uint32(layout) == 0x04090409 {
			usLayout = layout
			break
		}
	}
	if usLayout == 0 {
		t.Skip("US keyboard layout is not loaded")
	}

	semicolonKey := KBDLLHOOKSTRUCT{VkCode: 0xBA, ScanCode: 0x27}
	if got := string(translateKey(&semicolonKey, usLayout, true)); got != ":" {
		t.Errorf("Shift+semicolon translated to %q, want colon", got)
	}
	if got := string(translateKey(&semicolonKey, usLayout, false)); got != ";" {
		t.Errorf("semicolon translated to %q, want semicolon", got)
	}
}
