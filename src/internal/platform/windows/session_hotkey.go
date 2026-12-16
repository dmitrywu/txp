//go:build windows

package windows

import (
	"errors"

	"golang.org/x/sys/windows"
)

var (
	wtsapi32                 = windows.NewLazySystemDLL("wtsapi32.dll")
	procRegisterHotKey       = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey     = user32.NewProc("UnregisterHotKey")
	procWTSRegisterSession   = wtsapi32.NewProc("WTSRegisterSessionNotification")
	procWTSUnregisterSession = wtsapi32.NewProc("WTSUnregisterSessionNotification")
)

const (
	WMHotKey          = 0x0312
	WMWTSSession      = 0x02B1
	WMPowerBroadcast  = 0x0218
	WTSSessionLock    = 0x7
	WTSSessionUnlock  = 0x8
	PBTAPMSuspend     = 0x0004
	NotifyForThisSess = 0
)

func NewHotKeyManager(hwnd uintptr) *HotKeyManager {
	return &HotKeyManager{
		hwnd: hwnd, byName: make(map[string]registeredHotkey), nextID: 1,
		retired: make(map[int]bool),
		register: func(id int, mods, vk uint32) error {
			r, _, err := procRegisterHotKey.Call(hwnd, uintptr(id), uintptr(mods|ModNoRepeat), uintptr(vk))
			if r != 0 {
				return nil
			}
			if err != nil && err != windows.Errno(0) {
				return err
			}
			return errors.New("RegisterHotKey failed")
		},
		unregister: func(id int) error {
			r, _, err := procUnregisterHotKey.Call(hwnd, uintptr(id))
			if r != 0 {
				return nil
			}
			if err != nil && err != windows.Errno(0) {
				return err
			}
			return errors.New("UnregisterHotKey failed")
		},
	}
}

// RegisterSessionNotifications enables WM_WTSSESSION_CHANGE on hwnd for lock/unlock detection.
func RegisterSessionNotifications(hwnd uintptr) bool {
	if hwnd == 0 || procWTSRegisterSession.Find() != nil {
		return false
	}
	r, _, _ := procWTSRegisterSession.Call(hwnd, NotifyForThisSess)
	return r != 0
}

func UnregisterSessionNotifications(hwnd uintptr) {
	if hwnd != 0 && procWTSUnregisterSession.Find() == nil {
		procWTSUnregisterSession.Call(hwnd)
	}
}
