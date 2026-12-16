package gui

import (
	"errors"
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"txp/internal/config"
	"txp/internal/textfind"
)

const (
	editorKeyDown     = 0x0100
	editorCommand     = 0x0111
	editorSize        = 0x0005
	editorMinMax      = 0x0024
	editorNCDestroy   = 0x0082
	editorGetSel      = 0x00B0
	editorSetSel      = 0x00B1
	editorScrollCaret = 0x00B7
	editorLimitText   = 0x00C5
	editorSetFont     = 0x0030
	editorTextLimit   = 2 * config.DefaultMaxSourceBytes
	editorSaveID      = 301
	editorCloseID     = 302
	editorFindID      = 303
	editorEditStyle   = 0x0004 | 0x0040 | 0x1000 // multiline, scroll vertically, accept Enter
)

var (
	editorDestroyWindow = user32.NewProc("DestroyWindow")
	editorMoveWindow    = user32.NewProc("MoveWindow")
	editorGetClientRect = user32.NewProc("GetClientRect")
	editorSetText       = user32.NewProc("SetWindowTextW")
	editorGetText       = user32.NewProc("GetWindowTextW")
	editorGetTextLength = user32.NewProc("GetWindowTextLengthW")
	editorMessageBox    = user32.NewProc("MessageBoxW")
	editorGetKeyState   = user32.NewProc("GetKeyState")
	editorLoadCursor    = user32.NewProc("LoadCursorW")
	editorGetStockFont  = gdi32.NewProc("GetStockObject")
	editorCurrent       *textEditor
	editorClassReady    bool
)

type textEditor struct {
	window, body, query, find, saveButton, closeButton, status syscall.Handle
	saved                                                      string
	save                                                       func(string) (string, error)
	closing                                                    bool
}

// OpenTextEditor creates a native Unicode text editor. Call on the UI thread.
func OpenTextEditor(title, text string, save func(string) (string, error)) error {
	if save == nil {
		return errors.New("сохранение шаблона недоступно")
	}
	if len(text) > config.DefaultMaxSourceBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("редактор поддерживает текст UTF-8 без нулевых символов размером до 4 МиБ")
	}
	if !CanCloseTextEditor() {
		return nil
	}

	instance, _, _ := procGetModuleHandle.Call(0)
	class, _ := syscall.UTF16PtrFromString("TXPTextEditor")
	if !editorClassReady {
		cursor, _, _ := editorLoadCursor.Call(0, 32512)
		wc := WNDCLASSEXW{
			LpfnWndProc:   syscall.NewCallback(editorWindowProc),
			HInstance:     syscall.Handle(instance),
			HCursor:       syscall.Handle(cursor),
			HbrBackground: 6, // COLOR_WINDOW + 1
			LpszClassName: class,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if result, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); result == 0 {
			return err
		}
		editorClassReady = true
	}

	label, _ := syscall.UTF16PtrFromString("TXP — " + strings.ReplaceAll(title, "\x00", ""))
	screenWidth, _, _ := procGetMetrics.Call(SM_CXSCREEN)
	screenHeight, _, _ := procGetMetrics.Call(SM_CYSCREEN)
	width, height := min(830, int(screenWidth)-24), min(660, int(screenHeight)-64)
	if width < 440 || height < 300 {
		width, height = 480, 340
	}
	window, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(label)),
		0x00CF0000 /* WS_OVERLAPPEDWINDOW */, uintptr(max(0, (int(screenWidth)-width)/2)),
		uintptr(max(0, (int(screenHeight)-height)/2)), uintptr(width), uintptr(height), 0, 0, instance, 0)
	if window == 0 {
		return err
	}

	e := &textEditor{
		window: syscall.Handle(window), saved: editorNormalize(text), save: save,
	}
	editorCurrent = e
	e.query = editorControl(e.window, "EDIT", "", WS_BORDER|0x80, 0)
	e.find = editorControl(e.window, "BUTTON", "Найти (F3)", 0, editorFindID)
	e.body = editorControl(e.window, "EDIT", "", WS_BORDER|WS_VSCROLL|editorEditStyle, 0)
	e.saveButton = editorControl(e.window, "BUTTON", "Сохранить (Ctrl+S)", 0, editorSaveID)
	e.closeButton = editorControl(e.window, "BUTTON", "Закрыть", 0, editorCloseID)
	e.status = editorControl(e.window, "STATIC", "", 0x80 /* SS_NOPREFIX */, 0)
	if e.query == 0 || e.find == 0 || e.body == 0 || e.saveButton == 0 || e.closeButton == 0 || e.status == 0 {
		editorDestroyWindow.Call(window)
		return errors.New("не удалось создать элементы окна редактора")
	}
	procSendMessage.Call(uintptr(e.query), editorLimitText, 512, 0)
	procSendMessage.Call(uintptr(e.body), editorLimitText, editorTextLimit, 0)
	if !editorSetControlText(e.body, strings.ReplaceAll(e.saved, "\n", "\r\n")) {
		editorDestroyWindow.Call(window)
		return errors.New("не удалось загрузить текст шаблона")
	}
	actual, err := editorReadControl(e.body, editorTextLimit)
	if err != nil || editorNormalize(actual) != e.saved {
		editorDestroyWindow.Call(window)
		return errors.New("редактор Windows не смог загрузить текст полностью")
	}
	e.layout()
	e.setStatus("Ctrl+F — поиск · F3 / Shift+F3 — следующее / предыдущее")
	procShowWindow.Call(window, SW_SHOW)
	procSetForeground.Call(window)
	procSetFocus.Call(uintptr(e.body))
	return nil
}

// CanCloseTextEditor lets the application close the editor after checking for
// unsaved changes. A canceled or failed save leaves the editor and draft intact.
func CanCloseTextEditor() bool {
	e := editorCurrent
	if e == nil {
		return true
	}
	if e.closing {
		return false
	}
	e.closing = true
	defer func() { e.closing = false }()

	text, err := editorReadControl(e.body, editorTextLimit)
	if err != nil {
		e.setStatus(err.Error())
		return false
	}
	if editorNormalize(text) != e.saved {
		procShowWindow.Call(uintptr(e.window), 9) // SW_RESTORE
		procSetForeground.Call(uintptr(e.window))
		answer := e.messageBox("Сохранить изменения шаблона перед закрытием?", 0x03|0x30|0x200)
		switch answer {
		case 6: // IDYES
			if !e.saveText() {
				return false
			}
		case 7: // IDNO
		default:
			return false
		}
	}
	ok, _, _ := editorDestroyWindow.Call(uintptr(e.window))
	return ok != 0
}

// HandleEditorMessage handles editor accelerators before TranslateMessage turns
// them into characters for the native edit controls.
func HandleEditorMessage(hwnd syscall.Handle, msg uint32, wParam, _ uintptr) bool {
	e := editorCurrent
	if e == nil || msg != editorKeyDown {
		return false
	}
	switch hwnd {
	case e.window, e.body, e.query, e.find, e.saveButton, e.closeButton:
	default:
		return false
	}
	ctrl := editorKeyPressed(0x11)
	shift := editorKeyPressed(0x10)

	switch wParam {
	case 'S':
		if ctrl {
			e.saveText()
			return true
		}
	case 'F':
		if ctrl {
			procSetFocus.Call(uintptr(e.query))
			procSendMessage.Call(uintptr(e.query), editorSetSel, 0, ^uintptr(0))
			return true
		}
	case 0x72: // F3
		e.selectMatch(shift)
		return true
	case VK_RETURN:
		if hwnd == e.query {
			e.selectMatch(shift)
			return true
		}
	case VK_ESCAPE:
		CanCloseTextEditor()
		return true
	case 0x09: // Tab
		controls := []syscall.Handle{e.body, e.query, e.find, e.saveButton, e.closeButton}
		for i, control := range controls {
			if hwnd == control {
				step := 1
				if shift {
					step = len(controls) - 1
				}
				procSetFocus.Call(uintptr(controls[(i+step)%len(controls)]))
				return true
			}
		}
	}
	return false
}

func editorWindowProc(hwnd syscall.Handle, msg, wParam, lParam uintptr) uintptr {
	if e := editorCurrent; e != nil && e.window == hwnd {
		switch msg {
		case editorSize:
			e.layout()
			return 0
		case editorMinMax:
			if lParam != 0 {
				info := (*[10]int32)(unsafe.Pointer(lParam))
				info[6], info[7] = 460, 300 // ptMinTrackSize
			}
			return 0
		case editorCommand:
			switch wParam & 0xFFFF {
			case editorSaveID:
				e.saveText()
				return 0
			case editorCloseID:
				CanCloseTextEditor()
				return 0
			case editorFindID:
				e.selectMatch(false)
				return 0
			}
		case WM_CLOSE:
			CanCloseTextEditor()
			return 0
		case editorNCDestroy:
			editorCurrent = nil
		}
	}

	result, _, _ := procDefWindowProc.Call(uintptr(hwnd), msg, wParam, lParam)
	return result
}

func (e *textEditor) saveText() bool {
	raw, err := editorReadControl(e.body, editorTextLimit)
	text := editorNormalize(raw)
	if err == nil && len(text) > config.DefaultMaxSourceBytes {
		err = errors.New("текст шаблона превышает 4 МиБ")
	}
	if err != nil {
		e.setStatus(err.Error())
		e.messageBox(err.Error(), 0x10)
		return false
	}
	if text == e.saved {
		e.setStatus("Изменений нет")
		return true
	}
	status, err := e.save(text)
	if err != nil {
		e.setStatus("Сохранение не подтверждено")
		e.messageBox(err.Error(), 0x10)
		return false
	}
	e.saved = text
	if status == "" {
		status = "Сохранено"
	}
	e.setStatus(status)
	return true
}

func (e *textEditor) selectMatch(previous bool) {
	query, err := editorReadControl(e.query, 512)
	if err != nil {
		e.setStatus(err.Error())
		return
	}
	if query == "" {
		procSetFocus.Call(uintptr(e.query))
		e.setStatus("Введите текст для поиска")
		return
	}
	text, err := editorReadControl(e.body, editorTextLimit)
	if err != nil {
		e.setStatus(err.Error())
		return
	}
	matches := textfind.All(text, query)
	if len(matches) == 0 {
		e.setStatus("Совпадений нет")
		return
	}
	var start, end uint32
	procSendMessage.Call(uintptr(e.body), editorGetSel, uintptr(unsafe.Pointer(&start)), uintptr(unsafe.Pointer(&end)))
	offset := editorByteOffset(text, end)
	chosen := matches[0]
	if previous {
		offset = editorByteOffset(text, start)
		chosen = matches[len(matches)-1]
		for i := len(matches) - 1; i >= 0; i-- {
			if matches[i].End <= offset {
				chosen = matches[i]
				break
			}
		}
	} else {
		for _, match := range matches {
			if match.Start >= offset {
				chosen = match
				break
			}
		}
	}
	procSetFocus.Call(uintptr(e.body))
	procSendMessage.Call(uintptr(e.body), editorSetSel,
		editorUTF16Length(text[:chosen.Start]), editorUTF16Length(text[:chosen.End]))
	procSendMessage.Call(uintptr(e.body), editorScrollCaret, 0, 0)
	e.setStatus("Совпадение выделено")
}

func (e *textEditor) layout() {
	if e.body == 0 {
		return
	}
	var rect [4]int32
	editorGetClientRect.Call(uintptr(e.window), uintptr(unsafe.Pointer(&rect)))
	width, height := int(rect[2]), int(rect[3])
	const margin = 10
	editorPlace(e.query, margin, margin, width-134, 25)
	editorPlace(e.find, width-116, margin, 106, 25)
	editorPlace(e.body, margin, 43, width-2*margin, height-116)
	editorPlace(e.status, margin, height-68, width-2*margin, 20)
	editorPlace(e.closeButton, width-106, height-40, 96, 27)
	editorPlace(e.saveButton, width-282, height-40, 166, 27)
}

func (e *textEditor) setStatus(message string) {
	editorSetControlText(e.status, message)
}

func (e *textEditor) messageBox(message string, flags uintptr) uintptr {
	text, _ := syscall.UTF16PtrFromString(strings.ReplaceAll(message, "\x00", ""))
	title, _ := syscall.UTF16PtrFromString("TXP — редактор")
	result, _, _ := editorMessageBox.Call(uintptr(e.window), uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), flags)
	return result
}

func editorControl(parent syscall.Handle, className, label string, style, id uintptr) syscall.Handle {
	class, _ := syscall.UTF16PtrFromString(className)
	name, _ := syscall.UTF16PtrFromString(label)
	handle, _, _ := procCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)),
		WS_CHILD|WS_VISIBLE|style, 0, 0, 0, 0, uintptr(parent), id, 0, 0)
	if handle != 0 {
		font, _, _ := editorGetStockFont.Call(17) // DEFAULT_GUI_FONT
		procSendMessage.Call(handle, editorSetFont, font, 1)
	}
	return syscall.Handle(handle)
}

func editorPlace(hwnd syscall.Handle, x, y, width, height int) {
	editorMoveWindow.Call(uintptr(hwnd), uintptr(max(0, x)), uintptr(max(0, y)), uintptr(max(0, width)), uintptr(max(0, height)), 1)
}

func editorReadControl(hwnd syscall.Handle, limit int) (string, error) {
	length, _, _ := editorGetTextLength.Call(uintptr(hwnd))
	if length > uintptr(limit) {
		return "", errors.New("не удалось прочитать весь текст из окна редактора")
	}
	buffer := make([]uint16, int(length)+1)
	count, _, _ := editorGetText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if count != length {
		return "", errors.New("не удалось прочитать весь текст из окна редактора")
	}
	return syscall.UTF16ToString(buffer), nil
}

func editorSetControlText(hwnd syscall.Handle, text string) bool {
	raw, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return false
	}
	result, _, _ := editorSetText.Call(uintptr(hwnd), uintptr(unsafe.Pointer(raw)))
	return result != 0
}

func editorKeyPressed(vk uintptr) bool {
	state, _, _ := editorGetKeyState.Call(vk)
	return state&0x8000 != 0
}

func editorNormalize(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }

func editorByteOffset(text string, units uint32) int {
	for index, symbol := range text {
		width := uint32(1)
		if symbol > 0xFFFF {
			width++
		}
		if units < width {
			return index
		}
		units -= width
	}
	return len(text)
}

func editorUTF16Length(text string) uintptr {
	var length uintptr
	for _, symbol := range text {
		length++
		if symbol > 0xFFFF {
			length++
		}
	}
	return length
}
