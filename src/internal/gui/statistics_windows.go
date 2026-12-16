package gui

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

type UsageRow struct {
	Name               string
	Insertions, Copies int64
	LastUse            string
}

type UsageCommands struct {
	Load       func() ([]UsageRow, error)
	Enabled    func() bool
	SetEnabled func(bool) error
	Reset      func() error
}

const (
	usageEnableID = 941
	usageReloadID = 942
	usageResetID  = 943
)

type usageWindow struct {
	window, enabled, reload, reset, header, list, status syscall.Handle
	commands                                             UsageCommands
}

var usageCurrent *usageWindow
var usageClassReady bool

func OpenUsageWindow(commands UsageCommands) error {
	if usageCurrent != nil {
		usageCurrent.commands = commands
		usageCurrent.refresh("")
		procShowWindow.Call(uintptr(usageCurrent.window), 9) // SW_RESTORE
		procSetForeground.Call(uintptr(usageCurrent.window))
		return nil
	}
	instance, _, _ := procGetModuleHandle.Call(0)
	class, _ := syscall.UTF16PtrFromString("TXPUsageWindow")
	if !usageClassReady {
		cursor, _, _ := editorLoadCursor.Call(0, 32512)
		wc := WNDCLASSEXW{LpfnWndProc: syscall.NewCallback(usageProc), HInstance: syscall.Handle(instance),
			HCursor: syscall.Handle(cursor), HbrBackground: 6, LpszClassName: class}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if atom, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
			return err
		}
		usageClassReady = true
	}

	title, _ := syscall.UTF16PtrFromString("TXP — статистика шаблонов")
	window, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		0x00CA0000, 0x80000000, 0x80000000, 730, 460, 0, 0, instance, 0)
	if window == 0 {
		return err
	}
	w := &usageWindow{window: syscall.Handle(window), commands: commands}
	usageCurrent = w
	w.enabled = editorControl(w.window, "BUTTON", "Собирать локальную статистику", BS_AUTOCHECKBOX, usageEnableID)
	w.reload = editorControl(w.window, "BUTTON", "Обновить", 0, usageReloadID)
	w.reset = editorControl(w.window, "BUTTON", "Сбросить…", 0, usageResetID)
	w.header = editorControl(w.window, "STATIC", "Шаблон                       Вставки     Копии       Последнее использование", 0, 0)
	w.list = editorControl(w.window, "LISTBOX", "", WS_BORDER|WS_VSCROLL|LBS_USETABSTOPS|0x4000, 0)
	w.status = editorControl(w.window, "STATIC", "", 0x80, 0)
	for _, control := range []syscall.Handle{w.enabled, w.reload, w.reset, w.header, w.list, w.status} {
		if control == 0 {
			editorDestroyWindow.Call(window)
			return fmt.Errorf("не удалось создать элементы окна статистики")
		}
	}
	stops := []int32{150, 195, 240}
	procSendMessage.Call(uintptr(w.list), LB_SETTABSTOPS, uintptr(len(stops)), uintptr(unsafe.Pointer(&stops[0])))
	w.layout()
	w.refresh("")
	procShowWindow.Call(window, SW_SHOW)
	procSetForeground.Call(window)
	procSetFocus.Call(uintptr(w.enabled))
	return nil
}

func (w *usageWindow) layout() {
	var client struct{ Left, Top, Right, Bottom int32 }
	editorGetClientRect.Call(uintptr(w.window), uintptr(unsafe.Pointer(&client)))
	width, height := int(client.Right), int(client.Bottom)
	movePickerControl(w.enabled, 12, 12, 315, 26)
	movePickerControl(w.reload, 332, 12, 105, 26)
	movePickerControl(w.reset, 445, 12, 110, 26)
	movePickerControl(w.header, 12, 52, max(0, width-24), 22)
	movePickerControl(w.list, 12, 76, max(0, width-24), max(0, height-112))
	movePickerControl(w.status, 12, max(0, height-25), max(0, width-24), 22)
}

func (w *usageWindow) refresh(message string) {
	var checked uintptr
	if w.commands.Enabled() {
		checked = BST_CHECKED
	}
	procSendMessage.Call(uintptr(w.enabled), 0x00F1, checked, 0)
	rows, err := w.commands.Load()
	procSendMessage.Call(uintptr(w.list), LB_RESETCONTENT, 0, 0)
	if err != nil {
		setPickerText(w.status, "Не удалось прочитать счётчики: "+err.Error())
		return
	}
	var inserts, copies int64
	clean := strings.NewReplacer("\t", " ", "\r", " ", "\n", " ", "\x00", "")
	for _, row := range rows {
		label := fmt.Sprintf("%s\t%d\t%d\t%s", clean.Replace(row.Name), row.Insertions, row.Copies, row.LastUse)
		value, _ := syscall.UTF16PtrFromString(label)
		procSendMessage.Call(uintptr(w.list), LB_ADDSTRING, 0, uintptr(unsafe.Pointer(value)))
		inserts += row.Insertions
		copies += row.Copies
	}
	if message == "" {
		message = fmt.Sprintf("Отправлено вставок: %d. Успешных копирований: %d.", inserts, copies)
		if checked == 0 {
			message += " Сбор отключён."
		}
	}
	setPickerText(w.status, message)
}

func usageProc(hwnd syscall.Handle, msg, wParam, lParam uintptr) uintptr {
	w := usageCurrent
	if w != nil && hwnd == w.window {
		switch msg {
		case 0x0005: // WM_SIZE
			w.layout()
		case WM_CLOSE:
			editorDestroyWindow.Call(uintptr(hwnd))
			return 0
		case 0x0082: // WM_NCDESTROY
			usageCurrent = nil
		case 0x0111: // WM_COMMAND
			switch wParam & 0xFFFF {
			case usageEnableID:
				state, _, _ := procSendMessage.Call(uintptr(w.enabled), BM_GETCHECK, 0, 0)
				if err := w.commands.SetEnabled(state == BST_CHECKED); err != nil {
					w.refresh("Настройки не сохранены: " + err.Error())
				} else {
					w.refresh("")
				}
			case usageReloadID:
				w.refresh("")
			case usageResetID:
				text, _ := syscall.UTF16PtrFromString("Сбросить локальные счётчики этой библиотеки?")
				caption, _ := syscall.UTF16PtrFromString("TXP — статистика")
				answer, _, _ := editorMessageBox.Call(uintptr(hwnd), uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(caption)), 0x0134)
				if answer == 6 { // IDYES
					if err := w.commands.Reset(); err != nil {
						w.refresh("Не удалось сбросить счётчики: " + err.Error())
					} else {
						w.refresh("Счётчики сброшены.")
					}
				}
			}
			return 0
		}
	}
	ret, _, _ := procDefWindowProc.Call(uintptr(hwnd), msg, wParam, lParam)
	return ret
}
