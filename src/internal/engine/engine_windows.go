package engine

import (
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32           = syscall.NewLazyDLL("user32.dll")
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procKeybdEvent   = user32.NewProc("keybd_event")
	procOpenClip     = user32.NewProc("OpenClipboard")
	procCloseClip    = user32.NewProc("CloseClipboard")
	procEmptyClip    = user32.NewProc("EmptyClipboard")
	procSetClipData  = user32.NewProc("SetClipboardData")
	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
)

const (
	VK_BACK         = 0x08
	VK_CONTROL      = 0x11
	VK_RETURN       = 0x0D
	VK_V            = 0x56
	KEYEVENTF_KEYUP = 0x0002
	CF_UNICODETEXT  = 13
	GMEM_MOVEABLE   = 0x0002
)

// SendBackspace эмулирует нажатие клавиши Backspace указанное количество раз
func SendBackspace(count int) {
	for i := 0; i < count; i++ {
		// Key down
		procKeybdEvent.Call(uintptr(VK_BACK), 0, 0, 0)
		// Key up
		procKeybdEvent.Call(uintptr(VK_BACK), 0, uintptr(KEYEVENTF_KEYUP), 0)
		time.Sleep(10 * time.Millisecond)
	}
}

// SendEnter эмулирует нажатие клавиши Enter
func SendEnter() {
	procKeybdEvent.Call(uintptr(VK_RETURN), 0, 0, 0)
	procKeybdEvent.Call(uintptr(VK_RETURN), 0, uintptr(KEYEVENTF_KEYUP), 0)
}

// WriteToClipboard записывает текст в системный буфер обмена Windows в формате UTF-16.
func WriteToClipboard(owner syscall.Handle, text string) bool {
	if owner == 0 {
		return false
	}

	utf16Text, err := syscall.UTF16FromString(text)
	if err != nil {
		return false
	}
	hMem, _, _ := procGlobalAlloc.Call(GMEM_MOVEABLE, uintptr(len(utf16Text)*2))
	if hMem == 0 {
		return false
	}
	defer func() {
		if hMem != 0 {
			procGlobalFree.Call(hMem)
		}
	}()

	pMem, _, _ := procGlobalLock.Call(hMem)
	if pMem == 0 {
		return false
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(pMem)), len(utf16Text))
	copy(dst, utf16Text)
	procGlobalUnlock.Call(hMem)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ret, _, _ := procOpenClip.Call(uintptr(owner))
	if ret == 0 {
		return false
	}
	defer procCloseClip.Call()
	ret, _, _ = procEmptyClip.Call()
	if ret == 0 {
		return false
	}
	ret, _, _ = procSetClipData.Call(uintptr(CF_UNICODETEXT), hMem)
	if ret == 0 {
		return false
	}
	hMem = 0 // Память теперь принадлежит Windows.
	return true
}

// PasteText записывает текст, стирает триггер и отправляет Ctrl+V.
func PasteText(owner syscall.Handle, text string, backspaces int) bool {
	if !WriteToClipboard(owner, text) {
		return false
	}
	SendBackspace(backspaces)

	// Wait slightly for clipboard stability
	time.Sleep(10 * time.Millisecond)

	// Simulate Ctrl+V
	// Ctrl down
	procKeybdEvent.Call(uintptr(VK_CONTROL), 0, 0, 0)
	// V down
	procKeybdEvent.Call(uintptr(VK_V), 0, 0, 0)
	// V up
	procKeybdEvent.Call(uintptr(VK_V), 0, uintptr(KEYEVENTF_KEYUP), 0)
	// Ctrl up
	procKeybdEvent.Call(uintptr(VK_CONTROL), 0, uintptr(KEYEVENTF_KEYUP), 0)
	return true
}
