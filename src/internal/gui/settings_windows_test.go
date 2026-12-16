package gui

import (
	"errors"
	"runtime"
	"testing"

	"txp/internal/app"
)

func TestNativeSettingsDraftAndApply(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	initial := app.DefaultPreferences()
	initial.Hotkey = "Ctrl+F3"
	initial.Theme = "light"
	initial.Profile = "custom"
	initial.AutoExpand = false
	initial.Submit = true
	initial.AutoStart = true
	initial.RunAsAdministrator = true
	initial.Stats = true
	initial.Settings = app.Placement{X: 80, Y: 90, Width: 530, Height: 375}
	var applied []app.Preferences
	var applyErr error
	s, err := createSettingsWindow(initial, func(p app.Preferences) error {
		applied = append(applied, p)
		return applyErr
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if settingsCurrent == s {
			editorDestroyWindow.Call(uintptr(s.hwnd))
		}
	}()

	if !HandleSettingsMessage(s.defaults, WM_KEYDOWN, VK_RETURN, 0) {
		t.Fatal("Enter on the Defaults button went unhandled")
	}
	defaults := app.DefaultPreferences()
	reset := initial
	reset.Hotkey = defaults.Hotkey
	reset.AutoExpand = defaults.AutoExpand
	reset.Submit = defaults.Submit
	reset.AutoStart = defaults.AutoStart
	reset.RunAsAdministrator = defaults.RunAsAdministrator
	if draft, err := s.draft(); err != nil || draft != reset || len(applied) != 0 {
		t.Fatalf("defaults changed saved preferences or produced the wrong draft: %+v, %v", draft, err)
	}

	editorSetControlText(s.hotkey, "not a hotkey")
	if err := s.applyDraft(); err == nil || len(applied) != 0 {
		t.Fatal("an invalid hotkey reached the settings callback")
	}

	draft := reset
	draft.Hotkey = "  alt + ctrl + p "
	draft.Submit = true
	draft.AutoStart = true
	draft.RunAsAdministrator = true
	if err := s.setDraft(draft); err != nil {
		t.Fatal(err)
	}
	applyErr = errors.New("hotkey already registered")
	if err := s.applyDraft(); !errors.Is(err, applyErr) || s.saved != initial {
		t.Fatalf("failed apply changed the saved snapshot: %+v, %v", s.saved, err)
	}
	if got, err := s.draft(); got != draft || err != nil {
		t.Fatalf("failed apply discarded draft: %+v, %v", got, err)
	}

	applyErr = nil
	if !HandleSettingsMessage(s.applyButton, WM_KEYDOWN, VK_RETURN, 0) {
		t.Fatal("Enter on the Apply button went unhandled")
	}
	draft.Hotkey = "Ctrl+Alt+P"
	if got, err := s.draft(); got != draft || err != nil || s.saved != draft || len(applied) != 2 || applied[1] != draft {
		t.Fatalf("apply did not retain the canonical draft: %+v, %v, calls=%+v", got, err, applied)
	}
	editorSetControlText(s.hotkey, "Ctrl+F4")
	if !HandleSettingsMessage(s.cancel, WM_KEYDOWN, VK_RETURN, 0) || settingsCurrent != nil || len(applied) != 2 {
		t.Fatal("Cancel failed to discard the pending edit and close the window")
	}
}
