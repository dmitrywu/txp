//go:build windows

package windows

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procCreateMutexW        = kernel32.NewProc("CreateMutexW")
	procLockFileEx          = kernel32.NewProc("LockFileEx")
	procUnlockFileEx        = kernel32.NewProc("UnlockFileEx")
	procFindWindowExW       = user32.NewProc("FindWindowExW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	procRegisterWinMsg      = user32.NewProc("RegisterWindowMessageW")
)

const (
	LegacyMutexName    = `Global\TXP_TextExpander_Mutex_v2`
	LegacySentinelName = "TXP_SENTINEL_v2"

	errAlreadyExists                = syscall.Errno(183)
	lockfileExclusiveLock           = 0x00000002
	lockfileFailImmediately         = 0x00000001
	hwndMessage                     = ^uintptr(2)
	wmClose                         = 0x0010
	WMCopyData                      = 0x004A
	CopyDataMagic           uintptr = 0x54585032 // "TXP2"
	CopyReplyOK             uintptr = 1
	CopyReplyMismatch       uintptr = 2
)

type CopyDataStruct struct {
	DwData uintptr
	CbData uint32
	LpData uintptr
}

var (
	ErrLibraryLocked  = errors.New("library is already locked by another TXP instance")
	ErrAlreadyRunning = errors.New("TXP instance is already running")
)

// LibraryLock holds a real OS-level exclusive lock on data/txp.lock.
// A leftover file on disk after a crash does NOT block startup unless an active OS lock is held.
type LibraryLock struct {
	handle windows.Handle
	path   string
}

func AcquireLibraryLock(lockPath string) (*LibraryLock, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return nil, err
	}
	p16, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p16,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	var ov windows.Overlapped
	r, _, callErr := procLockFileEx.Call(
		uintptr(h),
		lockfileExclusiveLock|lockfileFailImmediately,
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ov)),
	)
	if r == 0 {
		_ = windows.CloseHandle(h)
		if callErr == windows.ERROR_LOCK_VIOLATION {
			return nil, ErrLibraryLocked
		}
		return nil, callErr
	}
	return &LibraryLock{handle: h, path: lockPath}, nil
}

func (l *LibraryLock) Release() error {
	if l == nil || l.handle == 0 || l.handle == windows.InvalidHandle {
		return nil
	}
	var ov windows.Overlapped
	procUnlockFileEx.Call(uintptr(l.handle), 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	err := windows.CloseHandle(l.handle)
	l.handle = 0
	return err
}

// InstanceGuard maintains session single-instance mutex compatibility with legacy TXP.
type InstanceGuard struct {
	mutex windows.Handle
}

func AcquireInstanceMutex(name string) (*InstanceGuard, error) {
	if name == "" {
		name = LegacyMutexName
	}
	p16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(p16)))
	if h == 0 {
		return nil, callErr
	}
	if callErr == errAlreadyExists {
		_ = windows.CloseHandle(windows.Handle(h))
		return nil, ErrAlreadyRunning
	}
	return &InstanceGuard{mutex: windows.Handle(h)}, nil
}

func (g *InstanceGuard) Release() {
	if g != nil && g.mutex != 0 {
		_ = windows.CloseHandle(g.mutex)
		g.mutex = 0
	}
}

// FindLegacySentinel finds the existing TXP_SENTINEL_v2 message-only window.
func FindLegacySentinel() uintptr {
	title, _ := windows.UTF16PtrFromString(LegacySentinelName)
	hwnd, _, _ := procFindWindowExW.Call(hwndMessage, 0, 0, uintptr(unsafe.Pointer(title)))
	return hwnd
}

// SignalExistingInstance posts Show/Quit message to an already running instance without network IPC.
func SignalExistingInstance(msg uintptr) bool {
	hwnd := FindLegacySentinel()
	if hwnd == 0 {
		return false
	}
	r, _, _ := procPostMessageW.Call(hwnd, msg, 0, 0)
	return r != 0
}

// RegisterTaskbarCreated returns the Windows TaskbarCreated broadcast message ID.
func RegisterTaskbarCreated() uint32 {
	name, _ := windows.UTF16PtrFromString("TaskbarCreated")
	id, _, _ := procRegisterWinMsg.Call(uintptr(unsafe.Pointer(name)))
	return uint32(id)
}

// EncodeInstanceCommand encodes a single-instance IPC command and active library path.
func EncodeInstanceCommand(cmd, libPath string) []byte {
	cleanCmd := strings.ReplaceAll(strings.TrimSpace(cmd), "\n", " ")
	cleanPath := strings.ReplaceAll(strings.TrimSpace(libPath), "\n", " ")
	return []byte(cleanCmd + "\n" + cleanPath)
}

// DecodeInstanceCommand decodes an instance IPC payload sent via WM_COPYDATA.
func DecodeInstanceCommand(payload []byte) (cmd, libPath string, ok bool) {
	if len(payload) == 0 || len(payload) > 32768 {
		return "", "", false
	}
	c, p, found := strings.Cut(string(payload), "\n")
	if !found || strings.TrimSpace(c) == "" {
		return "", "", false
	}
	return strings.TrimSpace(c), strings.TrimSpace(p), true
}

// SendInstanceCommand synchronously delivers a limited command and library path to TXP_SENTINEL_v2.
func SendInstanceCommand(cmd, libPath string) (uintptr, bool) {
	hwnd := FindLegacySentinel()
	if hwnd == 0 {
		return 0, false
	}
	payload := EncodeInstanceCommand(cmd, libPath)
	cds := CopyDataStruct{
		DwData: CopyDataMagic,
		CbData: uint32(len(payload)),
		LpData: uintptr(unsafe.Pointer(&payload[0])),
	}
	// A hung first instance must not hang every later launch indefinitely.
	const smtoBlockAbortIfHung = 0x0001 | 0x0002
	var reply uintptr
	ret, _, _ := procSendMessageTimeoutW.Call(hwnd, WMCopyData, 0, uintptr(unsafe.Pointer(&cds)), smtoBlockAbortIfHung, 1500, uintptr(unsafe.Pointer(&reply)))
	runtime.KeepAlive(payload)
	runtime.KeepAlive(cds)
	if ret == 0 {
		return 0, false
	}
	return reply, true
}

// ShowErrorMessageBox displays a non-silent OS error dialog for GUI launch errors.
func ShowErrorMessageBox(title, body string) {
	t16, _ := windows.UTF16PtrFromString(title)
	b16, _ := windows.UTF16PtrFromString(body)
	const mbOKIconError = 0x00000010
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(b16)), uintptr(unsafe.Pointer(t16)), mbOKIconError)
}
