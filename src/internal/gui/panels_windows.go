package gui

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"txp/internal/core"
	"txp/internal/model"
	winplat "txp/internal/platform/windows"
)

type PanelTemplate struct {
	ID, Name, Icon string
}

type PanelCommands struct {
	Snapshot func() ([]model.Panel, []PanelTemplate)
	Create   func(name string, rows, cols int) error
	Save     func(before, after model.Panel) error
	Remove   func(id string) error
	Open     func(id string)
}

const (
	panelWorkClass    = "TXPWorkingPanel"
	panelManagerClass = "TXPPanelManager"
	panelQuickKeys    = "1234567890ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	panelNoActivate   = 0x08000000
	panelToolWindow   = 0x00000080
	panelLayered      = 0x00080000
	panelCaption      = 0x00C00000
	panelSysMenu      = 0x00080000
	panelTabStop      = 0x00010000

	panelSetCheck     = 0x00F1
	panelComboAdd     = 0x0143
	panelComboReset   = 0x014B
	panelComboGet     = 0x0147
	panelComboSet     = 0x014E
	panelComboDropped = 0x0157
	panelComboStyle   = 0x0003 | WS_VSCROLL

	panelSelectID = 601 + iota
	panelNewID
	panelOpenID
	panelDeleteID
	panelCellID
	panelTemplateID
	panelBrowseID
	panelClearID
	panelSaveID
	panelCloseID
	panelCellIconID
)

var (
	panelWorkReady, panelManagerReady bool
	activePanelWindow                 *workingPanel
	activePanelManager                *panelManager

	panelForeground = user32.NewProc("GetForegroundWindow")
	panelSetLong    = user32.NewProc("SetWindowLongPtrW")
	panelSetPos     = user32.NewProc("SetWindowPos")
	panelSetAlpha   = user32.NewProc("SetLayeredWindowAttributes")
	panelInvalidate = user32.NewProc("InvalidateRect")
	panelBeginPaint = user32.NewProc("BeginPaint")
	panelEndPaint   = user32.NewProc("EndPaint")
	panelFillRect   = user32.NewProc("FillRect")
	panelDrawFrame  = user32.NewProc("DrawFrameControl")
	panelDrawFocus  = user32.NewProc("DrawFocusRect")
	panelDrawText   = user32.NewProc("DrawTextW")
	panelSysColor   = user32.NewProc("GetSysColor")
	panelEnable     = user32.NewProc("EnableWindow")
	panelIsEnabled  = user32.NewProc("IsWindowEnabled")
	panelIsChild    = user32.NewProc("IsChild")
	panelTrackMouse = user32.NewProc("TrackMouseEvent")
	panelSelectGDI  = gdi32.NewProc("SelectObject")
	panelTextColor  = gdi32.NewProc("SetTextColor")
)

type panelRect struct{ left, top, right, bottom int32 }

type panelPaint struct {
	dc                 uintptr
	erase              int32
	rect               panelRect
	restore, incUpdate int32
	reserved           [32]byte
}

type panelMouseTrack struct {
	size, flags uint32
	window      syscall.Handle
	hoverTime   uint32
}

type workingCell struct {
	id, label string
	icon      uintptr
}

type workingPanel struct {
	window, previous syscall.Handle
	panel            model.Panel
	cells            []workingCell
	icons            map[string]uintptr
	insert           func(string, bool)
	keyboard         bool
	selected, hover  int
	pressed          int
	pendingKey       uintptr
	pendingCell      int
}

func registerPanelClass(name string, wndproc any, ready *bool) error {
	if *ready {
		return nil
	}
	instance, _, _ := procGetModuleHandle.Call(0)
	cursor, _, _ := editorLoadCursor.Call(0, 32512) // IDC_ARROW
	wc := WNDCLASSEXW{
		LpfnWndProc:   syscall.NewCallback(wndproc),
		HInstance:     syscall.Handle(instance),
		HCursor:       syscall.Handle(cursor),
		HbrBackground: 16, // COLOR_BTNFACE + 1
		LpszClassName: panelUTF16(name),
	}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if ok, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		return err
	}
	*ready = true
	return nil
}

func panelUTF16(value string) *uint16 {
	ptr, _ := syscall.UTF16PtrFromString(strings.ReplaceAll(value, "\x00", ""))
	return ptr
}

func createPanelWindow(class, title string, exStyle, style uintptr, x, y, width, height int) (syscall.Handle, error) {
	instance, _, _ := procGetModuleHandle.Call(0)
	hwnd, _, err := procCreateWindow.Call(exStyle, uintptr(unsafe.Pointer(panelUTF16(class))),
		uintptr(unsafe.Pointer(panelUTF16(title))), style, uintptr(x), uintptr(y), uintptr(width),
		uintptr(height), 0, 0, instance, 0)
	if hwnd == 0 {
		return 0, err
	}
	return syscall.Handle(hwnd), nil
}

// ShowPanel replaces the working grid. Keyboard invocation briefly activates
// the grid, then restores the previous window before dispatching an insertion.
func ShowPanel(panel model.Panel, templates []PanelTemplate, keyboard bool, insert func(id string, fromKeyboard bool)) error {
	if panel.Rows < 1 || panel.Rows > 16 || panel.Columns < 1 || panel.Columns > 16 ||
		len(panel.Cells) != panel.Rows*panel.Columns || insert == nil {
		return errors.New("не удалось открыть панель: неверный размер сетки или вставка недоступна")
	}
	if err := registerPanelClass(panelWorkClass, workingPanelProc, &panelWorkReady); err != nil {
		return err
	}
	previous, _, _ := panelForeground.Call()
	if activePanelWindow != nil && syscall.Handle(previous) == activePanelWindow.window {
		previous = uintptr(activePanelWindow.previous)
	}
	HideActivePanel()

	placement := panel.Placement
	if placement == nil {
		placement = &model.Placement{X: 24, Y: 24,
			Width: float64(max(280, 100*panel.Columns+16)), Height: float64(max(110, 53*panel.Rows+70))}
	}
	area := core.ClampPlacement(placement, winplat.MonitorWorkAreas())
	exStyle := uintptr(panelToolWindow)
	if !keyboard {
		exStyle |= panelNoActivate
	}
	if panel.AlwaysOnTop {
		exStyle |= WS_EX_TOPMOST
	}
	if panel.Opacity > 0 && panel.Opacity < 1 {
		exStyle |= panelLayered
	}
	hwnd, err := createPanelWindow(panelWorkClass, "TXP — "+panel.Name, exStyle,
		panelCaption|panelSysMenu|0x00040000 /* WS_THICKFRAME */, int(area.X), int(area.Y),
		int(area.Width), int(area.Height))
	if err != nil {
		return err
	}
	w := &workingPanel{window: hwnd, previous: syscall.Handle(previous), panel: panel,
		keyboard: keyboard, insert: insert, selected: -1, hover: -1, pressed: -1}
	w.buildCells(templates)
	activePanelWindow = w
	if exStyle&panelLayered != 0 {
		panelSetAlpha.Call(uintptr(hwnd), 0, uintptr(max(1, int(math.Round(panel.Opacity*255)))), 2)
	}
	if !keyboard {
		winplat.ShowNoActivate(uintptr(hwnd))
		return nil
	}
	if !winplat.BringWindowToForeground(uintptr(hwnd)) {
		HideActivePanel()
		return errors.New("Windows не передала фокус панели. Откройте её из меню или повторите сочетание клавиш")
	}
	procSetFocus.Call(uintptr(hwnd))
	return nil
}

func (w *workingPanel) buildCells(templates []PanelTemplate) {
	byID := make(map[string]PanelTemplate, len(templates))
	for _, tpl := range templates {
		byID[tpl.ID] = tpl
	}
	w.icons = make(map[string]uintptr)
	w.cells = make([]workingCell, len(w.panel.Cells))
	for i, cell := range w.panel.Cells {
		display := &w.cells[i]
		display.label = "Пусто"
		if cell.TemplateID == nil {
			continue
		}
		tpl, ok := byID[*cell.TemplateID]
		if !ok {
			display.label = "Шаблон недоступен"
			continue
		}
		display.id, display.label = tpl.ID, tpl.Name
		if label := strings.TrimSpace(panelString(cell.Label)); label != "" {
			display.label = label
		}
		iconPath := strings.TrimSpace(panelString(cell.Icon))
		if iconPath == "" {
			iconPath = tpl.Icon
		}
		if iconPath != "" {
			icon, cached := w.icons[iconPath]
			if !cached {
				icon, _ = loadPanelIcon(iconPath)
				w.icons[iconPath] = icon
			}
			display.icon = icon
		}
		if w.selected < 0 {
			w.selected = i
		}
	}
	if w.selected < 0 {
		w.selected = 0
	}
}

// KeyboardPanelActive reports whether the working grid owns foreground focus.
func KeyboardPanelActive() bool {
	w := activePanelWindow
	if w == nil || !w.keyboard {
		return false
	}
	foreground, _, _ := panelForeground.Call()
	return foreground == uintptr(w.window)
}

// HideActivePanel closes the working grid without changing its saved definition.
func HideActivePanel() {
	w := activePanelWindow
	if w != nil {
		w.releaseKeyboard(true)
		editorDestroyWindow.Call(uintptr(w.window))
	}
}

func (w *workingPanel) releaseKeyboard(restore bool) {
	if !w.keyboard {
		return
	}
	w.keyboard = false
	w.pendingKey = 0
	exStyle := uintptr(panelToolWindow | panelNoActivate)
	if w.panel.AlwaysOnTop {
		exStyle |= WS_EX_TOPMOST
	}
	if w.panel.Opacity > 0 && w.panel.Opacity < 1 {
		exStyle |= panelLayered
	}
	panelSetLong.Call(uintptr(w.window), ^uintptr(19) /* GWL_EXSTYLE */, exStyle)
	panelSetPos.Call(uintptr(w.window), 0, 0, 0, 0, 0, 0x0037 /* FRAMECHANGED|NOACTIVATE|NOZORDER|NOMOVE|NOSIZE */)
	if restore && w.previous != 0 && w.previous != w.window {
		if foreground, _, _ := panelForeground.Call(); foreground == uintptr(w.window) {
			procSetForeground.Call(uintptr(w.previous))
		}
	}
	w.redraw()
}

func (w *workingPanel) choose(index int) {
	if index < 0 || index >= len(w.cells) || w.cells[index].id == "" {
		return
	}
	id, fromKeyboard := w.cells[index].id, w.keyboard
	if w.panel.AutoHide {
		HideActivePanel()
	} else {
		w.releaseKeyboard(true)
	}
	w.insert(id, fromKeyboard)
}

func (w *workingPanel) key(msg uint32, key, flags uintptr) bool {
	row, col := w.selected/w.panel.Columns, w.selected%w.panel.Columns
	switch key {
	case VK_ESCAPE:
		return w.activationKey(msg, key, flags, -1)
	case VK_RETURN, 0x20: // Space
		return w.activationKey(msg, key, flags, w.selected)
	case VK_UP:
		row = max(0, row-1)
	case VK_DOWN:
		row = min(w.panel.Rows-1, row+1)
	case 0x25: // Left
		col = max(0, col-1)
	case 0x27: // Right
		col = min(w.panel.Columns-1, col+1)
	default:
		positionKey := key
		if key >= 0x60 && key <= 0x69 { // Numeric keypad
			positionKey = '0' + key - 0x60
		}
		if positionKey > 'Z' {
			return false
		}
		index := strings.IndexByte(panelQuickKeys, byte(positionKey))
		if index < 0 {
			return false
		}
		return w.activationKey(msg, key, flags, index)
	}
	if msg == WM_KEYDOWN {
		w.selected = row*w.panel.Columns + col
		w.redraw()
	}
	return true
}

func (w *workingPanel) activationKey(msg uint32, key, flags uintptr, index int) bool {
	if msg == WM_KEYDOWN {
		if flags&(1<<30) == 0 && !editorKeyPressed(0x11) && !editorKeyPressed(0x12) &&
			!editorKeyPressed(0x5B) && !editorKeyPressed(0x5C) {
			w.pendingKey, w.pendingCell = key, index
		}
		return true
	}
	if w.pendingKey == key {
		// Restore foreground only after the release so held activation keys
		// cannot repeat into the destination.
		w.pendingKey = 0
		if key == VK_ESCAPE {
			HideActivePanel()
		} else {
			w.choose(w.pendingCell)
		}
	}
	return true
}

func workingPanelProc(hwnd syscall.Handle, msg, wParam, lParam uintptr) uintptr {
	if w := activePanelWindow; w != nil && hwnd == w.window {
		switch msg {
		case 0x0021: // WM_MOUSEACTIVATE
			if !w.keyboard {
				return 3 // MA_NOACTIVATE (deliver the click)
			}
		case 0x0006: // WM_ACTIVATE
			if wParam&0xFFFF == 0 {
				w.releaseKeyboard(false)
			}
		case 0x0005: // WM_SIZE
			w.redraw()
		case 0x000F: // WM_PAINT
			w.paint()
			return 0
		case 0x0200: // WM_MOUSEMOVE
			hover := w.hit(lParam)
			if hover != w.hover {
				w.hover = hover
				w.redraw()
			}
			tracking := panelMouseTrack{flags: 2 /* TME_LEAVE */, window: hwnd}
			tracking.size = uint32(unsafe.Sizeof(tracking))
			panelTrackMouse.Call(uintptr(unsafe.Pointer(&tracking)))
		case 0x02A3: // WM_MOUSELEAVE
			w.hover, w.pressed = -1, -1
			w.redraw()
		case 0x0201: // WM_LBUTTONDOWN
			w.pressed = w.hit(lParam)
			w.redraw()
			return 0
		case WM_LBUTTONUP:
			index := w.hit(lParam)
			pressed := w.pressed
			w.pressed = -1
			w.redraw()
			if pressed == index {
				w.choose(index)
			}
			return 0
		case WM_CLOSE:
			HideActivePanel()
			return 0
		case 0x0082: // WM_NCDESTROY
			activePanelWindow = nil
			for _, icon := range w.icons {
				if icon != 0 {
					panelDestroyIcon.Call(icon)
				}
			}
		}
	}
	result, _, _ := procDefWindowProc.Call(uintptr(hwnd), msg, wParam, lParam)
	return result
}

func (w *workingPanel) redraw() {
	panelInvalidate.Call(uintptr(w.window), 0, 0)
}

func panelClient(hwnd syscall.Handle) panelRect {
	var r panelRect
	editorGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r)))
	return r
}

func (w *workingPanel) grid() panelRect {
	r := panelClient(w.window)
	return panelRect{6, 6, max(7, r.right-6), max(7, r.bottom-28)}
}

func panelCellBounds(grid panelRect, row, col, rows, cols int) panelRect {
	width, height := int(grid.right-grid.left), int(grid.bottom-grid.top)
	return panelRect{
		grid.left + int32(width*col/cols),
		grid.top + int32(height*row/rows),
		grid.left + int32(width*(col+1)/cols),
		grid.top + int32(height*(row+1)/rows),
	}
}

func (w *workingPanel) hit(lParam uintptr) int {
	x, y := int32(int16(lParam)), int32(int16(lParam>>16))
	grid := w.grid()
	if x < grid.left || x >= grid.right || y < grid.top || y >= grid.bottom {
		return -1
	}
	// Match the exact pixel boundaries used to draw an uneven grid.
	col := (int(x-grid.left+1)*w.panel.Columns - 1) / int(grid.right-grid.left)
	row := (int(y-grid.top+1)*w.panel.Rows - 1) / int(grid.bottom-grid.top)
	return row*w.panel.Columns + col
}

func (w *workingPanel) paint() {
	var ps panelPaint
	dc, _, _ := panelBeginPaint.Call(uintptr(w.window), uintptr(unsafe.Pointer(&ps)))
	if dc == 0 {
		return
	}
	defer panelEndPaint.Call(uintptr(w.window), uintptr(unsafe.Pointer(&ps)))
	background, _, _ := procGetSysColorBrush.Call(15) // COLOR_BTNFACE
	r := panelClient(w.window)
	panelFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), background)
	font, _, _ := editorGetStockFont.Call(17) // DEFAULT_GUI_FONT
	old, _, _ := panelSelectGDI.Call(dc, font)
	defer panelSelectGDI.Call(dc, old)
	procSetBkMode.Call(dc, TRANSPARENT)

	grid := w.grid()
	for index, cell := range w.cells {
		bounds := panelCellBounds(grid, index/w.panel.Columns, index%w.panel.Columns, w.panel.Rows, w.panel.Columns)
		bounds.right, bounds.bottom = bounds.right-2, bounds.bottom-2
		if bounds.right <= bounds.left+4 || bounds.bottom <= bounds.top+4 {
			continue
		}
		state, color := uintptr(0x0010), uintptr(18) // DFCS_BUTTONPUSH, COLOR_BTNTEXT
		if cell.id == "" {
			state, color = state|0x0100, 17 // DFCS_INACTIVE, COLOR_GRAYTEXT
		} else if w.pressed == index && w.hover == index {
			state |= 0x0200 // DFCS_PUSHED
		} else if w.hover == index {
			state |= 0x1000 // DFCS_HOT
		}
		panelDrawFrame.Call(dc, uintptr(unsafe.Pointer(&bounds)), 4 /* DFC_BUTTON */, state)
		textBounds := panelRect{bounds.left + 5, bounds.top + 2, bounds.right - 5, bounds.bottom - 2}
		key := ""
		if w.keyboard && index < len(panelQuickKeys) && cell.id != "" {
			key = string(panelQuickKeys[index])
		}
		label := cell.label
		if cell.icon != 0 {
			label = w.paintCellIcon(dc, cell, &textBounds, key)
		} else if key != "" {
			label = key + " · " + label
		}
		panelDrawLine(dc, label, textBounds, color, 1 /* DT_CENTER */)
		if w.keyboard && w.selected == index {
			focus := panelRect{bounds.left + 3, bounds.top + 3, bounds.right - 3, bounds.bottom - 3}
			panelDrawFocus.Call(dc, uintptr(unsafe.Pointer(&focus)))
		}
	}
	status := "Нажмите ячейку, чтобы вставить шаблон"
	if w.keyboard {
		status = "Стрелки · Enter · 1–9, 0, A–Z · Esc"
	}
	if w.hover >= 0 {
		status = w.cells[w.hover].label
	}
	panelDrawLine(dc, status, panelRect{6, grid.bottom + 2, r.right - 6, r.bottom - 2}, 18, 0)
}

func (w *workingPanel) paintCellIcon(dc uintptr, cell workingCell, r *panelRect, key string) string {
	x, y := r.left, r.top
	height, width := r.bottom-r.top, r.right-r.left
	size := min(int32(24), min(width, height))
	if !w.panel.ShowLabels {
		x, y = x+(width-size)/2, y+(height-size)/2
		if key != "" {
			drawKey := panelRect{r.left, r.top, r.right, r.bottom}
			panelDrawLine(dc, key, drawKey, 18, 0)
		}
	} else if height >= 40 {
		x = x + (width-size)/2
		r.top += size
	} else if width >= 45 {
		y = y + (height-size)/2
		r.left += size + 3
	} else {
		// In a narrow cell, keep the caption readable.
		size = 0
	}
	if size > 0 {
		panelDrawIcon.Call(dc, uintptr(x), uintptr(y), cell.icon, uintptr(size), uintptr(size), 0, 0, 3)
	}
	if !w.panel.ShowLabels {
		return ""
	}
	if key != "" {
		return key + " · " + cell.label
	}
	return cell.label
}

func panelDrawLine(dc uintptr, text string, bounds panelRect, color, align uintptr) {
	if text == "" || bounds.right <= bounds.left || bounds.bottom <= bounds.top {
		return
	}
	rgb, _, _ := panelSysColor.Call(color)
	panelTextColor.Call(dc, rgb)
	const flags = 0x4 | 0x20 | 0x800 | 0x8000 // VCENTER | SINGLELINE | NOPREFIX | END_ELLIPSIS
	panelDrawText.Call(dc, uintptr(unsafe.Pointer(panelUTF16(text))), ^uintptr(0), uintptr(unsafe.Pointer(&bounds)), flags|align)
}

type panelManager struct {
	window, chooser, newButton, open, remove, cells, template, label, icon syscall.Handle
	name, rows, cols, hotkey, opacity, topmost, autoHide, labels           syscall.Handle
	browse, clear, save, close, preview, iconStatus, status                syscall.Handle

	commands    PanelCommands
	panels      []model.Panel
	templates   []PanelTemplate
	templateIDs map[string]int
	base, draft model.Panel
	currentCell int
	previewIcon uintptr
	creating    bool
	confirming  bool
	filling     bool
}

type panelControlSpec struct {
	handle              *syscall.Handle
	class, title        string
	style, id           uintptr
	x, y, width, height int
}

// OpenPanelManager opens the activating editor separately from the working grid.
func OpenPanelManager(commands PanelCommands) error {
	if commands.Snapshot == nil || commands.Create == nil || commands.Save == nil ||
		commands.Remove == nil || commands.Open == nil {
		return errors.New("настройка панелей недоступна")
	}
	if m := activePanelManager; m != nil {
		if !m.dirty() {
			m.commands = commands
			m.refresh(m.base.ID, "", m.currentCell)
		}
		procShowWindow.Call(uintptr(m.window), 9) // SW_RESTORE
		procSetForeground.Call(uintptr(m.window))
		return nil
	}
	if err := registerPanelClass(panelManagerClass, panelManagerProc, &panelManagerReady); err != nil {
		return err
	}
	screenW, _, _ := procGetMetrics.Call(SM_CXSCREEN)
	screenH, _, _ := procGetMetrics.Call(SM_CYSCREEN)
	const width, height = 672, 510
	hwnd, err := createPanelWindow(panelManagerClass, "TXP — настройка панелей", 0,
		panelCaption|panelSysMenu, max(0, (int(screenW)-width)/2), max(0, (int(screenH)-height)/2), width, height)
	if err != nil {
		return err
	}
	m := &panelManager{window: hwnd, commands: commands, currentCell: -1}
	if err := m.createControls(); err != nil {
		editorDestroyWindow.Call(uintptr(hwnd))
		return err
	}
	activePanelManager = m
	m.refresh("", "", 0)
	procShowWindow.Call(uintptr(hwnd), SW_SHOW)
	procSetForeground.Call(uintptr(hwnd))
	focus := m.chooser
	if m.creating {
		focus = m.name
	}
	procSetFocus.Call(uintptr(focus))
	return nil
}

func (m *panelManager) createControls() error {
	const (
		edit  = WS_BORDER | panelTabStop | 0x0080 // ES_AUTOHSCROLL
		label = 0x0080                            // SS_NOPREFIX
		check = BS_AUTOCHECKBOX | panelTabStop
		frame = 0x0007 // BS_GROUPBOX
	)
	for _, c := range []panelControlSpec{
		{nil, "STATIC", "Панель", label, 0, 12, 14, 54, 18},
		{&m.chooser, "COMBOBOX", "", panelComboStyle | panelTabStop, panelSelectID, 69, 10, 290, 230},
		{&m.newButton, "BUTTON", "Новая", panelTabStop, panelNewID, 369, 9, 74, 25},
		{&m.open, "BUTTON", "Показать", panelTabStop, panelOpenID, 451, 9, 94, 25},
		{&m.remove, "BUTTON", "Удалить", panelTabStop, panelDeleteID, 553, 9, 94, 25},

		{nil, "BUTTON", "Параметры панели", frame, 0, 12, 42, 635, 124},
		{nil, "STATIC", "Название", label, 0, 23, 67, 69, 18},
		{&m.name, "EDIT", "", edit, 0, 95, 63, 209, 23},
		{nil, "STATIC", "Строки", label, 0, 317, 67, 52, 18},
		{&m.rows, "EDIT", "", edit | 0x2000, 0, 371, 63, 38, 23},
		{nil, "STATIC", "Столбцы", label, 0, 423, 67, 60, 18},
		{&m.cols, "EDIT", "", edit | 0x2000, 0, 485, 63, 38, 23},
		{nil, "STATIC", "1–16", label, 0, 533, 67, 45, 18},
		{nil, "STATIC", "Вызов", label, 0, 23, 98, 68, 18},
		{&m.hotkey, "EDIT", "", edit, 0, 95, 94, 209, 23},
		{nil, "STATIC", "Непрозрачность, %", label, 0, 317, 98, 133, 18},
		{&m.opacity, "EDIT", "", edit, 0, 452, 94, 64, 23},
		{&m.topmost, "BUTTON", "Поверх окон", check, 0, 23, 129, 111, 21},
		{&m.autoHide, "BUTTON", "Скрывать после вставки", check, 0, 143, 129, 177, 21},
		{&m.labels, "BUTTON", "Показывать подписи", check, 0, 330, 129, 155, 21},

		{nil, "BUTTON", "Ячейки панели", frame, 0, 12, 175, 635, 220},
		{&m.cells, "LISTBOX", "", WS_BORDER | WS_VSCROLL | LBS_NOTIFY | panelTabStop | 0x0100, panelCellID, 23, 196, 252, 186},
		{nil, "STATIC", "Шаблон", label, 0, 289, 199, 61, 18},
		{&m.template, "COMBOBOX", "", panelComboStyle | panelTabStop, panelTemplateID, 352, 196, 282, 200},
		{nil, "STATIC", "Подпись", label, 0, 289, 233, 61, 18},
		{&m.label, "EDIT", "", edit, 0, 352, 229, 282, 23},
		{nil, "STATIC", "Иконка", label, 0, 289, 263, 61, 18},
		{&m.icon, "EDIT", "", edit, panelCellIconID, 352, 259, 247, 23},
		{&m.browse, "BUTTON", "…", panelTabStop, panelBrowseID, 603, 258, 31, 25},
		{&m.preview, "STATIC", "", 0x0003 | 0x0040 /* SS_ICON|SS_REALSIZECONTROL */, 0, 352, 291, 40, 40},
		{&m.iconStatus, "STATIC", "", label, 0, 400, 294, 233, 37},
		{&m.clear, "BUTTON", "Очистить ячейку", panelTabStop, panelClearID, 352, 346, 153, 25},

		{&m.status, "STATIC", "", label, 0, 12, 405, 635, 30},
		{&m.save, "BUTTON", "Сохранить (Ctrl+S)", panelTabStop, panelSaveID, 391, 440, 153, 28},
		{&m.close, "BUTTON", "Закрыть", panelTabStop, panelCloseID, 553, 440, 94, 28},
	} {
		hwnd := editorControl(m.window, c.class, c.title, c.style, c.id)
		if hwnd == 0 {
			return errors.New("не удалось создать элементы настройки панели")
		}
		if c.handle != nil {
			*c.handle = hwnd
		}
		editorPlace(hwnd, c.x, c.y, c.width, c.height)
	}
	for hwnd, limit := range map[syscall.Handle]uintptr{
		m.name: 256, m.rows: 2, m.cols: 2, m.hotkey: 128,
		m.opacity: 24, m.label: 512, m.icon: 32767,
	} {
		procSendMessage.Call(uintptr(hwnd), editorLimitText, limit, 0)
	}
	return nil
}

func (m *panelManager) refresh(id, newName string, index int) {
	m.filling = true
	defer func() { m.filling = false }()
	m.panels, m.templates = m.commands.Snapshot()
	m.templates = append([]PanelTemplate(nil), m.templates...)
	sort.SliceStable(m.templates, func(i, j int) bool {
		return strings.ToLower(m.templates[i].Name) < strings.ToLower(m.templates[j].Name)
	})
	procSendMessage.Call(uintptr(m.chooser), panelComboReset, 0, 0)
	selected := -1
	for i, panel := range m.panels {
		panelAddText(m.chooser, panelComboAdd, panel.Name)
		if id == panel.ID || (id == "" && newName != "" && panel.Name == newName) {
			selected = i
		}
	}
	if selected < 0 && len(m.panels) > 0 {
		selected = 0
	}
	if selected < 0 {
		m.startNew()
		return
	}
	m.loadPanel(selected, index)
	m.setStatus("Горячая клавиша панели глобальная. Пример сочетания Ctrl+Alt+P.")
}

func (m *panelManager) startNew() {
	m.creating = true
	m.base = model.Panel{Name: "", Rows: 4, Columns: 4, AlwaysOnTop: true, ShowLabels: true, Opacity: 1}
	m.draft = core.ClonePanel(m.base)
	procSendMessage.Call(uintptr(m.chooser), panelComboSet, ^uintptr(0), 0)
	m.fillPanel(-1)
	m.setStatus("Введите название и размер новой панели. Назначения доступны после создания.")
}

func (m *panelManager) loadPanel(index, cell int) {
	m.creating = false
	m.base = core.ClonePanel(m.panels[index])
	m.draft = core.ClonePanel(m.base)
	procSendMessage.Call(uintptr(m.chooser), panelComboSet, uintptr(index), 0)
	m.fillPanel(cell)
}

func (m *panelManager) fillPanel(cell int) {
	filling := m.filling
	m.filling = true
	defer func() { m.filling = filling }()
	p := m.draft
	editorSetControlText(m.name, p.Name)
	editorSetControlText(m.rows, strconv.Itoa(p.Rows))
	editorSetControlText(m.cols, strconv.Itoa(p.Columns))
	editorSetControlText(m.hotkey, panelString(p.Hotkey))
	editorSetControlText(m.opacity, strconv.FormatFloat(p.Opacity*100, 'f', -1, 64))
	panelSetChecked(m.topmost, p.AlwaysOnTop)
	panelSetChecked(m.autoHide, p.AutoHide)
	panelSetChecked(m.labels, p.ShowLabels)
	buttonCaption := "Сохранить (Ctrl+S)"
	if m.creating {
		buttonCaption = "Создать (Ctrl+S)"
	}
	editorSetControlText(m.save, buttonCaption)
	panelEnableControl(m.chooser, len(m.panels) > 0)
	panelEnableControl(m.newButton, !m.creating)
	for _, control := range []syscall.Handle{m.open, m.remove, m.hotkey, m.opacity, m.topmost, m.autoHide, m.labels, m.cells} {
		panelEnableControl(control, !m.creating)
	}
	m.rebuildCells()
	m.loadCell(cell)
}

func (m *panelManager) rebuildCells() {
	procSendMessage.Call(uintptr(m.cells), LB_RESETCONTENT, 0, 0)
	for i, cell := range m.draft.Cells {
		name := "Пусто"
		if cell.TemplateID != nil {
			if tpl, ok := m.findTemplate(*cell.TemplateID); ok {
				name = tpl.Name
			} else {
				name = "Шаблон недоступен"
			}
			if label := panelString(cell.Label); label != "" {
				name = label
			}
		}
		panelAddText(m.cells, LB_ADDSTRING, fmt.Sprintf("%2d × %2d   %s", i/m.draft.Columns+1, i%m.draft.Columns+1, name))
	}
}

func (m *panelManager) findTemplate(id string) (PanelTemplate, bool) {
	for _, tpl := range m.templates {
		if tpl.ID == id {
			return tpl, true
		}
	}
	return PanelTemplate{}, false
}

func (m *panelManager) loadCell(index int) {
	if index < 0 || index >= len(m.draft.Cells) {
		index = -1
	}
	m.currentCell = index
	procSendMessage.Call(uintptr(m.cells), LB_SETCURSEL, uintptr(index), 0)
	for _, control := range []syscall.Handle{m.template, m.label, m.icon, m.browse, m.clear} {
		panelEnableControl(control, index >= 0)
	}
	if index < 0 {
		procSendMessage.Call(uintptr(m.template), panelComboReset, 0, 0)
		editorSetControlText(m.label, "")
		editorSetControlText(m.icon, "")
		m.showIcon("", "")
		return
	}
	cell := m.draft.Cells[index]
	m.fillTemplateChoices(panelString(cell.TemplateID))
	editorSetControlText(m.label, panelString(cell.Label))
	editorSetControlText(m.icon, panelString(cell.Icon))
	m.refreshPreview()
}

func (m *panelManager) fillTemplateChoices(selected string) {
	procSendMessage.Call(uintptr(m.template), panelComboReset, 0, 0)
	first := "Выберите шаблон…"
	known := false
	m.templateIDs = make(map[string]int, len(m.templates))
	nameCounts := make(map[string]int, len(m.templates))
	for i, tpl := range m.templates {
		m.templateIDs[tpl.ID] = i + 1
		nameCounts[strings.ToLower(tpl.Name)]++
		known = known || tpl.ID == selected
	}
	if selected != "" && !known {
		first = "Шаблон недоступен"
	}
	panelAddText(m.template, panelComboAdd, first)
	for _, tpl := range m.templates {
		label := tpl.Name
		if nameCounts[strings.ToLower(label)] > 1 {
			label += " [" + tpl.ID[:min(8, len(tpl.ID))] + "]"
		}
		panelAddText(m.template, panelComboAdd, label)
	}
	procSendMessage.Call(uintptr(m.template), panelComboSet, uintptr(m.templateIDs[selected]), 0)
}

func (m *panelManager) pickedTemplate() (PanelTemplate, bool) {
	index := panelSelection(m.template, panelComboGet) - 1
	if index >= 0 && index < len(m.templates) {
		return m.templates[index], true
	}
	return PanelTemplate{}, false
}

func (m *panelManager) cellFields() (model.Cell, error) {
	if m.currentCell < 0 {
		return model.Cell{}, nil
	}
	current := m.draft.Cells[m.currentCell]
	cell := current
	if label := panelControlText(m.label); label != panelString(current.Label) {
		cell.Label = panelOptional(label)
	}
	if icon := panelControlText(m.icon); icon != panelString(current.Icon) {
		cell.Icon = panelOptional(icon)
	}
	if tpl, ok := m.pickedTemplate(); ok {
		cell.TemplateID = &tpl.ID
	} else if m.templateIDs[panelString(current.TemplateID)] != 0 {
		return model.Cell{}, errors.New("выберите шаблон или воспользуйтесь кнопкой «Очистить ячейку»")
	}
	if cell.TemplateID == nil && (cell.Label != nil || cell.Icon != nil) {
		return model.Cell{}, errors.New("сначала выберите шаблон для ячейки")
	}
	return cell, nil
}

func (m *panelManager) stageCell() error {
	if m.currentCell < 0 {
		return nil
	}
	cell, err := m.cellFields()
	if err != nil {
		return err
	}
	if cell.Icon != nil && panelString(cell.Icon) != panelString(m.draft.Cells[m.currentCell].Icon) {
		icon, err := loadPanelIcon(*cell.Icon)
		if err != nil {
			return fmt.Errorf("иконка: %w", err)
		}
		panelDestroyIcon.Call(icon)
	}
	m.draft.Cells[m.currentCell] = cell
	return nil
}

func (m *panelManager) clearCell() {
	if m.currentCell < 0 {
		return
	}
	if m.draft.Cells[m.currentCell].TemplateID == nil {
		if _, ok := m.pickedTemplate(); !ok {
			m.loadCell(m.currentCell)
			return
		}
	}
	if !m.confirm("Очистить выбранную ячейку?") {
		return
	}
	m.draft.Cells[m.currentCell] = model.Cell{}
	m.rebuildCells()
	m.loadCell(m.currentCell)
	m.setStatus("Ячейка очищена. Нажмите «Сохранить», чтобы применить изменение.")
}

func (m *panelManager) refreshPreview() {
	if m.currentCell < 0 {
		return
	}
	path := strings.TrimSpace(panelControlText(m.icon))
	description := "Иконка ячейки"
	if path == "" {
		if tpl, ok := m.pickedTemplate(); ok {
			path = tpl.Icon
		}
		description = "Иконка шаблона"
	}
	m.showIcon(path, description)
}

func (m *panelManager) showIcon(path, label string) {
	var next uintptr
	description := ""
	if path != "" {
		icon, err := loadPanelIcon(path)
		if err == nil {
			next, description = icon, label
		} else {
			description = "Иконка недоступна"
		}
	}
	procSendMessage.Call(uintptr(m.preview), 0x0170 /* STM_SETICON */, next, 0)
	if m.previewIcon != 0 {
		panelDestroyIcon.Call(m.previewIcon)
	}
	m.previewIcon = next
	editorSetControlText(m.iconStatus, description)
}

func (m *panelManager) browseIcon() {
	if m.currentCell < 0 || m.confirming {
		return
	}
	m.confirming = true
	path, err := choosePanelIcon(m.window)
	m.confirming = false
	if err != nil {
		m.setStatus(err.Error())
	} else if path != "" {
		editorSetControlText(m.icon, path)
		m.refreshPreview()
	}
}

func (m *panelManager) selectedPanelIndex() int {
	for i, p := range m.panels {
		if p.ID == m.base.ID {
			return i
		}
	}
	return -1
}

func (m *panelManager) dirty() bool {
	p := m.base
	if strings.TrimSpace(panelControlText(m.name)) != p.Name ||
		strings.TrimSpace(panelControlText(m.rows)) != strconv.Itoa(p.Rows) ||
		strings.TrimSpace(panelControlText(m.cols)) != strconv.Itoa(p.Columns) {
		return true
	}
	if m.creating {
		return false
	}
	if strings.TrimSpace(panelControlText(m.hotkey)) != panelString(p.Hotkey) ||
		strings.TrimSpace(panelControlText(m.opacity)) != strconv.FormatFloat(p.Opacity*100, 'f', -1, 64) ||
		panelChecked(m.topmost) != p.AlwaysOnTop || panelChecked(m.autoHide) != p.AutoHide ||
		panelChecked(m.labels) != p.ShowLabels || !reflect.DeepEqual(m.draft.Cells, p.Cells) {
		return true
	}
	cell, err := m.cellFields()
	return m.currentCell >= 0 && (err != nil || !reflect.DeepEqual(cell, p.Cells[m.currentCell]))
}

func (m *panelManager) savePanel() bool {
	name := strings.TrimSpace(panelControlText(m.name))
	if name == "" {
		m.setStatus("Введите название панели.")
		procSetFocus.Call(uintptr(m.name))
		return false
	}
	rows, _ := strconv.Atoi(strings.TrimSpace(panelControlText(m.rows)))
	cols, _ := strconv.Atoi(strings.TrimSpace(panelControlText(m.cols)))
	if rows < 1 || rows > 16 || cols < 1 || cols > 16 {
		m.setStatus("Число строк и столбцов должно быть от 1 до 16.")
		return false
	}
	if m.creating {
		if err := m.commands.Create(name, rows, cols); err != nil {
			m.setStatus(err.Error())
			return false
		}
		m.refresh("", name, 0)
		m.setStatus("Панель создана. Выберите ячейку и назначьте шаблон.")
		return true
	}
	opacity, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(panelControlText(m.opacity)), ",", "."), 64)
	if err != nil || math.IsNaN(opacity) || opacity <= 0 || opacity > 100 {
		m.setStatus("Непрозрачность должна быть больше 0 и не больше 100 %.")
		return false
	}
	hotkey := panelOptional(panelControlText(m.hotkey))
	if hotkey != nil {
		_, _, canonical, err := winplat.ParseHotkey(*hotkey)
		if err != nil {
			m.setStatus("Введите глобальное сочетание, например Ctrl+Alt+P. Пустое поле отключает вызов.")
			return false
		}
		hotkey = &canonical
	}
	if err := m.stageCell(); err != nil {
		m.setStatus(err.Error())
		return false
	}
	next, dropped := resizePanelDraft(m.draft, rows, cols)
	next.Name, next.Hotkey, next.Opacity = name, hotkey, opacity/100
	next.AlwaysOnTop, next.AutoHide, next.ShowLabels = panelChecked(m.topmost), panelChecked(m.autoHide), panelChecked(m.labels)
	if dropped > 0 && !m.confirm(fmt.Sprintf("Уменьшить сетку? Будет удалено назначений за её границей: %d.", dropped)) {
		return false
	}
	if err := m.commands.Save(m.base, next); err != nil {
		m.setStatus(err.Error())
		return false
	}
	index := 0
	if m.currentCell >= 0 {
		r, c := m.currentCell/m.draft.Columns, m.currentCell%m.draft.Columns
		index = min(r, rows-1)*cols + min(c, cols-1)
	}
	m.refresh(next.ID, "", index)
	m.setStatus("Панель сохранена.")
	return true
}

func resizePanelDraft(panel model.Panel, rows, cols int) (model.Panel, int) {
	next := panel
	next.Rows, next.Columns = rows, cols
	next.Cells = make([]model.Cell, rows*cols)
	dropped := 0
	for i, cell := range panel.Cells {
		r, c := i/panel.Columns, i%panel.Columns
		if r < rows && c < cols {
			next.Cells[r*cols+c] = core.CloneCell(cell)
		} else if cell.TemplateID != nil {
			dropped++
		}
	}
	return next, dropped
}

func (m *panelManager) setStatus(message string) {
	editorSetControlText(m.status, strings.ReplaceAll(message, "\x00", ""))
}

func (m *panelManager) messageBox(message string, flags uintptr) uintptr {
	if m.confirming {
		return 0
	}
	m.confirming = true
	defer func() { m.confirming = false }()
	answer, _, _ := editorMessageBox.Call(uintptr(m.window), uintptr(unsafe.Pointer(panelUTF16(message))),
		uintptr(unsafe.Pointer(panelUTF16("TXP — настройка панелей"))), flags)
	return answer
}

func (m *panelManager) confirm(message string) bool {
	return m.messageBox(message, 0x04|0x30|0x100) == 6 // YESNO|WARNING|DEFBUTTON2, IDYES
}

func (m *panelManager) resolveChanges() bool {
	if m.confirming {
		return false
	}
	if !m.dirty() {
		return true
	}
	switch m.messageBox("Сохранить изменения панели?", 0x03|0x30|0x200) { // YESNOCANCEL|WARNING|DEFBUTTON3
	case 6:
		return m.savePanel()
	case 7:
		return true
	}
	return false
}

// CanClosePanelManager asks about pending edits before the application exits.
func CanClosePanelManager() bool {
	m := activePanelManager
	if m == nil {
		return true
	}
	if !m.resolveChanges() {
		return false
	}
	result, _, _ := editorDestroyWindow.Call(uintptr(m.window))
	return result != 0
}

func (m *panelManager) removePanel() {
	if m.creating {
		return
	}
	id, name := m.base.ID, m.base.Name
	if !m.confirm(fmt.Sprintf("Удалить панель «%s» и её назначения? Шаблоны сохранятся в библиотеке.", name)) {
		return
	}
	if err := m.commands.Remove(id); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.refresh("", "", 0)
	m.setStatus("Панель удалена.")
}

func (m *panelManager) command(id, notification uintptr) {
	if m.filling || m.confirming {
		return
	}
	switch id {
	case panelSelectID:
		if notification != 1 { // CBN_SELCHANGE
			return
		}
		selection := panelSelection(m.chooser, panelComboGet)
		if selection < 0 || selection >= len(m.panels) {
			return
		}
		selected := m.panels[selection].ID
		if selected == m.base.ID {
			return
		}
		if !m.resolveChanges() {
			procSendMessage.Call(uintptr(m.chooser), panelComboSet, uintptr(m.selectedPanelIndex()), 0)
			return
		}
		m.refresh(selected, "", 0)
	case panelCellID:
		if notification != 1 { // LBN_SELCHANGE
			return
		}
		index := panelSelection(m.cells, LB_GETCURSEL)
		if err := m.stageCell(); err != nil {
			procSendMessage.Call(uintptr(m.cells), LB_SETCURSEL, uintptr(m.currentCell), 0)
			m.setStatus(err.Error())
			return
		}
		top, _, _ := procSendMessage.Call(uintptr(m.cells), LB_GETTOPINDEX, 0, 0)
		m.rebuildCells()
		procSendMessage.Call(uintptr(m.cells), LB_SETTOPINDEX, top, 0)
		m.loadCell(index)
	case panelTemplateID:
		if notification == 1 {
			m.refreshPreview()
		}
	case panelCellIconID:
		if notification == 0x0200 { // EN_KILLFOCUS
			m.refreshPreview()
		}
	case panelNewID:
		if m.resolveChanges() {
			m.startNew()
			procSetFocus.Call(uintptr(m.name))
		}
	case panelSaveID:
		m.savePanel()
	case panelClearID:
		m.clearCell()
	case panelBrowseID:
		m.browseIcon()
	case panelDeleteID:
		m.removePanel()
	case panelOpenID:
		if !m.creating && CanClosePanelManager() {
			m.commands.Open(m.base.ID)
		}
	case panelCloseID:
		CanClosePanelManager()
	}
}

func panelManagerProc(hwnd syscall.Handle, msg, wParam, lParam uintptr) uintptr {
	if m := activePanelManager; m != nil && hwnd == m.window {
		switch msg {
		case 0x0111: // WM_COMMAND
			m.command(wParam&0xFFFF, (wParam>>16)&0xFFFF)
			return 0
		case WM_CLOSE:
			CanClosePanelManager()
			return 0
		case 0x0082: // WM_NCDESTROY
			activePanelManager = nil
			if m.previewIcon != 0 {
				panelDestroyIcon.Call(m.previewIcon)
			}
		}
	}
	result, _, _ := procDefWindowProc.Call(uintptr(hwnd), msg, wParam, lParam)
	return result
}

// HandlePanelMessage processes panel keyboard navigation on the Win32 UI
// thread before TranslateMessage or DispatchMessage.
func HandlePanelMessage(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) bool {
	if w := activePanelWindow; w != nil && hwnd == w.window && w.keyboard {
		switch msg {
		case WM_KEYDOWN, 0x0101: // WM_KEYUP
			return w.key(msg, wParam, lParam)
		case 0x0105: // WM_SYSKEYUP
			if w.pendingKey == wParam {
				w.pendingKey = 0
			}
		}
	}
	if msg != WM_KEYDOWN {
		return false
	}
	m := activePanelManager
	if m == nil {
		return false
	}
	child, _, _ := panelIsChild.Call(uintptr(m.window), uintptr(hwnd))
	if hwnd != m.window && child == 0 {
		return false
	}
	if m.confirming {
		return false
	}
	if hwnd == m.chooser || hwnd == m.template {
		if dropped, _, _ := procSendMessage.Call(uintptr(hwnd), panelComboDropped, 0, 0); dropped != 0 {
			return false
		}
	}
	switch wParam {
	case VK_ESCAPE:
		CanClosePanelManager()
		return true
	case 'S':
		if editorKeyPressed(0x11) {
			m.savePanel()
			return true
		}
	case 0x09: // Tab
		m.stepFocus(hwnd, editorKeyPressed(0x10))
		return true
	}
	return false
}

func (m *panelManager) stepFocus(current syscall.Handle, reverse bool) {
	order := []syscall.Handle{m.chooser, m.newButton, m.open, m.remove, m.name, m.rows, m.cols, m.hotkey,
		m.opacity, m.topmost, m.autoHide, m.labels, m.cells, m.template, m.label, m.icon, m.browse, m.clear, m.save, m.close}
	step, pos := 1, len(order)-1
	if reverse {
		step, pos = -1, 0
	}
	for i, control := range order {
		if current == control {
			pos = i
			break
		}
	}
	for range order {
		pos = (pos + step + len(order)) % len(order)
		if enabled, _, _ := panelIsEnabled.Call(uintptr(order[pos])); enabled != 0 {
			procSetFocus.Call(uintptr(order[pos]))
			return
		}
	}
}

func panelAddText(hwnd syscall.Handle, message uintptr, value string) {
	procSendMessage.Call(uintptr(hwnd), message, 0, uintptr(unsafe.Pointer(panelUTF16(value))))
}

func panelSelection(hwnd syscall.Handle, message uintptr) int {
	value, _, _ := procSendMessage.Call(uintptr(hwnd), message, 0, 0)
	return int(int32(value))
}

func panelEnableControl(hwnd syscall.Handle, enabled bool) {
	value := uintptr(0)
	if enabled {
		value = 1
	}
	panelEnable.Call(uintptr(hwnd), value)
}

func panelSetChecked(hwnd syscall.Handle, checked bool) {
	value := uintptr(0)
	if checked {
		value = BST_CHECKED
	}
	procSendMessage.Call(uintptr(hwnd), panelSetCheck, value, 0)
}

func panelChecked(hwnd syscall.Handle) bool {
	value, _, _ := procSendMessage.Call(uintptr(hwnd), BM_GETCHECK, 0, 0)
	return value == BST_CHECKED
}

func panelControlText(hwnd syscall.Handle) string {
	text, _ := editorReadControl(hwnd, 32767)
	return text
}

func panelString(value *string) string {
	if value != nil {
		return *value
	}
	return ""
}

func panelOptional(text string) *string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	return &text
}
