package windows

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

const (
	ModAlt      uint32 = 0x0001
	ModControl  uint32 = 0x0002
	ModShift    uint32 = 0x0004
	ModWin      uint32 = 0x0008
	ModNoRepeat uint32 = 0x4000
)

var ErrInvalidHotkey = errors.New("invalid hotkey syntax")

// ParseHotkey parses canonical hotkey strings such as "Alt+Space", "Ctrl+Alt+P", "Ctrl+Shift+1".
func ParseHotkey(spec string) (mods uint32, vk uint32, canonical string, err error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return 0, 0, "", ErrInvalidHotkey
	}
	parts := strings.Split(spec, "+")
	var hasCtrl, hasAlt, hasShift, hasWin bool
	var keyPart string
	for i, raw := range parts {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return 0, 0, "", ErrInvalidHotkey
		}
		if i < len(parts)-1 {
			switch strings.ToLower(tok) {
			case "ctrl", "control":
				hasCtrl = true
			case "alt":
				hasAlt = true
			case "shift":
				hasShift = true
			case "win", "super":
				hasWin = true
			default:
				return 0, 0, "", fmt.Errorf("%w: unknown modifier %q", ErrInvalidHotkey, tok)
			}
		} else {
			keyPart = tok
		}
	}
	if !hasCtrl && !hasAlt && !hasShift && !hasWin {
		return 0, 0, "", fmt.Errorf("%w: global hotkey requires at least one modifier", ErrInvalidHotkey)
	}

	var keyCanon string
	switch strings.ToLower(keyPart) {
	case "space":
		vk = 0x20
		keyCanon = "Space"
	case "tab":
		vk = 0x09
		keyCanon = "Tab"
	case "enter", "return":
		vk = 0x0D
		keyCanon = "Enter"
	default:
		up := strings.ToUpper(keyPart)
		if len(up) == 1 && ((up[0] >= 'A' && up[0] <= 'Z') || (up[0] >= '0' && up[0] <= '9')) {
			vk = uint32(up[0])
			keyCanon = up
		} else if strings.HasPrefix(up, "F") && len(up) >= 2 && len(up) <= 3 {
			if fnum, scanErr := strconv.Atoi(up[1:]); scanErr == nil && fnum >= 1 && fnum <= 12 {
				vk = uint32(0x70 + fnum - 1)
				keyCanon = fmt.Sprintf("F%d", fnum)
			}
		}
	}
	if vk == 0 {
		return 0, 0, "", fmt.Errorf("%w: unsupported key %q", ErrInvalidHotkey, keyPart)
	}

	var canon []string
	if hasCtrl {
		mods |= ModControl
		canon = append(canon, "Ctrl")
	}
	if hasAlt {
		mods |= ModAlt
		canon = append(canon, "Alt")
	}
	if hasShift {
		mods |= ModShift
		canon = append(canon, "Shift")
	}
	if hasWin {
		mods |= ModWin
		canon = append(canon, "Win")
	}
	canon = append(canon, keyCanon)
	return mods, vk, strings.Join(canon, "+"), nil
}

type registeredHotkey struct {
	id   int
	spec string
	mods uint32
	vk   uint32
}

// HotKeyManager registers global hotkeys via Win32 RegisterHotKey on a specific HWND
// with safe rollback: if a new hotkey conflicts, the previous hotkey is preserved.
type HotKeyManager struct {
	mu         sync.Mutex
	hwnd       uintptr
	byName     map[string]registeredHotkey
	nextID     int
	register   func(id int, mods, vk uint32) error
	unregister func(id int) error
	retired    map[int]bool // failed cleanup is retried at shutdown; never reuse an active ID
}

// RegisterOrSwap validates and registers a named hotkey. A new combination is
// acquired with a fresh ID before the previous registration is released, so a
// conflict cannot remove the user's working shortcut. Successful swaps return
// a new ID, including a later swap back to the original combination.
func (m *HotKeyManager) RegisterOrSwap(name, spec string) (int, string, error) {
	mods, vk, canon, err := ParseHotkey(spec)
	if err != nil {
		return 0, "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hwnd == 0 {
		return 0, "", errors.New("missing hotkey owner window")
	}
	prev, hadPrev := m.byName[name]
	if hadPrev && prev.mods == mods && prev.vk == vk {
		return prev.id, prev.spec, nil
	}
	for other, existing := range m.byName {
		if other != name && existing.mods == mods && existing.vk == vk {
			return 0, "", fmt.Errorf("RegisterHotKey(%s): already assigned to %s", canon, other)
		}
	}
	id, err := m.allocateIDLocked()
	if err != nil {
		return 0, "", err
	}
	if err := m.register(id, mods, vk); err != nil {
		return 0, "", fmt.Errorf("RegisterHotKey(%s): %w", canon, err)
	}
	if hadPrev {
		if err := m.unregister(prev.id); err != nil {
			cleanupErr := m.unregister(id)
			if cleanupErr != nil {
				m.retired[id] = true
			}
			return 0, "", fmt.Errorf("UnregisterHotKey(%s): %w", prev.spec, errors.Join(err, cleanupErr))
		}
	}
	m.byName[name] = registeredHotkey{id: id, spec: canon, mods: mods, vk: vk}
	return id, canon, nil
}

// Current returns the actual active registration, useful after settings rollback.
func (m *HotKeyManager) Current(name string) (int, string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.byName[name]
	return current.id, current.spec, ok
}

func (m *HotKeyManager) allocateIDLocked() (int, error) {
	const maxApplicationHotkeyID = 0xBFFF
	for attempt := 0; attempt < maxApplicationHotkeyID; attempt++ {
		if m.nextID < 1 || m.nextID > maxApplicationHotkeyID {
			m.nextID = 1
		}
		id := m.nextID
		m.nextID++
		used := m.retired[id]
		for _, key := range m.byName {
			if key.id == id {
				used = true
				break
			}
		}
		if !used {
			return id, nil
		}
	}
	return 0, errors.New("hotkey ID range exhausted")
}

func (m *HotKeyManager) Unregister(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if prev, ok := m.byName[name]; ok {
		if m.hwnd != 0 {
			_ = m.unregister(prev.id)
		}
		delete(m.byName, name)
	}
}

func (m *HotKeyManager) UnregisterAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.retired {
		if m.unregister(id) == nil {
			delete(m.retired, id)
		}
	}
	for name, prev := range m.byName {
		if m.hwnd != 0 {
			_ = m.unregister(prev.id)
		}
		delete(m.byName, name)
	}
}
