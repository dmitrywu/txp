package hook

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"txp/internal/gui"
	"txp/internal/proto/insertproto"
	"txp/internal/trigger"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	procSetHook          = user32.NewProc("SetWindowsHookExW")
	procUnhook           = user32.NewProc("UnhookWindowsHookEx")
	procCallNext         = user32.NewProc("CallNextHookEx")
	procGetMessage       = user32.NewProc("GetMessageW")
	procGetAsyncKeyState = user32.NewProc("GetAsyncKeyState")
	procGetKBState       = user32.NewProc("GetKeyboardState")
	procGetForeground    = user32.NewProc("GetForegroundWindow")
	procGetWindowThread  = user32.NewProc("GetWindowThreadProcessId")
	procGetGUIThreadInfo = user32.NewProc("GetGUIThreadInfo")
	procWindowFromPoint  = user32.NewProc("WindowFromPoint")
	procGetLayout        = user32.NewProc("GetKeyboardLayout")
	procToUnicodeEx      = user32.NewProc("ToUnicodeEx")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessage  = user32.NewProc("DispatchMessageW")
)

const (
	WH_KEYBOARD_LL = 13
	WH_MOUSE_LL    = 14
	WM_LBUTTONDOWN = 0x0201
	WM_RBUTTONDOWN = 0x0204
	WM_MBUTTONDOWN = 0x0207
	WM_XBUTTONDOWN = 0x020B
	WM_MOUSEWHEEL  = 0x020A
	WM_MOUSEHWHEEL = 0x020E
	WM_KEYDOWN     = 0x0100
	WM_KEYUP       = 0x0101
	WM_SYSKEYDOWN  = 0x0104
	WM_SYSKEYUP    = 0x0105
	VK_TAB         = 0x09
	VK_RETURN      = 0x0D
	VK_SPACE       = 0x20
	VK_SHIFT       = 0x10
	VK_CONTROL     = 0x11
	VK_MENU        = 0x12
	VK_ESCAPE      = 0x1B
	VK_DELETE      = 0x2E
	VK_LWIN        = 0x5B
	VK_RWIN        = 0x5C
	VK_RMENU       = 0xA5
	VK_BACK_HOOK   = 0x08
	VK_PRIOR       = 0x21
	VK_NEXT        = 0x22
	VK_END         = 0x23
	VK_HOME        = 0x24
	VK_LEFT        = 0x25
	VK_UP          = 0x26
	VK_RIGHT       = 0x27
	VK_DOWN        = 0x28

	flagInjected = 0x10
	flagAltDown  = 0x20

	toUnicodeKeepState = 1 << 2
	txpExtraInfo       = uintptr(0x54585031)
)

type KBDLLHOOKSTRUCT struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type MSLLHOOKSTRUCT struct {
	Pt          struct{ X, Y int32 }
	MouseData   uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type guiThreadInfo struct {
	CbSize, Flags                                      uint32
	Active, Focus, Capture, MenuOwner, MoveSize, Caret uintptr
	CaretRect                                          struct{ Left, Top, Right, Bottom int32 }
}

type MSG struct {
	Hwnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

var (
	hhk          uintptr
	hhm          uintptr
	physicalKeys insertproto.KeyPhaseTracker
	typingTarget insertproto.TypingContextTracker
	inputBuffer  []rune
	triggers     map[string]string
	triggersMu   sync.RWMutex
	actions      Actions
	runtimeHooks *RuntimeHooks
)

type Actions struct {
	Show        func()
	Hotkey      func(vk uint32, alt, control bool) bool
	AllowExpand func(foreground uintptr) bool
	Paste       func(text string, backspaces int)
}

// RuntimeHooks wires the WH_KEYBOARD_LL hook to the non-GUI trigger.Recognizer and single Executor.
type RuntimeHooks struct {
	Recognizer  *trigger.Recognizer
	Show        func()
	Hotkey      func(vk uint32, alt, control bool) bool
	AllowExpand func(foreground uintptr) bool
	IsBusy      func() bool
	IsClassicUI func() bool
	ClassicKey  func(vk uint32) bool
	OnInputBump func()
	OnNavBump   func()
	OnMatch     func(m trigger.TriggerMatch)
}

func Init(t map[string]string) {
	triggersMu.Lock()
	triggers = t
	triggersMu.Unlock()
}

func Update(t map[string]string) {
	triggersMu.Lock()
	triggers = t
	triggersMu.Unlock()
}

func Start() {
	stop, err := Install(Actions{Show: gui.Show})
	if err != nil {
		return
	}
	defer stop()

	var msg MSG
	for {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func Install(options Actions) (func(), error) {
	actions = options
	runtimeHooks = nil
	callback := syscall.NewCallback(keyboardHookProc)
	hHook, _, err := procSetHook.Call(uintptr(WH_KEYBOARD_LL), callback, 0, 0)
	if hHook == 0 {
		return nil, fmt.Errorf("SetWindowsHookExW: %w", err)
	}
	hhk = hHook
	return func() { procUnhook.Call(hHook) }, nil
}

// InstallRuntime installs keyboard recognition and pointer invalidation on the
// calling message-loop thread. Both hooks are required: text history is unsafe
// after an unobserved pointer navigation within the same field.
func InstallRuntime(opts RuntimeHooks) (func(), error) {
	runtimeHooks = &opts
	physicalKeys.Reset()
	typingTarget.Reset()
	callback := syscall.NewCallback(keyboardHookProc)
	hHook, _, err := procSetHook.Call(uintptr(WH_KEYBOARD_LL), callback, 0, 0)
	if hHook == 0 {
		runtimeHooks = nil
		return nil, fmt.Errorf("SetWindowsHookExW keyboard: %w", err)
	}
	mouseCallback := syscall.NewCallback(mouseHookProc)
	mHook, _, err := procSetHook.Call(uintptr(WH_MOUSE_LL), mouseCallback, 0, 0)
	if mHook == 0 {
		procUnhook.Call(hHook)
		runtimeHooks = nil
		return nil, fmt.Errorf("SetWindowsHookExW mouse: %w", err)
	}
	hhk, hhm = hHook, mHook
	var once sync.Once
	return func() {
		once.Do(func() {
			procUnhook.Call(hHook)
			procUnhook.Call(mHook)
		})
	}, nil
}

func mouseHookProc(nCode int, wParam uintptr, lParam uintptr) uintptr {
	if nCode >= 0 && runtimeHooks != nil && isPointerNavigation(wParam) {
		mouse := (*MSLLHOOKSTRUCT)(unsafe.Pointer(lParam))
		if mouse.DwExtraInfo != txpExtraInfo {
			// WM_MOUSEMOVE is deliberately ignored. A click/scroll can change a
			// caret or selection even when foreground HWND and focus stay equal.
			point := uintptr(uint64(uint32(mouse.Pt.X)) | uint64(uint32(mouse.Pt.Y))<<32)
			hwnd, _, _ := procWindowFromPoint.Call(point)
			var pid uint32
			procGetWindowThread.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			if runtimeHooks.Recognizer != nil {
				runtimeHooks.Recognizer.Reset()
			}
			typingTarget.Reset()
			// The no-activate TXP panel is an expected part of insertion. Its
			// click must not invalidate the external target captured on MouseDown.
			if pid != uint32(os.Getpid()) && runtimeHooks.OnNavBump != nil {
				runtimeHooks.OnNavBump()
			}
		}
	}
	ret, _, _ := procCallNext.Call(hhm, uintptr(nCode), wParam, lParam)
	return ret
}

func isPointerNavigation(message uintptr) bool {
	switch message {
	case WM_LBUTTONDOWN, WM_RBUTTONDOWN, WM_MBUTTONDOWN, WM_XBUTTONDOWN, WM_MOUSEWHEEL, WM_MOUSEHWHEEL:
		return true
	default:
		return false
	}
}

func readTypingContext() (insertproto.TypingContext, uintptr) {
	window, _, _ := procGetForeground.Call()
	thread, _, _ := procGetWindowThread.Call(window, 0)
	info := guiThreadInfo{CbSize: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	ok, _, _ := procGetGUIThreadInfo.Call(thread, uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		info.Focus = 0
	}
	return insertproto.TypingContext{WindowID: window, FocusControlID: info.Focus, ThreadID: uint32(thread)}, thread
}

func keyboardHookProc(nCode int, wParam uintptr, lParam uintptr) uintptr {
	if nCode >= 0 {
		kbd := (*KBDLLHOOKSTRUCT)(unsafe.Pointer(lParam))
		if runtimeHooks != nil {
			if handleRuntimeHook(kbd, wParam) {
				return 1
			}
		} else if (wParam == WM_KEYDOWN || wParam == WM_SYSKEYDOWN) && kbd.Flags&flagInjected == 0 {
			if handleKeyDown(kbd, wParam) {
				return 1
			}
		}
	}
	ret, _, _ := procCallNext.Call(hhk, uintptr(nCode), wParam, lParam)
	return ret
}

func handleRuntimeHook(kbd *KBDLLHOOKSTRUCT, message uintptr) bool {
	rh := runtimeHooks
	// Own synthetic SendInput events never recurse into trigger recognition.
	if kbd.DwExtraInfo == txpExtraInfo {
		return false
	}
	isDown := message == WM_KEYDOWN || message == WM_SYSKEYDOWN
	isUp := message == WM_KEYUP || message == WM_SYSKEYUP
	if !isDown && !isUp {
		return false
	}
	// Foreign synthetic input must not borrow a physical key's down/up state.
	if kbd.Flags&flagInjected != 0 {
		if rh.Recognizer != nil && isDown {
			rh.Recognizer.OnForeignSyntheticInput()
		}
		window, _, _ := procGetForeground.Call()
		if isDown && rh.OnInputBump != nil && isExternalTypingWindow(window) {
			rh.OnInputBump()
		}
		return false
	}
	// Low-level hook messages have no ordinary WM_KEYDOWN repeat flag. Track
	// physical presses explicitly, including keys swallowed by our own UI.
	phase := physicalKeys.Observe(kbd.VkCode, isDown)
	target, thread := readTypingContext()
	if typingTarget.Observe(target) && rh.Recognizer != nil {
		rh.Recognizer.Reset()
	}

	// Open once per press, absorbing repeats without repeatedly toggling the UI.
	if isDown && kbd.VkCode == VK_SPACE {
		alt := kbd.Flags&flagAltDown != 0
		ctrl := asyncDown(VK_CONTROL)
		matches := alt
		if rh.Hotkey != nil {
			matches = rh.Hotkey(kbd.VkCode, alt, ctrl)
		}
		if matches {
			if rh.Recognizer != nil {
				rh.Recognizer.Reset()
			}
			if phase == insertproto.PhaseDown && rh.Show != nil {
				rh.Show()
			}
			return true
		}
	}

	// Classic UI popup key interception if visible.
	if isDown && rh.IsClassicUI != nil && rh.IsClassicUI() && rh.ClassicKey != nil && rh.ClassicKey(kbd.VkCode) {
		if rh.Recognizer != nil {
			rh.Recognizer.Reset()
		}
		return true
	}

	allowed := target.WindowID != 0 && (rh.AllowExpand == nil || rh.AllowExpand(target.WindowID))
	var confirmKey insertproto.ConfirmKey
	switch kbd.VkCode {
	case VK_SPACE:
		confirmKey = insertproto.ConfirmSpace
	case VK_TAB:
		confirmKey = insertproto.ConfirmTab
	case VK_RETURN:
		confirmKey = insertproto.ConfirmEnter
	}
	if confirmKey != "" && rh.Recognizer != nil {
		modified := asyncDown(VK_CONTROL) || kbd.Flags&flagAltDown != 0 || asyncDown(VK_SHIFT) || asyncDown(VK_LWIN) || asyncDown(VK_RWIN)
		if isDown && (!allowed || modified) {
			rh.Recognizer.Reset()
		}
		busy := rh.IsBusy != nil && rh.IsBusy()
		// Even when foreground eligibility changes mid-press, complete an
		// already absorbed confirmation cycle; a repeat/up must never leak.
		out := rh.Recognizer.OnConfirmKey(confirmKey, phase, busy)
		if out.Match != nil && rh.OnMatch != nil {
			rh.OnMatch(*out.Match)
		}
		if out.Absorb {
			return true
		}
	}
	if !isDown {
		return false
	}
	if !allowed && rh.Recognizer != nil {
		rh.Recognizer.Reset()
	}
	// Recognition can be paused or forbidden while an earlier operation is
	// still finishing. All physical edits in external windows must continue to
	// invalidate its captured generations. Own UI edits remain excluded.
	if !isExternalTypingWindow(target.WindowID) {
		return false
	}

	// Navigation and shortcuts cannot extend a typed alias. This includes
	// Delete, Escape, Tab/Enter, Ctrl+Backspace and application shortcuts.
	ctrl, alt := asyncDown(VK_CONTROL), kbd.Flags&flagAltDown != 0
	altGr := ctrl && asyncDown(VK_RMENU)
	shortcut := asyncDown(VK_LWIN) || asyncDown(VK_RWIN) || ((ctrl || alt) && !altGr)
	navigation := (kbd.VkCode >= VK_PRIOR && kbd.VkCode <= VK_DOWN) || kbd.VkCode == VK_DELETE || kbd.VkCode == VK_ESCAPE || kbd.VkCode == VK_TAB || kbd.VkCode == VK_RETURN
	if navigation || shortcut {
		if rh.OnNavBump != nil {
			rh.OnNavBump()
		}
		if rh.Recognizer != nil {
			rh.Recognizer.Reset()
		}
		return false
	}
	if message != WM_KEYDOWN {
		return false
	}

	if kbd.VkCode == VK_BACK_HOOK {
		if rh.OnInputBump != nil {
			rh.OnInputBump()
		}
		if allowed && rh.Recognizer != nil {
			rh.Recognizer.OnBackspace()
		}
		return false
	}
	layout, _, _ := procGetLayout.Call(thread)
	if text := translateKey(kbd, layout, asyncDown(VK_SHIFT)); len(text) > 0 {
		if rh.OnInputBump != nil {
			rh.OnInputBump()
		}
		if allowed && rh.Recognizer != nil {
			if match, ok := rh.Recognizer.FeedText(string(text)); ok {
				if rh.IsBusy != nil && rh.IsBusy() {
					return false
				}
				if rh.OnMatch != nil {
					rh.OnMatch(match)
				}
			}
		}
	}
	return false
}

func isExternalTypingWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var pid uint32
	procGetWindowThread.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid != 0 && pid != uint32(os.Getpid())
}

func asyncDown(vk uintptr) bool {
	value, _, _ := procGetAsyncKeyState.Call(vk)
	return value&0x8000 != 0
}

func handleKeyDown(key *KBDLLHOOKSTRUCT, message uintptr) bool {
	if key.VkCode == VK_SPACE {
		alt := key.Flags&flagAltDown != 0
		ctrl, _, _ := procGetAsyncKeyState.Call(VK_CONTROL)
		matches := alt
		if actions.Hotkey != nil {
			matches = actions.Hotkey(key.VkCode, alt, ctrl&0x8000 != 0)
		}
		if matches {
			inputBuffer = nil
			actions.Show()
			return true
		}
	}
	if gui.IsVisible() && gui.HandleKey(key.VkCode) {
		return true
	}
	if message != WM_KEYDOWN {
		return false
	}
	window, _, _ := procGetForeground.Call()
	if actions.AllowExpand != nil && !actions.AllowExpand(window) {
		inputBuffer = nil
		return false
	}
	if key.VkCode == VK_BACK_HOOK {
		if len(inputBuffer) > 0 {
			inputBuffer = inputBuffer[:len(inputBuffer)-1]
		}
		return false
	}
	thread, _, _ := procGetWindowThread.Call(window, 0)
	layout, _, _ := procGetLayout.Call(thread)
	shift, _, _ := procGetAsyncKeyState.Call(VK_SHIFT)
	if text := translateKey(key, layout, shift&0x8000 != 0); len(text) > 0 {
		expandTypedText(text)
	}
	return false
}

func translateKey(key *KBDLLHOOKSTRUCT, layout uintptr, shiftDown bool) []rune {
	var state [256]byte
	procGetKBState.Call(uintptr(unsafe.Pointer(&state[0])))
	// GetKeyboardState reflects TXP's message queue, not the foreground app's.
	for _, vk := range []int{VK_SHIFT, VK_CONTROL, VK_MENU, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5} {
		state[vk] = 0
		if asyncDown(uintptr(vk)) {
			state[vk] = 0x80
		}
	}
	state[VK_SHIFT] = 0
	if shiftDown {
		state[VK_SHIFT] = 0x80
	}

	var buffer [8]uint16
	result, _, _ := procToUnicodeEx.Call(
		uintptr(key.VkCode),
		uintptr(key.ScanCode),
		uintptr(unsafe.Pointer(&state[0])),
		uintptr(unsafe.Pointer(&buffer[0])),
		uintptr(len(buffer)),
		toUnicodeKeepState,
		layout,
	)
	count := int32(result)
	if count <= 0 || count > int32(len(buffer)) {
		return nil
	}
	return utf16.Decode(buffer[:count])
}

func expandTypedText(text []rune) {
	inputBuffer = append(inputBuffer, text...)
	if len(inputBuffer) > 20 {
		inputBuffer = inputBuffer[len(inputBuffer)-20:]
	}

	typed := string(inputBuffer)
	triggersMu.RLock()
	defer triggersMu.RUnlock()
	for trigger, replacement := range triggers {
		if !strings.HasSuffix(typed, trigger) {
			continue
		}
		count := utf8.RuneCountInString(trigger)
		inputBuffer = inputBuffer[:len(inputBuffer)-count]
		if actions.Paste != nil {
			actions.Paste(replacement, count)
		} else {
			go gui.PasteReplacement(replacement, count)
		}
		break
	}
}
