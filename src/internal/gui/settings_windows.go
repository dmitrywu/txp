package gui

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"txp/internal/app"
	winplat "txp/internal/platform/windows"
)

const (
	settingsTitle = "TXP — Настройки"

	settingsHotkeyID   = 401
	settingsAutoExpand = 402
	settingsSubmit     = 403
	settingsAutoStart  = 404
	settingsRunAsAdmin = 405
	settingsDefaults   = 406
	settingsOK         = 407
	settingsCancel     = 408
	settingsApply      = 409

	settingsHotkeyLimit = 64
	settingsTabStop     = 0x00010000
	settingsCheck       = 0x00F1 // BM_SETCHECK
	settingsEditChange  = 0x0300 // EN_CHANGE
)

var (
	settingsCurrent    *settingsWindow
	settingsClassReady bool
)

type settingsWindow struct {
	hwnd, hotkey, autoExpand, submit, autoStart, runAsAdmin syscall.Handle
	defaults, ok, cancel, applyButton, status               syscall.Handle
	saved                                                   app.Preferences
	apply                                                   func(app.Preferences) error
	closing                                                 bool
}

// OpenSettingsWindow opens or activates the existing settings draft on the UI thread.
func OpenSettingsWindow(prefs app.Preferences, apply func(app.Preferences) error) error {
	if settingsCurrent != nil {
		procShowWindow.Call(uintptr(settingsCurrent.hwnd), 9) // SW_RESTORE
		procSetForeground.Call(uintptr(settingsCurrent.hwnd))
		return nil
	}
	if apply == nil {
		return errors.New("сохранение настроек недоступно")
	}
	s, err := createSettingsWindow(prefs, apply)
	if err != nil {
		return err
	}
	procShowWindow.Call(uintptr(s.hwnd), SW_SHOW)
	procSetForeground.Call(uintptr(s.hwnd))
	procSetFocus.Call(uintptr(s.hotkey))
	return nil
}

func createSettingsWindow(prefs app.Preferences, apply func(app.Preferences) error) (*settingsWindow, error) {
	instance, _, _ := procGetModuleHandle.Call(0)
	className, _ := syscall.UTF16PtrFromString("TXPSettingsWindow")
	if !settingsClassReady {
		cursor, _, _ := editorLoadCursor.Call(0, 32512) // IDC_ARROW
		wc := WNDCLASSEXW{
			LpfnWndProc:   syscall.NewCallback(settingsWindowProc),
			HInstance:     syscall.Handle(instance),
			HCursor:       syscall.Handle(cursor),
			HbrBackground: 16, // COLOR_BTNFACE + 1
			LpszClassName: className,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if result, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); result == 0 {
			return nil, fmt.Errorf("не удалось зарегистрировать окно настроек: %w", err)
		}
		settingsClassReady = true
	}

	title, _ := syscall.UTF16PtrFromString(settingsTitle)
	const width, height = 532, 375
	screenWidth, _, _ := procGetMetrics.Call(SM_CXSCREEN)
	screenHeight, _, _ := procGetMetrics.Call(SM_CYSCREEN)
	hwnd, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)),
		0x00C80000, // WS_CAPTION | WS_SYSMENU
		uintptr(max(0, (int(screenWidth)-width)/2)), uintptr(max(0, (int(screenHeight)-height)/2)),
		width, height, 0, 0, instance, 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("не удалось открыть окно настроек: %w", err)
	}

	s := &settingsWindow{hwnd: syscall.Handle(hwnd), saved: prefs, apply: apply}
	settingsCurrent = s
	for _, control := range []struct {
		dest                *syscall.Handle
		class, label        string
		style, id           uintptr
		x, y, width, height int
	}{
		{nil, "BUTTON", "Шаблоны", 7 /* BS_GROUPBOX */, 0, 14, 8, 488, 150},
		{nil, "STATIC", "Глобальная клавиша показа шаблонов", 0, 0, 28, 29, 452, 18},
		{&s.hotkey, "EDIT", "", settingsTabStop | WS_BORDER | 0x80 /* ES_AUTOHSCROLL */, settingsHotkeyID, 28, 49, 452, 24},
		{nil, "STATIC", "Например, Ctrl+Alt+P или Alt+Space. Используйте латинские буквы.", 0, 0, 28, 78, 452, 18},
		{&s.autoExpand, "BUTTON", "Автоматически разворачивать триггеры", settingsTabStop | BS_AUTOCHECKBOX, settingsAutoExpand, 28, 99, 452, 24},
		{&s.submit, "BUTTON", "Нажимать Enter после вставки шаблона", settingsTabStop | BS_AUTOCHECKBOX, settingsSubmit, 28, 124, 452, 24},
		{nil, "BUTTON", "Запуск", 7 /* BS_GROUPBOX */, 0, 14, 168, 488, 94},
		{&s.autoStart, "BUTTON", "Запускать вместе с Windows", settingsTabStop | BS_AUTOCHECKBOX, settingsAutoStart, 28, 187, 452, 24},
		{&s.runAsAdmin, "BUTTON", "Запускать от имени администратора", settingsTabStop | BS_AUTOCHECKBOX, settingsRunAsAdmin, 28, 213, 452, 24},
		{nil, "STATIC", "Параметр действует со следующего запуска.", 0, 0, 46, 238, 434, 18},
		{&s.status, "STATIC", "", 0x80 /* SS_NOPREFIX */, 0, 16, 271, 484, 22},
		{&s.defaults, "BUTTON", "По умолчанию", settingsTabStop, settingsDefaults, 14, 302, 130, 28},
		{&s.ok, "BUTTON", "OK", settingsTabStop | 1 /* BS_DEFPUSHBUTTON */, settingsOK, 224, 302, 86, 28},
		{&s.cancel, "BUTTON", "Отмена", settingsTabStop, settingsCancel, 320, 302, 86, 28},
		{&s.applyButton, "BUTTON", "Применить", settingsTabStop, settingsApply, 416, 302, 86, 28},
	} {
		child := editorControl(s.hwnd, control.class, control.label, control.style, control.id)
		if child == 0 {
			editorDestroyWindow.Call(hwnd)
			return nil, errors.New("не удалось создать элемент окна настроек")
		}
		if control.dest != nil {
			*control.dest = child
		}
		editorPlace(child, control.x, control.y, control.width, control.height)
	}
	procSendMessage.Call(uintptr(s.hotkey), editorLimitText, settingsHotkeyLimit, 0)
	if err := s.setDraft(prefs); err != nil {
		editorDestroyWindow.Call(hwnd)
		return nil, err
	}
	s.refreshStatus()
	return s, nil
}

// CanCloseSettingsWindow resolves the current draft before the application exits.
func CanCloseSettingsWindow() bool {
	if settingsCurrent == nil {
		return true
	}
	return settingsCurrent.close(true)
}

// HandleSettingsMessage handles settings navigation before TranslateMessage
// produces characters for the native controls.
func HandleSettingsMessage(hwnd syscall.Handle, msg uint32, wParam, _ uintptr) bool {
	s := settingsCurrent
	if s == nil || msg != WM_KEYDOWN {
		return false
	}
	controls := [...]syscall.Handle{s.hotkey, s.autoExpand, s.submit, s.autoStart, s.runAsAdmin, s.defaults, s.ok, s.cancel, s.applyButton}
	focusedIndex := -1
	if hwnd != s.hwnd {
		for i, child := range controls {
			if hwnd == child {
				focusedIndex = i
				break
			}
		}
		if focusedIndex < 0 {
			return false
		}
	}
	switch wParam {
	case 0x09: // Tab
		step := 1
		if editorKeyPressed(0x10) { // VK_SHIFT
			step = -1
			if focusedIndex < 0 {
				focusedIndex = 0
			}
		}
		next := (focusedIndex + step + len(controls)) % len(controls)
		procSetFocus.Call(uintptr(controls[next]))
	case VK_RETURN:
		id := uintptr(settingsOK)
		switch hwnd {
		case s.defaults:
			id = settingsDefaults
		case s.cancel:
			id = settingsCancel
		case s.applyButton:
			id = settingsApply
		}
		s.command(id, 0)
	case VK_ESCAPE:
		s.close(true)
	default:
		return false
	}
	return true
}

func settingsWindowProc(hwnd syscall.Handle, msg, wParam, lParam uintptr) uintptr {
	if s := settingsCurrent; s != nil && s.hwnd == hwnd {
		switch msg {
		case editorCommand:
			if s.command(wParam&0xffff, (wParam>>16)&0xffff) {
				return 0
			}
		case WM_CLOSE:
			s.close(true)
			return 0
		case editorNCDestroy:
			settingsCurrent = nil
		}
	}
	result, _, _ := procDefWindowProc.Call(uintptr(hwnd), msg, wParam, lParam)
	return result
}

func (s *settingsWindow) command(id, notification uintptr) bool {
	if id == settingsHotkeyID && notification == settingsEditChange {
		s.refreshStatus()
		return true
	}
	if notification != 0 { // BN_CLICKED
		return false
	}
	if s.closing {
		return true
	}
	switch id {
	case settingsAutoExpand, settingsSubmit, settingsAutoStart, settingsRunAsAdmin:
		s.refreshStatus()
	case settingsDefaults:
		if err := s.setDraft(app.DefaultPreferences()); err != nil {
			s.showError(err)
		} else {
			s.refreshStatus()
		}
	case settingsApply, settingsOK:
		s.closing = true
		err := s.applyDraft()
		if err != nil {
			s.showError(err)
		}
		s.closing = false
		if err == nil && id == settingsOK {
			s.close(false)
		}
	case settingsCancel:
		s.close(false)
	default:
		return false
	}
	return true
}

func (s *settingsWindow) close(confirm bool) bool {
	if s.closing {
		return false
	}
	s.closing = true
	defer func() { s.closing = false }()

	if confirm {
		draft, err := s.draft()
		if err != nil {
			s.showError(err)
			return false
		}
		if draft != s.saved {
			procShowWindow.Call(uintptr(s.hwnd), 9) // SW_RESTORE
			procSetForeground.Call(uintptr(s.hwnd))
			switch s.messageBox("Сохранить изменения настроек перед закрытием?", 0x03|0x30|0x200) { // YESNOCANCEL, warning, Cancel by default
			case 6: // IDYES
				if err := s.applyDraft(); err != nil {
					s.showError(err)
					return false
				}
			case 7: // IDNO
			default:
				return false
			}
		}
	}
	ok, _, err := editorDestroyWindow.Call(uintptr(s.hwnd))
	if ok == 0 {
		s.showError(fmt.Errorf("не удалось закрыть окно настроек: %w", err))
	}
	return ok != 0
}

func (s *settingsWindow) setDraft(prefs app.Preferences) error {
	if !editorSetControlText(s.hotkey, prefs.Hotkey) {
		return errors.New("не удалось заполнить поле глобальной клавиши")
	}
	for _, option := range []struct {
		check syscall.Handle
		value bool
	}{
		{s.autoExpand, prefs.AutoExpand}, {s.submit, prefs.Submit},
		{s.autoStart, prefs.AutoStart}, {s.runAsAdmin, prefs.RunAsAdministrator},
	} {
		var check uintptr
		if option.value {
			check = BST_CHECKED
		}
		procSendMessage.Call(uintptr(option.check), settingsCheck, check, 0)
	}
	return nil
}

func (s *settingsWindow) draft() (app.Preferences, error) {
	raw, err := editorReadControl(s.hotkey, settingsHotkeyLimit)
	if err != nil {
		return app.Preferences{}, errors.New("не удалось прочитать глобальную клавишу")
	}
	checked := func(control syscall.Handle) bool {
		state, _, _ := procSendMessage.Call(uintptr(control), BM_GETCHECK, 0, 0)
		return state == BST_CHECKED
	}
	p := s.saved
	p.Hotkey = raw
	p.AutoExpand = checked(s.autoExpand)
	p.Submit = checked(s.submit)
	p.AutoStart = checked(s.autoStart)
	p.RunAsAdministrator = checked(s.runAsAdmin)
	return p, nil
}

func (s *settingsWindow) refreshStatus() {
	if s.status == 0 {
		return
	}
	draft, err := s.draft()
	_, _, _, hotkeyErr := winplat.ParseHotkey(draft.Hotkey)
	message := ""
	switch {
	case err != nil:
		message = err.Error()
	case hotkeyErr != nil:
		message = "Введите сочетание клавиш, например Ctrl+Alt+P."
	case draft != s.saved:
		message = "Есть несохранённые изменения."
	}
	editorSetControlText(s.status, message)
}

func (s *settingsWindow) applyDraft() error {
	p, err := s.draft()
	if err != nil {
		return err
	}
	_, _, canonical, err := winplat.ParseHotkey(p.Hotkey)
	if err != nil {
		return errors.New("проверьте сочетание глобальной клавиши. Пример: Ctrl+Alt+P")
	}
	p.Hotkey = canonical
	if p == s.saved {
		editorSetControlText(s.hotkey, canonical)
		editorSetControlText(s.status, "Изменений нет.")
		return nil
	}
	if err := s.apply(p); err != nil {
		return err
	}
	s.saved = p
	editorSetControlText(s.hotkey, canonical)
	editorSetControlText(s.status, "Настройки сохранены.")
	return nil
}

func (s *settingsWindow) showError(err error) {
	editorSetControlText(s.status, "Действие не выполнено. Изменения остались в форме.")
	s.messageBox(err.Error(), 0x10) // MB_ICONERROR
}

func (s *settingsWindow) messageBox(message string, flags uintptr) uintptr {
	text, _ := syscall.UTF16PtrFromString(strings.ReplaceAll(message, "\x00", ""))
	title, _ := syscall.UTF16PtrFromString(settingsTitle)
	result, _, _ := editorMessageBox.Call(uintptr(s.hwnd), uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), flags)
	return result
}
