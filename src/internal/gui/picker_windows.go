package gui

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

// PickerItem links the displayed row to the catalog entry. Aliases includes
// all additional triggers so search can find them without changing the label.
type PickerItem struct {
	ID, Name, Trigger, Description, Shortcut, Aliases string
}

const (
	pickerWMCommand    = 0x0111
	pickerWMKeyUp      = 0x0101
	pickerWMActivate   = 0x0006
	pickerWMSetFont    = 0x0030
	pickerENChange     = 0x0300
	pickerLBNSelChange = 1
	pickerLBNDblClick  = 2
	pickerLBNotifyID   = 121
	pickerSearchID     = 122
	pickerCopyID       = 123
	pickerPreviewID    = 124
	pickerEditID       = 125
	pickerLimitText    = 0x00C5
	pickerCueBanner    = 0x1501
	pickerVKTab        = 0x09
	pickerVKShift      = 0x10
	pickerVKControl    = 0x11
	pickerVKMenu       = 0x12
	pickerVKF1         = 0x70
	pickerVKF2         = 0x71
	pickerVKF3         = 0x72
)

var (
	pickerInvalidate    = user32.NewProc("InvalidateRect")
	pickerGetKeyState   = user32.NewProc("GetKeyState")
	pickerGetText       = user32.NewProc("GetWindowTextW")
	pickerGetTextLength = user32.NewProc("GetWindowTextLengthW")
	pickerPutText       = user32.NewProc("SetWindowTextW")
	pickerMoveWindow    = user32.NewProc("MoveWindow")
	pickerGetStock      = gdi32.NewProc("GetStockObject")

	pickerSearch, pickerCopyButton, pickerPreviewButton, pickerEditButton syscall.Handle
	pickerPreview, pickerStatus                                           syscall.Handle
	pickerWidth, pickerHeight                                             int
	pickerItems, pickerRows                                               []PickerItem
	pickerShowingPreview, pickerActive                                    bool
	pickerPendingKey                                                      uintptr
	pickerHint                                                            = "Enter — вставить · Ctrl+F — поиск · F2 — изменить текст"
)

func createPickerControls(width, height int) {
	pickerWidth, pickerHeight = width, height
	pickerSearch = pickerChild("EDIT", "", pickerSearchID, 0x0080|WS_BORDER)
	pickerCopyButton = pickerChild("BUTTON", "Копировать", pickerCopyID, 0)
	pickerPreviewButton = pickerChild("BUTTON", "Предпросмотр", pickerPreviewID, 0)
	pickerEditButton = pickerChild("BUTTON", "Изменить текст", pickerEditID, 0)
	pickerStatus = pickerChild("STATIC", pickerHint, 0, 0)
	pickerPreview = pickerChild("EDIT", "", 0, WS_BORDER|WS_VSCROLL|0x0004|0x0040|0x0800)
	cue, _ := syscall.UTF16PtrFromString("Поиск по названию, триггеру и описанию")
	procSendMessage.Call(uintptr(pickerSearch), pickerCueBanner, 1, uintptr(unsafe.Pointer(cue)))
	runtime.KeepAlive(cue)
	procSendMessage.Call(uintptr(pickerSearch), pickerLimitText, 256, 0)
	procShowWindow.Call(uintptr(pickerPreview), SW_HIDE)
	font, _, _ := pickerGetStock.Call(17) // DEFAULT_GUI_FONT
	if font != 0 {
		for _, handle := range []syscall.Handle{hwndList, hwndSubmit, pickerSearch, pickerCopyButton, pickerPreviewButton, pickerEditButton, pickerStatus, pickerPreview} {
			procSendMessage.Call(uintptr(handle), pickerWMSetFont, font, 1)
		}
	}
	pickerLayout()
}

func pickerChild(class, title string, id uintptr, style uintptr) syscall.Handle {
	className, _ := syscall.UTF16PtrFromString(class)
	text, _ := syscall.UTF16PtrFromString(title)
	handle, _, _ := procCreateWindow.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(text)),
		WS_CHILD|WS_VISIBLE|style, 0, 0, 0, 0, uintptr(hwndMain), id, 0, 0)
	runtime.KeepAlive(className)
	runtime.KeepAlive(text)
	return syscall.Handle(handle)
}

func pickerLayout() {
	const margin, gap, buttonWidth = 10, 5, 116
	inner := pickerWidth - 2*margin
	searchWidth := inner - 3*(buttonWidth+gap)
	movePickerControl(pickerSearch, margin, 10, searchWidth, 25)
	for i, handle := range []syscall.Handle{pickerCopyButton, pickerPreviewButton, pickerEditButton} {
		movePickerControl(handle, margin+searchWidth+gap+i*(buttonWidth+gap), 10, buttonWidth, 25)
	}
	listHeight := pickerHeight - 108
	if pickerShowingPreview {
		previewHeight := listHeight / 3
		listHeight -= previewHeight + gap
		movePickerControl(pickerPreview, margin, 42+listHeight+gap, inner, previewHeight)
	}
	movePickerControl(hwndList, margin, 42, inner, listHeight)
	movePickerControl(hwndSubmit, margin, pickerHeight-64, 280, 24)
	movePickerControl(pickerStatus, margin, pickerHeight-38, inner, 22)
}

func movePickerControl(handle syscall.Handle, x, y, width, height int) {
	pickerMoveWindow.Call(uintptr(handle), uintptr(x), uintptr(y), uintptr(width), uintptr(height), 1)
}

func setPickerText(handle syscall.Handle, s string) {
	value, _ := syscall.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", "�"))
	pickerPutText.Call(uintptr(handle), uintptr(unsafe.Pointer(value)))
	runtime.KeepAlive(value)
}

func readPickerSearch() string {
	length, _, _ := pickerGetTextLength.Call(uintptr(pickerSearch))
	if length == 0 || length > 256 {
		return ""
	}
	text := make([]uint16, length+1)
	pickerGetText.Call(uintptr(pickerSearch), uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
	return syscall.UTF16ToString(text)
}

// SetPickerItems replaces the catalog shown by the picker. Call on the window thread.
func SetPickerItems(items []PickerItem) {
	pickerActive = true
	pickerItems = append(pickerItems[:0], items...)
	sort.SliceStable(pickerItems, func(i, j int) bool {
		a, b := pickerItems[i], pickerItems[j]
		first, second := strings.ToUpper(a.Shortcut), strings.ToUpper(b.Shortcut)
		if (first == "") != (second == "") {
			return first != ""
		}
		if first != second {
			return first < second
		}
		return strings.ToLower(a.Trigger) < strings.ToLower(b.Trigger)
	})
	rebuildPicker()
}

// SetPickerStatus reports the latest operation in the window. Call on the window thread.
func SetPickerStatus(message string) {
	if message == "" {
		message = pickerHint
	}
	setPickerText(pickerStatus, strings.ReplaceAll(strings.ReplaceAll(message, "\r", " "), "\n", " "))
}

func selectedPickerItem() (PickerItem, bool) {
	index, _, _ := procSendMessage.Call(uintptr(hwndList), LB_GETCURSEL, 0, 0)
	if index >= uintptr(len(pickerRows)) {
		return PickerItem{}, false
	}
	return pickerRows[index], true
}

func pickerMatches(item PickerItem, words []string) bool {
	text := strings.ToLower(strings.Join([]string{item.Name, item.Trigger, item.Description, item.Aliases, item.Shortcut}, " "))
	for _, word := range words {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

func rebuildPicker() {
	if !pickerActive || hwndList == 0 {
		return
	}
	previous, _ := selectedPickerItem()
	pickerRows = pickerRows[:0]
	words := strings.Fields(strings.ToLower(readPickerSearch()))
	procSendMessage.Call(uintptr(hwndList), 0x000B, 0, 0) // WM_SETREDRAW
	procSendMessage.Call(uintptr(hwndList), LB_RESETCONTENT, 0, 0)
	setListColumns()
	var selectIndex uintptr
	singleLine := strings.NewReplacer("\n", " ", "\r", " ", "\t", " ", "\x00", "")
	for _, item := range pickerItems {
		if !pickerMatches(item, words) {
			continue
		}
		name := item.Trigger
		if name == "" {
			name = item.Name
		}
		label := fmt.Sprintf("%s\t%s\t%s", singleLine.Replace(strings.ToUpper(item.Shortcut)), singleLine.Replace(name), singleLine.Replace(item.Description))
		value, _ := syscall.UTF16PtrFromString(label)
		result, _, _ := procSendMessage.Call(uintptr(hwndList), LB_ADDSTRING, 0, uintptr(unsafe.Pointer(value)))
		runtime.KeepAlive(value)
		if int32(result) < 0 {
			continue
		}
		if item.ID == previous.ID {
			selectIndex = uintptr(len(pickerRows))
		}
		pickerRows = append(pickerRows, item)
	}
	if len(pickerRows) > 0 {
		procSendMessage.Call(uintptr(hwndList), LB_SETCURSEL, selectIndex, 0)
		SetPickerStatus("")
	} else {
		SetPickerStatus("Шаблоны не найдены")
	}
	procSendMessage.Call(uintptr(hwndList), 0x000B, 1, 0) // WM_SETREDRAW
	pickerInvalidate.Call(uintptr(hwndList), 0, 1)
	updatePickerPreview()
}

func updatePickerPreview() {
	if !guiVisible || !pickerShowingPreview {
		return
	}
	item, ok := selectedPickerItem()
	if !ok || trayActions.PreviewTemplate == nil {
		setPickerText(pickerPreview, "")
		return
	}
	text, err := trayActions.PreviewTemplate(item.ID)
	if err != nil {
		setPickerText(pickerPreview, "")
		SetPickerStatus(err.Error())
		return
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	setPickerText(pickerPreview, text)
}

func togglePickerPreview() {
	if trayActions.PreviewTemplate == nil {
		return
	}
	pickerShowingPreview = !pickerShowingPreview
	if pickerShowingPreview {
		procShowWindow.Call(uintptr(pickerPreview), SW_SHOW)
		setPickerText(pickerPreviewButton, "Скрыть превью")
	} else {
		procShowWindow.Call(uintptr(pickerPreview), SW_HIDE)
		setPickerText(pickerPreviewButton, "Предпросмотр")
	}
	pickerLayout()
	updatePickerPreview()
}

func runPickerCommand(command uintptr) {
	item, ok := selectedPickerItem()
	switch command {
	case VK_RETURN:
		if ok && trayActions.InsertTemplate != nil {
			submit := SubmitAfterPaste()
			Hide()
			trayActions.InsertTemplate(item.ID, submit)
		}
	case VK_ESCAPE:
		Hide()
	case pickerVKF2, pickerEditID:
		if ok && trayActions.OnEditTemplate != nil {
			Hide()
			trayActions.OnEditTemplate(item.ID)
		}
	case pickerCopyID:
		if ok && trayActions.CopyTemplate != nil {
			trayActions.CopyTemplate(item.ID)
		}
	case pickerVKF3, pickerPreviewID:
		togglePickerPreview()
	}
}

func pickerCommand(id, notification uintptr, source syscall.Handle) bool {
	if !pickerActive {
		return false
	}
	switch id {
	case pickerSearchID:
		if source == pickerSearch && notification == pickerENChange {
			rebuildPicker()
			return true
		}
	case pickerLBNotifyID:
		if source == hwndList {
			if notification == pickerLBNSelChange {
				updatePickerPreview()
			} else if notification == pickerLBNDblClick {
				runPickerCommand(VK_RETURN)
			}
			return true
		}
	case pickerCopyID, pickerPreviewID, pickerEditID:
		if source != 0 && notification == 0 { // BN_CLICKED
			runPickerCommand(id)
			return true
		}
	}
	return false
}

func pickerModifier(vk uintptr) bool {
	state, _, _ := pickerGetKeyState.Call(vk)
	return state&0x8000 != 0
}

func stepPickerFocus(current syscall.Handle, back bool) {
	controls := []syscall.Handle{hwndList, pickerSearch, pickerCopyButton, pickerPreviewButton, pickerEditButton, hwndSubmit}
	if pickerShowingPreview {
		controls = append(controls, pickerPreview)
	}
	for i, handle := range controls {
		if handle != current {
			continue
		}
		if back {
			i += len(controls) - 1
		} else {
			i++
		}
		procSetFocus.Call(uintptr(controls[i%len(controls)]))
		return
	}
	procSetFocus.Call(uintptr(hwndList))
}

// HandlePickerMessage handles commands before TranslateMessage/DispatchMessage.
// Selection occurs on key release so repeats cannot reach the target app.
func HandlePickerMessage(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) bool {
	if !guiVisible || !pickerActive || (msg != WM_KEYDOWN && msg != pickerWMKeyUp) {
		return false
	}
	switch hwnd {
	case hwndMain, hwndList, hwndSubmit, pickerSearch, pickerPreview, pickerCopyButton, pickerPreviewButton, pickerEditButton:
	default:
		return false
	}
	if msg == pickerWMKeyUp {
		if pickerPendingKey == 0 || wParam != pickerPendingKey {
			return false
		}
		pickerPendingKey = 0
		switch wParam {
		case VK_RETURN, VK_ESCAPE, pickerVKF2:
			runPickerCommand(wParam)
		default:
			for i, item := range pickerRows {
				if getVKCode(item.Shortcut) == uint32(wParam) {
					procSendMessage.Call(uintptr(hwndList), LB_SETCURSEL, uintptr(i), 0)
					runPickerCommand(VK_RETURN)
					break
				}
			}
		}
		return true
	}
	ctrl, alt, shift := pickerModifier(pickerVKControl), pickerModifier(pickerVKMenu), pickerModifier(pickerVKShift)
	switch {
	case wParam == 'F' && ctrl && !alt:
		procSetFocus.Call(uintptr(pickerSearch))
		procSendMessage.Call(uintptr(pickerSearch), 0x00B1, 0, ^uintptr(0)) // EM_SETSEL
		return true
	case wParam == 'C' && ctrl && !alt && (hwnd == hwndList || hwnd == hwndMain):
		if lParam&(1<<30) == 0 {
			runPickerCommand(pickerCopyID)
		}
		return true
	case wParam == pickerVKTab && !ctrl && !alt:
		stepPickerFocus(hwnd, shift)
		return true
	case wParam == pickerVKF1 && !ctrl && !alt && trayActions.Help != nil:
		if lParam&(1<<30) == 0 {
			trayActions.Help()
		}
		return true
	case wParam == pickerVKF3 && !ctrl && !alt:
		if lParam&(1<<30) == 0 {
			runPickerCommand(pickerVKF3)
		}
		return true
	case wParam == VK_ESCAPE || wParam == pickerVKF2 && !ctrl && !alt:
		if lParam&(1<<30) == 0 {
			pickerPendingKey = wParam
		}
		return true
	case wParam == VK_RETURN && !ctrl && !alt && (hwnd == hwndList || hwnd == pickerSearch || hwnd == hwndMain):
		if lParam&(1<<30) == 0 {
			pickerPendingKey = wParam
		}
		return true
	case (wParam == VK_UP || wParam == VK_DOWN) && hwnd == pickerSearch && !ctrl && !alt:
		procSendMessage.Call(uintptr(hwndList), WM_KEYDOWN, wParam, lParam)
		return true
	}
	if !ctrl && !alt && !shift && (hwnd == hwndList || hwnd == hwndMain) {
		for _, item := range pickerRows {
			if getVKCode(item.Shortcut) == uint32(wParam) {
				if lParam&(1<<30) == 0 {
					pickerPendingKey = wParam
				}
				return true
			}
		}
	}
	return false
}
