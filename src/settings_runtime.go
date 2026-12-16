package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/windows/registry"

	"txp/internal/app"
	"txp/internal/gui"
	winplat "txp/internal/platform/windows"
)

const startupKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

type startupValue struct {
	text string
	kind uint32
}

func (v startupValue) exists() bool { return v.kind != 0 }

func readStartupValue(key registry.Key) (startupValue, error) {
	text, kind, err := key.GetStringValue("TXP")
	if errors.Is(err, registry.ErrNotExist) {
		return startupValue{}, nil
	}
	return startupValue{text: text, kind: kind}, err
}

func writeStartupValue(key registry.Key, value startupValue) error {
	switch value.kind {
	case 0:
		err := key.DeleteValue("TXP")
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	case registry.SZ:
		return key.SetStringValue("TXP", value.text)
	case registry.EXPAND_SZ:
		return key.SetExpandStringValue("TXP", value.text)
	default:
		return errors.New("неподдерживаемая запись автозапуска")
	}
}

// stageStartup applies the requested change and offers a guarded rollback.
func stageStartup(enabled bool, exe, explicitLibrary string) (func() error, error) {
	changed := gui.IsAutoStartEnabled() != enabled
	if !changed {
		return func() error { return nil }, nil
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, startupKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return nil, err
	}
	defer key.Close()
	before, err := readStartupValue(key)
	if err != nil {
		return nil, err
	}
	if !enabled && !gui.IsAutoStartEnabled() {
		return nil, errors.New("запись автозапуска изменилась во время применения")
	}
	var after startupValue
	if enabled {
		command := syscall.EscapeArg(exe)
		if explicitLibrary != "" {
			command += " -- " + syscall.EscapeArg(explicitLibrary)
		}
		after = startupValue{text: command, kind: registry.SZ}
	}
	if err := writeStartupValue(key, after); err != nil {
		return nil, err
	}
	return func() error {
		key, err := registry.OpenKey(registry.CURRENT_USER, startupKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer key.Close()
		current, err := readStartupValue(key)
		if err != nil {
			return err
		}
		if current != after {
			return errors.New("запись автозапуска изменилась, откат не применён")
		}
		return writeStartupValue(key, before)
	}, nil
}

func applySettingsDraft(prefs, draft app.Preferences, changeStartup bool, save func(app.Preferences) error,
	exe, explicitLibrary string, hotkeys *winplat.HotKeyManager) (app.Preferences, error) {
	_, _, hotkey, err := winplat.ParseHotkey(draft.Hotkey)
	if err != nil {
		return prefs, err
	}
	pickerChanged := hotkey != prefs.Hotkey
	previousID, previousSpec, hadPrevious := hotkeys.Current("picker")
	rollbackHotkey := func() error {
		if !pickerChanged {
			return nil
		}
		if !hadPrevious {
			hotkeys.Unregister("picker")
			return nil
		}
		_, _, err := hotkeys.RegisterOrSwap("picker", previousSpec)
		return err
	}
	if pickerChanged {
		id, _, err := hotkeys.RegisterOrSwap("picker", hotkey)
		if err != nil {
			return prefs, fmt.Errorf("сочетание %s недоступно: %w", hotkey, err)
		}
		// In the common case of an unchanged registry ID there is no swap.
		pickerChanged = id != previousID || !hadPrevious
	}

	rollbackStartup := func() error { return nil }
	if changeStartup {
		rollbackStartup, err = stageStartup(draft.AutoStart, exe, explicitLibrary)
		if err != nil {
			return prefs, errors.Join(fmt.Errorf("автозапуск: %w", err), rollbackHotkey())
		}
	}
	next := prefs
	next.Hotkey, next.AutoExpand, next.Submit = hotkey, draft.AutoExpand, draft.Submit
	next.AutoStart, next.RunAsAdministrator = gui.IsAutoStartEnabled(), draft.RunAsAdministrator
	if err := save(next); err != nil {
		return prefs, errors.Join(fmt.Errorf("настройки INI: %w", err), rollbackStartup(), rollbackHotkey())
	}
	return next, nil
}

var (
	consoleKernel = syscall.NewLazyDLL("kernel32.dll")
	attachConsole = consoleKernel.NewProc("AttachConsole")
	getStdHandle  = consoleKernel.NewProc("GetStdHandle")
)

// attachOutput gives a GUI-subsystem executable normal CLI output when it is
// launched by a console. Inherited pipes or file redirection take precedence.
func attachOutput() {
	stdout := os.Stdout.Fd()
	stderr := os.Stderr.Fd()
	bad := func(fd uintptr) bool { return fd == 0 || fd == ^uintptr(0) }
	if !bad(stdout) && !bad(stderr) {
		return
	}
	if attached, _, _ := attachConsole.Call(uintptr(uint32(0xffffffff))); attached == 0 {
		return
	}
	if bad(stdout) {
		if handle, _, _ := getStdHandle.Call(uintptr(uint32(0xfffffff5))); !bad(handle) {
			os.Stdout = os.NewFile(handle, "/dev/stdout")
		}
	}
	if bad(stderr) {
		if handle, _, _ := getStdHandle.Call(uintptr(uint32(0xfffffff4))); !bad(handle) {
			os.Stderr = os.NewFile(handle, "/dev/stderr")
		}
	}
}
