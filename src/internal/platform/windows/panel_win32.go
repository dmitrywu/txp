//go:build windows

package windows

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"txp/internal/core"
)

var (
	shcore                    = windows.NewLazySystemDLL("shcore.dll")
	shell32                   = windows.NewLazySystemDLL("shell32.dll")
	procEnumMonitors          = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW       = user32.NewProc("GetMonitorInfoW")
	procGetDpiForMonitor      = shcore.NewProc("GetDpiForMonitor")
	procGetWindowLongPtrW     = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW     = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW       = user32.NewProc("CallWindowProcW")
	procSetWindowPos          = user32.NewProc("SetWindowPos")
	procShowWindow            = user32.NewProc("ShowWindow")
	procSetForegroundWin      = user32.NewProc("SetForegroundWindow")
	procGetForegroundWin      = user32.NewProc("GetForegroundWindow")
	procAllowSetForegroundWin = user32.NewProc("AllowSetForegroundWindow")
	procFindWindowW           = user32.NewProc("FindWindowW")
	procWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procShellExecuteW         = shell32.NewProc("ShellExecuteW")
)

const (
	gwlExStyle      = ^uintptr(19) // -20
	gwlpWndProc     = ^uintptr(3)  // -4
	wsExNoActivate  = 0x08000000
	wsExTopmost     = 0x00000008
	swShowNoAct     = 4
	hwndTopmost     = ^uintptr(0) // -1
	hwndNoTopmost   = ^uintptr(1) // -2
	swpNoMove       = 0x0002
	swpNoSize       = 0x0001
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020
	wmMouseActivate = 0x0021
	maNoActivate    = 3
)

type winRect struct{ Left, Top, Right, Bottom int32 }

type monitorInfoExW struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
	SzDevice  [32]uint16
}

var (
	monitorWorkMutex    sync.Mutex
	monitorWorkResults  []core.MonitorRect
	monitorWorkCallback = windows.NewCallback(collectMonitorWorkArea)
)

// MonitorWorkAreas returns logical DIP work areas for all connected displays.
func MonitorWorkAreas() []core.MonitorRect {
	// EnumDisplayMonitors invokes its callback synchronously. Serialize only
	// the result collection so every call can reuse the same callback slot.
	monitorWorkMutex.Lock()
	defer monitorWorkMutex.Unlock()
	procEnumMonitors.Call(0, 0, monitorWorkCallback, 0)
	out := monitorWorkResults
	monitorWorkResults = nil
	return out
}

func collectMonitorWorkArea(hMon, _, _, _ uintptr) uintptr {
	var mi monitorInfoExW
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return 1
	}
	var dx, dy uint32
	if procGetDpiForMonitor.Find() == nil {
		procGetDpiForMonitor.Call(hMon, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy)))
	}
	if dx == 0 {
		dx = 96
	}
	scale := float64(dx) / 96.0
	name := syscall.UTF16ToString(mi.SzDevice[:])
	if name == "" {
		name = fmt.Sprintf("mon-%d", len(monitorWorkResults))
	}
	monitorWorkResults = append(monitorWorkResults, core.MonitorRect{
		ID:     name,
		Left:   float64(mi.RcWork.Left) / scale,
		Top:    float64(mi.RcWork.Top) / scale,
		Right:  float64(mi.RcWork.Right) / scale,
		Bottom: float64(mi.RcWork.Bottom) / scale,
	})
	return 1
}

type panelSubclassState struct {
	origProc  uintptr
	focusless bool
}

var (
	panelSubMu  sync.Mutex
	panelSubMap = map[uintptr]*panelSubclassState{}
	panelSubCB  = windows.NewCallback(panelMouseActivateProc)
)

func panelMouseActivateProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	panelSubMu.Lock()
	st := panelSubMap[hwnd]
	focusless := st != nil && st.focusless
	orig := uintptr(0)
	if st != nil {
		orig = st.origProc
	}
	panelSubMu.Unlock()

	if msg == wmMouseActivate && focusless {
		return maNoActivate
	}
	if orig != 0 {
		r, _, _ := procCallWindowProcW.Call(orig, hwnd, msg, wParam, lParam)
		return r
	}
	return 0
}

// FindWindowByTitle locates an owned top-level HWND by exact window title. A
// matching title from another TXP process must never receive our style changes.
func FindWindowByTitle(title string) uintptr {
	ptr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return 0
	}
	hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(ptr)))
	var pid uint32
	if hwnd == 0 {
		return 0
	}
	procWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != uint32(os.Getpid()) {
		return 0
	}
	return hwnd
}

// ConfigurePanelWindow applies or clears WS_EX_NOACTIVATE / WS_EX_TOPMOST and WM_MOUSEACTIVATE
// subclassing so working panels never steal keyboard focus when clicked.
func ConfigurePanelWindow(hwnd uintptr, focusless, alwaysOnTop bool) {
	if hwnd == 0 {
		return
	}
	ex, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
	if focusless {
		ex |= wsExNoActivate
	} else {
		ex &^= wsExNoActivate
	}
	zOrder := hwndNoTopmost
	if alwaysOnTop {
		ex |= wsExTopmost
		zOrder = hwndTopmost
	} else {
		ex &^= wsExTopmost
	}
	procSetWindowLongPtrW.Call(hwnd, gwlExStyle, ex)
	flags := swpNoMove | swpNoSize | swpFrameChanged
	if focusless {
		flags |= swpNoActivate
	}
	procSetWindowPos.Call(hwnd, zOrder, 0, 0, 0, 0, uintptr(flags))
	if !focusless {
		procShowWindow.Call(hwnd, 5) // SW_SHOW
		procSetForegroundWin.Call(hwnd)
	}

	panelSubMu.Lock()
	st, ok := panelSubMap[hwnd]
	if !ok {
		orig, _, _ := procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, panelSubCB)
		st = &panelSubclassState{origProc: orig}
		panelSubMap[hwnd] = st
	}
	st.focusless = focusless
	panelSubMu.Unlock()
}

// ShowNoActivate shows a panel window without transferring foreground focus.
func ShowNoActivate(hwnd uintptr) {
	if hwnd != 0 {
		procShowWindow.Call(hwnd, swShowNoAct)
	}
}

// BringWindowToForeground attempts to focus and raise hwnd cleanly.
func BringWindowToForeground(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	procShowWindow.Call(hwnd, 5) // SW_SHOW
	procSetForegroundWin.Call(hwnd)
	fg, _, _ := procGetForegroundWin.Call()
	return fg == hwnd
}

// AllowSetForeground lets another process receive foreground activation immediately.
func AllowSetForeground(pid uint32) {
	if pid == 0 {
		procAllowSetForegroundWin.Call(^uintptr(0)) // ASFW_ANY
		return
	}
	procAllowSetForegroundWin.Call(uintptr(pid))
}

// OpenInExternalEditor opens a local prompt file in the user's associated editor via ShellExecuteW.
func OpenInExternalEditor(localPath string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	filePtr, err := windows.UTF16PtrFromString(localPath)
	if err != nil {
		return err
	}
	ret, _, callErr := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(filePtr)), 0, 0, 1)
	if ret <= 32 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return fmt.Errorf("ShellExecuteW failed with code %d", ret)
	}
	return nil
}
