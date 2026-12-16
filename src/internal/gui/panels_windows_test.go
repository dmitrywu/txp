package gui

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"runtime"
	"testing"

	"txp/internal/model"
)

// Hidden windows exercise the Win32 styles and notifications without taking
// foreground focus or sending input to the user's desktop.
func TestPanelGridMouseActivationAndStableTemplateID(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := registerPanelClass(panelWorkClass, workingPanelProc, &panelWorkReady); err != nil {
		t.Fatal(err)
	}
	hwnd, err := createPanelWindow(panelWorkClass, "Panel grid test", panelNoActivate|panelToolWindow,
		panelCaption|panelSysMenu, 0, 0, 314, 179)
	if err != nil {
		t.Skipf("Win32 desktop unavailable: %v", err)
	}
	defer editorDestroyWindow.Call(uintptr(hwnd))

	first, second := "stable-template-first", "stable-template-second"
	caption := "Пользовательская подпись"
	p := model.Panel{
		Rows: 2, Columns: 3, AutoHide: true,
		Cells: []model.Cell{{TemplateID: &first}, {}, {}, {}, {TemplateID: &second, Label: &caption}, {}},
	}
	var inserted string
	var fromKeyboard bool
	w := &workingPanel{window: hwnd, panel: p, hover: -1, pressed: -1, selected: -1,
		insert: func(id string, keyboard bool) { inserted, fromKeyboard = id, keyboard }}
	w.buildCells([]PanelTemplate{{ID: second, Name: "Другой шаблон"}, {ID: first, Name: "Первый шаблон"}})
	activePanelWindow = w

	mouseActivate, _, _ := procSendMessage.Call(uintptr(hwnd), 0x0021, 0, 0)
	if mouseActivate != 3 {
		t.Fatalf("WM_MOUSEACTIVATE = %d, want MA_NOACTIVATE", mouseActivate)
	}
	rect := panelCellBounds(w.grid(), 1, 1, p.Rows, p.Columns)
	for _, point := range [][2]int32{{rect.left, rect.top}, {rect.right - 1, rect.bottom - 1}} {
		pos := uintptr(uint16(point[0])) | uintptr(uint16(point[1]))<<16
		if got := w.hit(pos); got != 4 {
			t.Fatalf("click at %v selected slot %d, want 4", point, got)
		}
	}
	pos := uintptr(uint16(rect.left)) | uintptr(uint16(rect.top))<<16
	procSendMessage.Call(uintptr(hwnd), 0x0201, 0, pos)
	procSendMessage.Call(uintptr(hwnd), WM_LBUTTONUP, 0, pos)
	if inserted != second || fromKeyboard || activePanelWindow != nil {
		t.Fatalf("inserted %q, keyboard mode %v, remaining panel %v", inserted, fromKeyboard, activePanelWindow != nil)
	}

	hwnd, err = createPanelWindow(panelWorkClass, "Panel grid keyboard test", panelToolWindow,
		panelCaption|panelSysMenu, 0, 0, 314, 179)
	if err != nil {
		t.Fatal(err)
	}
	defer editorDestroyWindow.Call(uintptr(hwnd))
	w.window, w.keyboard, w.panel.AutoHide = hwnd, true, false
	w.selected = 0
	activePanelWindow = w
	HandlePanelMessage(hwnd, WM_KEYDOWN, VK_DOWN, 0)
	HandlePanelMessage(hwnd, WM_KEYDOWN, 0x27, 0) // Right
	inserted = ""
	if !HandlePanelMessage(hwnd, WM_KEYDOWN, VK_RETURN, 0) ||
		!HandlePanelMessage(hwnd, WM_KEYDOWN, VK_RETURN, 1<<30) ||
		!HandlePanelMessage(hwnd, 0x0101, '5', 0) || inserted != "" || !w.keyboard {
		t.Fatal("press or repeat dispatched insertion before the matching release")
	}
	if !HandlePanelMessage(hwnd, 0x0101, VK_RETURN, 0) {
		t.Fatal("activation key release was not consumed")
	}
	if inserted != second || !fromKeyboard || activePanelWindow != w || w.keyboard {
		t.Fatalf("keyboard selection dispatched %q (keyboard %v), working grid did not return to mouse mode", inserted, fromKeyboard)
	}
}

func TestPanelManagerPersistsNamedTemplateAcrossGridResize(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := registerPanelClass(panelManagerClass, panelManagerProc, &panelManagerReady); err != nil {
		t.Fatal(err)
	}
	hwnd, err := createPanelWindow(panelManagerClass, "Panel manager test", 0,
		panelCaption|panelSysMenu, 0, 0, 672, 510)
	if err != nil {
		t.Skipf("Win32 desktop unavailable: %v", err)
	}
	defer editorDestroyWindow.Call(uintptr(hwnd))

	a, b := "a-template-stable-id", "b-template-stable-id"
	base := model.Panel{
		ID: "panel-stable-id", Name: "Шаблоны", Rows: 2, Columns: 2, Opacity: 1,
		Cells: make([]model.Cell, 4), ShowLabels: true,
	}
	persisted := base
	failed := true
	commands := PanelCommands{
		Snapshot: func() ([]model.Panel, []PanelTemplate) {
			return []model.Panel{persisted}, []PanelTemplate{{ID: b, Name: "Гамма"}, {ID: a, Name: "Альфа"}}
		},
		Save: func(before, after model.Panel) error {
			if !reflect.DeepEqual(before, persisted) {
				t.Fatalf("unexpected baseline: %+v", before)
			}
			if failed {
				return errors.New("ошибка записи для проверки")
			}
			persisted = after
			return nil
		},
	}
	m := &panelManager{window: hwnd, commands: commands, currentCell: -1}
	if err := m.createControls(); err != nil {
		t.Fatal(err)
	}
	activePanelManager = m
	m.refresh(base.ID, "", 3)
	if m.dirty() {
		t.Fatal("freshly loaded form reports changes")
	}
	if got := panelSelection(m.cells, LB_GETCURSEL); got != 3 {
		t.Fatalf("loaded slot %d, want 3", got)
	}
	procSendMessage.Call(uintptr(m.template), panelComboSet, uintptr(m.templateIDs[b]), 0)
	editorSetControlText(m.label, "Своя подпись 🚀")
	editorSetControlText(m.cols, "3")

	if m.savePanel() || !m.dirty() || !reflect.DeepEqual(base, persisted) {
		t.Fatal("failed save lost pending edits or changed persisted data")
	}
	failed = false
	if !m.savePanel() || m.dirty() {
		t.Fatalf("save failed or left pending edits: %s", panelControlText(m.status))
	}
	if persisted.Columns != 3 || len(persisted.Cells) != 6 {
		t.Fatalf("wrong resized grid: %+v", persisted)
	}
	cell := persisted.Cells[4]
	if panelString(cell.TemplateID) != b || panelString(cell.Label) != "Своя подпись 🚀" || m.currentCell != 4 {
		t.Fatalf("cell did not keep its coordinates across resize: %+v, selected %d", cell, m.currentCell)
	}
	_, dropped := resizePanelDraft(persisted, 1, 3)
	if dropped != 1 {
		t.Fatalf("shrink detects %d assigned slots lost, want 1", dropped)
	}
}

func TestPanelIconPreservesAspectAndAlpha(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 128})
	img.SetNRGBA(1, 0, color.NRGBA{G: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	decoded, err := decodePanelIcon(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	var pixels [panelIconSize * panelIconSize]uint32
	writePanelIconPixels(pixels[:], decoded)
	if pixels[0] != 0 || pixels[8*32] != 0x80800000 || pixels[8*32+31] != 0xff00ff00 || pixels[24*32] != 0 {
		t.Fatalf("unexpected BGRA thumbnail with letterboxing: %#x %#x %#x %#x",
			pixels[0], pixels[8*32], pixels[8*32+31], pixels[24*32])
	}
	handle, err := makePanelIcon(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, err := panelDestroyIcon.Call(handle); ok == 0 {
		t.Fatalf("failed to release owned icon: %v", err)
	}
}
