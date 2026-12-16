//go:build windows

package winadapter

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	procRegisterClassEx     = user32.NewProc("RegisterClassExW")
	procCreateWindowEx      = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProc       = user32.NewProc("DefWindowProcW")
	procCallWindowProc      = user32.NewProc("CallWindowProcW")
	procSetWindowLongPtr    = user32.NewProc("SetWindowLongPtrW")
	procGetMessage          = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessage     = user32.NewProc("DispatchMessageW")
	procPostMessage         = user32.NewProc("PostMessageW")
	procSendMessage         = user32.NewProc("SendMessageW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procSetFocus            = user32.NewProc("SetFocus")
	procGetModuleHandle     = kernel32.NewProc("GetModuleHandleW")
	procGetWindowTextLength = user32.NewProc("GetWindowTextLengthW")
	procGetWindowText       = user32.NewProc("GetWindowTextW")
	procSetWindowText       = user32.NewProc("SetWindowTextW")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	wsChild            = 0x40000000
	wsBorder           = 0x00800000
	wsVScroll          = 0x00200000
	esMultiline        = 0x0004
	esAutoVScroll      = 0x0040
	esWantReturn       = 0x1000

	swShow      = 5
	wmClose     = 0x0010
	wmDestroy   = 0x0002
	wmPaste     = 0x0302
	wmRenderFmt = 0x0305
	wmUser      = 0x0400
	wmRunAction = wmUser + 50
	emGetSel    = 0x00B0
	emSetSel    = 0x00B1
	gwlpWndProc = ^uintptr(3) // -4
	hwndMessage = ^uintptr(2) // (HWND)(-3)
)

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

// ReceiverWindow is an isolated Win32 target window with two EDIT fields and controllable
// WM_PASTE read delay, plus a separate hidden clipboard-owner window.
type ReceiverWindow struct {
	MainHWND  uintptr
	OwnerHWND uintptr
	OtherHWND uintptr
	FieldA    uintptr
	FieldB    uintptr

	pasteReadDelay atomic.Int64 // nanoseconds
	pasteCount     atomic.Int64

	origEditProcA uintptr
	origEditProcB uintptr

	mu       sync.Mutex
	actions  chan func()
	closed   chan struct{}
	initErr  error
	initDone chan struct{}
}

var (
	receiverRegMu sync.Mutex
	receiverMap   = map[uintptr]*ReceiverWindow{}
	editSubMap    = map[uintptr]*ReceiverWindow{}
)

// StartReceiverWindow launches the isolated receiver and owner windows on a dedicated OS thread.
func StartReceiverWindow() (*ReceiverWindow, error) {
	rw := &ReceiverWindow{
		actions:  make(chan func(), 32),
		closed:   make(chan struct{}),
		initDone: make(chan struct{}),
	}
	go rw.runThread()
	<-rw.initDone
	if rw.initErr != nil {
		return nil, rw.initErr
	}
	return rw, nil
}

func (rw *ReceiverWindow) SetPasteReadDelay(d time.Duration) {
	rw.pasteReadDelay.Store(int64(d))
}

func (rw *ReceiverWindow) PasteCount() int64 {
	return rw.pasteCount.Load()
}

func (rw *ReceiverWindow) ResetPasteCount() {
	rw.pasteCount.Store(0)
}

func (rw *ReceiverWindow) Activate(field int) bool {
	res := make(chan bool, 1)
	rw.runOnThread(func() {
		procShowWindow.Call(rw.MainHWND, swShow)
		procSetForegroundWindow.Call(rw.MainHWND)
		target := rw.FieldA
		if field == 1 {
			target = rw.FieldB
		}
		procSetFocus.Call(target)
		fg, _, _ := procGetForegroundWindow.Call()
		res <- fg == rw.MainHWND
	})
	if !<-res {
		return false
	}
	for i := 0; i < 20; i++ {
		fg, _, _ := procGetForegroundWindow.Call()
		if fg == rw.MainHWND {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// FocusOtherWindow moves foreground focus to an unrelated hidden/secondary test window
// owned by the testbed (never a random user window).
func (rw *ReceiverWindow) FocusOtherWindow() bool {
	res := make(chan bool, 1)
	rw.runOnThread(func() {
		procShowWindow.Call(rw.OtherHWND, swShow)
		procSetForegroundWindow.Call(rw.OtherHWND)
		fg, _, _ := procGetForegroundWindow.Call()
		res <- fg == rw.OtherHWND
	})
	return <-res
}

func (rw *ReceiverWindow) SetFieldText(field int, text string) {
	done := make(chan struct{})
	rw.runOnThread(func() {
		hwnd := rw.fieldHWND(field)
		ptr, _ := syscall.UTF16PtrFromString(text)
		procSetWindowText.Call(hwnd, uintptr(unsafe.Pointer(ptr)))
		n := uintptr(len([]rune(text)))
		procSendMessage.Call(hwnd, emSetSel, n, n)
		close(done)
	})
	<-done
}

func (rw *ReceiverWindow) GetFieldText(field int) string {
	res := make(chan string, 1)
	rw.runOnThread(func() {
		hwnd := rw.fieldHWND(field)
		length, _, _ := procGetWindowTextLength.Call(hwnd)
		buf := make([]uint16, length+1)
		procGetWindowText.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), length+1)
		res <- syscall.UTF16ToString(buf)
	})
	return <-res
}

func (rw *ReceiverWindow) GetSelection(field int) (uint32, uint32) {
	type selPair struct{ start, end uint32 }
	res := make(chan selPair, 1)
	rw.runOnThread(func() {
		var s, e uint32
		hwnd := rw.fieldHWND(field)
		procSendMessage.Call(hwnd, emGetSel, uintptr(unsafe.Pointer(&s)), uintptr(unsafe.Pointer(&e)))
		res <- selPair{s, e}
	})
	got := <-res
	return got.start, got.end
}

func (rw *ReceiverWindow) fieldHWND(field int) uintptr {
	if field == 1 {
		return rw.FieldB
	}
	return rw.FieldA
}

func (rw *ReceiverWindow) runOnThread(fn func()) {
	rw.actions <- fn
	procPostMessage.Call(rw.OwnerHWND, wmRunAction, 0, 0)
}

func (rw *ReceiverWindow) Close() {
	if rw.MainHWND != 0 {
		procPostMessage.Call(rw.MainHWND, wmClose, 0, 0)
	}
	<-rw.closed
}

func (rw *ReceiverWindow) runThread() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(rw.closed)

	hInst, _, _ := procGetModuleHandle.Call(0)
	className, _ := syscall.UTF16PtrFromString("TXPS102ReceiverClass")
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(receiverWndProc),
		HInstance:     hInst,
		HbrBackground: 6,
		LpszClassName: className,
	}
	procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))

	ownerTitle, _ := syscall.UTF16PtrFromString("TXP_S102_OWNER")
	owner, _, err := procCreateWindowEx.Call(
		0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(ownerTitle)),
		0, 0, 0, 0, 0, hwndMessage, 0, hInst, 0,
	)
	if owner == 0 {
		rw.initErr = err
		close(rw.initDone)
		return
	}
	rw.OwnerHWND = owner

	mainTitle, _ := syscall.UTF16PtrFromString("TXP S1-02 Isolated Receiver")
	mainHWND, _, err := procCreateWindowEx.Call(
		0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(mainTitle)),
		wsOverlappedWindow, 80, 80, 480, 320, 0, 0, hInst, 0,
	)
	if mainHWND == 0 {
		procDestroyWindow.Call(owner)
		rw.initErr = err
		close(rw.initDone)
		return
	}
	rw.MainHWND = mainHWND

	otherTitle, _ := syscall.UTF16PtrFromString("TXP S1-02 Secondary Window")
	otherHWND, _, _ := procCreateWindowEx.Call(
		0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(otherTitle)),
		wsOverlappedWindow, 580, 80, 240, 160, 0, 0, hInst, 0,
	)
	rw.OtherHWND = otherHWND

	editClass, _ := syscall.UTF16PtrFromString("EDIT")
	style := uintptr(wsChild | wsVisible | wsBorder | wsVScroll | esMultiline | esAutoVScroll | esWantReturn)
	rw.FieldA, _, _ = procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(editClass)), 0, style, 12, 12, 440, 120, mainHWND, 101, hInst, 0)
	rw.FieldB, _, _ = procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(editClass)), 0, style, 12, 144, 440, 120, mainHWND, 102, hInst, 0)

	subProc := syscall.NewCallback(editSubclassProc)
	receiverRegMu.Lock()
	receiverMap[mainHWND] = rw
	receiverMap[owner] = rw
	editSubMap[rw.FieldA] = rw
	editSubMap[rw.FieldB] = rw
	receiverRegMu.Unlock()

	rw.origEditProcA, _, _ = procSetWindowLongPtr.Call(rw.FieldA, gwlpWndProc, subProc)
	rw.origEditProcB, _, _ = procSetWindowLongPtr.Call(rw.FieldB, gwlpWndProc, subProc)

	close(rw.initDone)

	var msg winMsg
	for {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}

	receiverRegMu.Lock()
	delete(receiverMap, mainHWND)
	delete(receiverMap, owner)
	delete(editSubMap, rw.FieldA)
	delete(editSubMap, rw.FieldB)
	receiverRegMu.Unlock()
}

func receiverWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	receiverRegMu.Lock()
	rw := receiverMap[hwnd]
	receiverRegMu.Unlock()

	switch msg {
	case wmRunAction:
		if rw != nil {
			for {
				select {
				case fn := <-rw.actions:
					fn()
				default:
					return 0
				}
			}
		}
		return 0
	case wmClose:
		if rw != nil && hwnd == rw.MainHWND {
			if rw.OtherHWND != 0 {
				procDestroyWindow.Call(rw.OtherHWND)
			}
			if rw.OwnerHWND != 0 {
				procDestroyWindow.Call(rw.OwnerHWND)
			}
			procDestroyWindow.Call(rw.MainHWND)
			user32.NewProc("PostQuitMessage").Call(0)
			return 0
		}
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wParam, lParam)
	return r
}

func editSubclassProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	receiverRegMu.Lock()
	rw := editSubMap[hwnd]
	receiverRegMu.Unlock()

	if rw == nil {
		r, _, _ := procDefWindowProc.Call(hwnd, msg, wParam, lParam)
		return r
	}
	orig := rw.origEditProcA
	if hwnd == rw.FieldB {
		orig = rw.origEditProcB
	}
	if msg == wmPaste {
		rw.pasteCount.Add(1)
		if d := time.Duration(rw.pasteReadDelay.Load()); d > 0 {
			time.Sleep(d)
		}
	}
	r, _, _ := procCallWindowProc.Call(orig, hwnd, msg, wParam, lParam)
	return r
}

// DelayedClipboardSource publishes delayed-rendered CF_UNICODETEXT on a separate Win32 thread
// so CaptureSnapshot can be tested against real WM_RENDERFORMAT delays.
type DelayedClipboardSource struct {
	hwnd      uintptr
	renderLag time.Duration
	text      string
	closed    chan struct{}
	ready     chan error
}

var (
	delayedMu  sync.Mutex
	delayedMap = map[uintptr]*DelayedClipboardSource{}
)

func StartDelayedClipboardSource(text string, renderLag time.Duration) (*DelayedClipboardSource, error) {
	ds := &DelayedClipboardSource{
		text:      text,
		renderLag: renderLag,
		closed:    make(chan struct{}),
		ready:     make(chan error, 1),
	}
	go ds.run()
	if err := <-ds.ready; err != nil {
		return nil, err
	}
	return ds, nil
}

func (ds *DelayedClipboardSource) Close() {
	if ds.hwnd != 0 {
		procPostMessage.Call(ds.hwnd, wmClose, 0, 0)
	}
	<-ds.closed
}

func (ds *DelayedClipboardSource) run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(ds.closed)

	hInst, _, _ := procGetModuleHandle.Call(0)
	cls, _ := syscall.UTF16PtrFromString("TXPS102DelayedSource")
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(delayedWndProc),
		HInstance:     hInst,
		LpszClassName: cls,
	}
	procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, hInst, 0)
	if hwnd == 0 {
		ds.ready <- err
		return
	}
	ds.hwnd = hwnd
	delayedMu.Lock()
	delayedMap[hwnd] = ds
	delayedMu.Unlock()

	if r, _, _ := procOpenClipboard.Call(hwnd); r == 0 {
		procDestroyWindow.Call(hwnd)
		ds.ready <- errors.New("OpenClipboard failed in delayed source")
		return
	}
	procEmptyClipboard.Call()
	procSetClipboardData.Call(cfUnicodeText, 0) // Delayed rendering!
	procCloseClipboard.Call()
	ds.ready <- nil

	var msg winMsg
	for {
		ret, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}

	delayedMu.Lock()
	delete(delayedMap, hwnd)
	delayedMu.Unlock()
}

func delayedWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	delayedMu.Lock()
	ds := delayedMap[hwnd]
	delayedMu.Unlock()

	switch msg {
	case wmRenderFmt:
		if ds != nil && wParam == cfUnicodeText {
			if ds.renderLag > 0 {
				time.Sleep(ds.renderLag)
			}
			_ = setUnicodeTextLocked(ds.text)
			return 0
		}
	case wmClose:
		procDestroyWindow.Call(hwnd)
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wParam, lParam)
	return r
}
