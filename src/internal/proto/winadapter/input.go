//go:build windows

package winadapter

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"txp/internal/proto/insertproto"
)

var (
	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadPID  = user32.NewProc("GetWindowThreadProcessId")
	procGetGUIThreadInfo    = user32.NewProc("GetGUIThreadInfo")
	procGetAsyncKeyState    = user32.NewProc("GetAsyncKeyState")
	procSendInput           = user32.NewProc("SendInput")
	procGetWindowLongW      = user32.NewProc("GetWindowLongW")
	procGetClassNameW       = user32.NewProc("GetClassNameW")
	procSendMsgTimeoutW     = user32.NewProc("SendMessageTimeoutW")
)

const (
	inputKeyboard     = 1
	keyEventFKeyUp    = 0x0002
	vkBack            = 0x08
	vkReturn          = 0x0D
	vkShift           = 0x10
	vkControl         = 0x11
	vkMenu            = 0x12
	vkLeft            = 0x25
	vkLWin            = 0x5B
	vkRWin            = 0x5C
	vkV               = 0x56
	gwlStyle          = ^uintptr(15) // GWL_STYLE = -16
	esPassword        = 0x0020
	emGetPasswordChar = 0x00D2
	smtoAbortIfHung   = 0x0002

	// TXPExtraInfo tags synthetic events originated by TXP so a hook can avoid recursion.
	TXPExtraInfo uintptr = 0x54585031
)

type guiThreadInfo struct {
	CbSize        uint32
	Flags         uint32
	HwndActive    uintptr
	HwndFocus     uintptr
	HwndCapture   uintptr
	HwndMenuOwner uintptr
	HwndMoveSize  uintptr
	HwndCaret     uintptr
	RcCaret       [4]int32
}

type keybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

type winInput struct {
	Type uint32
	_    uint32
	Ki   keybdInput
	_    [8]byte
}

// WinContextProvider reads real Win32 foreground window, thread/process, focused child control,
// and held modifier keys, combined with hook-tracked input/navigation generation counters.
type WinContextProvider struct {
	inputGen atomic.Uint64
	navGen   atomic.Uint64
}

func NewWinContextProvider() *WinContextProvider {
	return &WinContextProvider{}
}

func (p *WinContextProvider) BumpInputGen() { p.inputGen.Add(1) }
func (p *WinContextProvider) BumpNavGen()   { p.navGen.Add(1) }

func (p *WinContextProvider) CurrentContext() (insertproto.TargetContext, error) {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return insertproto.TargetContext{}, errors.New("no foreground window")
	}
	var pid uint32
	tid, _, _ := procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if tid == 0 || pid == 0 {
		return insertproto.TargetContext{}, errors.New("GetWindowThreadProcessId failed")
	}
	var gti guiThreadInfo
	gti.CbSize = uint32(unsafe.Sizeof(gti))
	if ok, _, _ := procGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gti))); ok == 0 || gti.HwndFocus == 0 {
		return insertproto.TargetContext{}, errors.New("focused control unavailable")
	}
	if current, _, _ := procGetForegroundWindow.Call(); current != hwnd {
		return insertproto.TargetContext{}, errors.New("foreground changed during context capture")
	}
	return insertproto.TargetContext{
		WindowID:       hwnd,
		ProcessID:      pid,
		ThreadID:       uint32(tid),
		FocusControlID: gti.HwndFocus,
		InputGen:       p.inputGen.Load(),
		NavGen:         p.navGen.Load(),
	}, nil
}

func (p *WinContextProvider) HeldModifiers() (insertproto.HeldModifiers, error) {
	return insertproto.HeldModifiers{
		Ctrl:  isAsyncDown(vkControl),
		Alt:   isAsyncDown(vkMenu),
		Shift: isAsyncDown(vkShift),
		Win:   isAsyncDown(vkLWin) || isAsyncDown(vkRWin),
	}, nil
}

// IsPasswordControl performs best-effort Win32 style and Edit password-char checks on hwnd.
func IsPasswordControl(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
	if style&esPassword != 0 {
		return true
	}
	var clsBuf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
	if n == 0 {
		return false
	}
	cls := strings.ToLower(syscall.UTF16ToString(clsBuf[:n]))
	if !strings.Contains(cls, "edit") {
		return false
	}
	var pwChar uintptr
	ok, _, _ := procSendMsgTimeoutW.Call(hwnd, emGetPasswordChar, 0, 0, smtoAbortIfHung, 50, uintptr(unsafe.Pointer(&pwChar)))
	return ok != 0 && pwChar != 0
}

// IsForegroundPasswordStyleFast performs a non-blocking GWL_STYLE ES_PASSWORD check safe inside WH_KEYBOARD_LL.
func (p *WinContextProvider) IsForegroundPasswordStyleFast() bool {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return false
	}
	style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
	if style&esPassword != 0 {
		return true
	}
	var pid uint32
	tid, _, _ := procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if tid != 0 {
		var gti guiThreadInfo
		gti.CbSize = uint32(unsafe.Sizeof(gti))
		if ok, _, _ := procGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gti))); ok != 0 && gti.HwndFocus != 0 {
			fstyle, _, _ := procGetWindowLongW.Call(gti.HwndFocus, gwlStyle)
			if fstyle&esPassword != 0 {
				return true
			}
		}
	}
	return false
}

// IsForegroundPasswordField checks whether the currently focused Win32 control is a recognized password input.
func (p *WinContextProvider) IsForegroundPasswordField() bool {
	ctx, err := p.CurrentContext()
	if err != nil {
		return false
	}
	return IsPasswordControl(ctx.FocusControlID)
}

func isAsyncDown(vk uint16) bool {
	s, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return uint16(s)&0x8000 != 0
}

// InputFaults allows reproducing partial SendInput failures after Ctrl-down.
type InputFaults struct {
	PartialAfterCtrlDown bool
	ForceUncertainClean  bool
	FailEnter            bool
}

// WinInput implements insertproto.InputPort using real Win32 SendInput.
type WinInput struct {
	mu                    sync.Mutex
	Faults                InputFaults
	ctrlPhysicallyDownPre bool
}

func NewWinInput() *WinInput {
	return &WinInput{}
}

func (w *WinInput) DispatchPaste(backspaces int) (int, int, bool, error) {
	w.mu.Lock()
	faults := w.Faults
	w.ctrlPhysicallyDownPre = isAsyncDown(vkControl)
	w.mu.Unlock()

	events := make([]winInput, 0, backspaces*2+4)
	for i := 0; i < backspaces; i++ {
		events = append(events, keyEvent(vkBack, false), keyEvent(vkBack, true))
	}
	ctrlDownIdx := len(events)
	events = append(events,
		keyEvent(vkControl, false),
		keyEvent(vkV, false),
		keyEvent(vkV, true),
		keyEvent(vkControl, true),
	)
	planned := len(events)

	if faults.PartialAfterCtrlDown {
		// Send backspaces + Ctrl-down to real Windows queue, then stop before V down/up and Ctrl-up.
		prefix := events[:ctrlDownIdx+1]
		sent, _, err := procSendInput.Call(
			uintptr(len(prefix)),
			uintptr(unsafe.Pointer(&prefix[0])),
			unsafe.Sizeof(winInput{}),
		)
		ctrlSent := int(sent) > ctrlDownIdx
		return int(sent), planned, ctrlSent, errors.Join(errors.New("injected_partial_after_ctrl_down"), errIfZero(sent, err))
	}

	sent, _, err := procSendInput.Call(
		uintptr(len(events)),
		uintptr(unsafe.Pointer(&events[0])),
		unsafe.Sizeof(winInput{}),
	)
	n := int(sent)
	if n == planned {
		return n, planned, true, nil
	}
	return n, planned, n > ctrlDownIdx, errIfZero(sent, err)
}

func (w *WinInput) CleanupCtrlUp() insertproto.InputCleanupOutcome {
	w.mu.Lock()
	faults := w.Faults
	preDown := w.ctrlPhysicallyDownPre
	w.mu.Unlock()

	if faults.ForceUncertainClean || preDown {
		// Never unconditionally release a modifier that the user was holding physically.
		return insertproto.InputCleanupUncertain
	}
	up := keyEvent(vkControl, true)
	sent, _, _ := procSendInput.Call(1, uintptr(unsafe.Pointer(&up)), unsafe.Sizeof(winInput{}))
	if sent != 1 {
		return insertproto.InputCleanupUncertain
	}
	return insertproto.InputCleanupReleased
}

func (w *WinInput) SendEnter() (bool, error) {
	w.mu.Lock()
	fail := w.Faults.FailEnter
	w.mu.Unlock()
	if fail {
		return false, errors.New("injected_enter_failure")
	}
	events := []winInput{
		keyEvent(vkReturn, false),
		keyEvent(vkReturn, true),
	}
	sent, _, err := procSendInput.Call(uintptr(len(events)), uintptr(unsafe.Pointer(&events[0])), unsafe.Sizeof(winInput{}))
	if int(sent) != len(events) {
		return false, errIfZero(sent, err)
	}
	return true, nil
}

func (w *WinInput) MoveCursorLeft(steps int) (bool, error) {
	if steps <= 0 {
		return true, nil
	}
	if steps > 4096 {
		return false, errors.New("cursor tail too large for bounded VK_LEFT")
	}
	events := make([]winInput, 0, steps*2)
	for i := 0; i < steps; i++ {
		events = append(events, keyEvent(vkLeft, false), keyEvent(vkLeft, true))
	}
	sent, _, err := procSendInput.Call(uintptr(len(events)), uintptr(unsafe.Pointer(&events[0])), unsafe.Sizeof(winInput{}))
	if int(sent) != len(events) {
		return false, errIfZero(sent, err)
	}
	return true, nil
}

func keyEvent(vk uint16, up bool) winInput {
	var flags uint32
	if up {
		flags = keyEventFKeyUp
	}
	return winInput{
		Type: inputKeyboard,
		Ki: keybdInput{
			WVk:         vk,
			DwFlags:     flags,
			DwExtraInfo: TXPExtraInfo,
		},
	}
}

func errIfZero(sent uintptr, err error) error {
	if sent == 0 && err != nil {
		return err
	}
	if sent == 0 {
		return errors.New("SendInput accepted 0 events")
	}
	return nil
}
