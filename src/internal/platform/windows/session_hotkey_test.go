package windows

import (
	"errors"
	"testing"
)

func TestParseHotkey_ValidAndInvalid(t *testing.T) {
	mods, vk, canon, err := ParseHotkey("ctrl + alt + p")
	if err != nil || mods != (ModControl|ModAlt) || vk != 'P' || canon != "Ctrl+Alt+P" {
		t.Fatalf("unexpected ParseHotkey result: mods=%d vk=%d canon=%q err=%v", mods, vk, canon, err)
	}
	if _, _, _, err := ParseHotkey("Space"); err == nil {
		t.Fatal("hotkey without modifier must fail")
	}
	if _, _, _, err := ParseHotkey("Alt+UnknownKey"); err == nil {
		t.Fatal("unknown key must fail")
	}
	if _, _, _, err := ParseHotkey("Ctrl+F1x"); err == nil {
		t.Fatal("partially parsed function key must fail")
	}
}

func TestHotkeySwapKeepsPreviousRegistrationOnConflict(t *testing.T) {
	m := newTestHotKeyManager()
	active := map[int]uint32{}
	blocked := uint32(0)
	m.register = func(id int, mods, vk uint32) error {
		if vk == blocked {
			return errors.New("occupied")
		}
		active[id] = vk
		return nil
	}
	m.unregister = func(id int) error { delete(active, id); return nil }
	first, _, err := m.RegisterOrSwap("picker", "Ctrl+P")
	if err != nil {
		t.Fatal(err)
	}
	blocked = 'O'
	if _, _, err := m.RegisterOrSwap("picker", "Ctrl+O"); err == nil {
		t.Fatal("expected conflict")
	}
	if len(active) != 1 || active[first] != 'P' {
		t.Fatal("failed swap removed the previous hotkey")
	}
	blocked = 0
	second, _, err := m.RegisterOrSwap("picker", "Ctrl+O")
	if err != nil || second == first || len(active) != 1 || active[second] != 'O' {
		t.Fatalf("swap: id=%d active=%v err=%v", second, active, err)
	}
	stable, _, err := m.RegisterOrSwap("picker", "Ctrl+O")
	if err != nil || stable != second {
		t.Fatal("unchanged hotkey unnecessarily re-registered")
	}
	if id, spec, ok := m.Current("picker"); !ok || id != second || spec != "Ctrl+O" {
		t.Fatal("Current did not reflect the active registration")
	}
}

func TestHotkeySwapRollsBackNewRegistrationWhenOldReleaseFails(t *testing.T) {
	m := newTestHotKeyManager()
	active := map[int]uint32{}
	m.register = func(id int, mods, vk uint32) error { active[id] = vk; return nil }
	m.unregister = func(id int) error { delete(active, id); return nil }
	first, _, err := m.RegisterOrSwap("picker", "Ctrl+P")
	if err != nil {
		t.Fatal(err)
	}
	m.unregister = func(id int) error {
		if id == first {
			return errors.New("cannot release")
		}
		delete(active, id)
		return nil
	}
	if _, _, err := m.RegisterOrSwap("picker", "Ctrl+O"); err == nil {
		t.Fatal("old-release error was hidden")
	}
	if len(active) != 1 || active[first] != 'P' {
		t.Fatalf("failed swap left an extra registration: %v", active)
	}
	if id, _, ok := m.Current("picker"); !ok || id != first {
		t.Fatal("failed swap replaced the actual active ID")
	}
}

func newTestHotKeyManager() *HotKeyManager {
	return &HotKeyManager{hwnd: 1, byName: make(map[string]registeredHotkey), nextID: 1, retired: make(map[int]bool)}
}
