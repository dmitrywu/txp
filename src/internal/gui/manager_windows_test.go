package gui

import (
	"errors"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"txp/internal/model"
)

func TestManagerKeepsDraftAndIdentityWhenFiltered(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const firstID, secondID = "первый", "второй"
	icon := "значок.ico"
	library := []model.Template{
		{ID: firstID, Name: "Образец", Enabled: true, Activation: model.ActivationImmediate, Tags: []string{"Метка"}},
		{ID: secondID, Name: "Образец", Description: "Исходное описание", Enabled: true, Activation: model.ActivationSpace,
			Source: model.NewFileSource(`шаблоны\исходник.md`), RenderMode: model.RenderLegacy, Icon: &icon, Favorite: true,
			Tags: []string{"Работа"}, Triggers: []string{";подпись", "a,b"}},
	}
	var refuseSave bool
	m, err := createTemplateManager(ManagerCommands{
		List: func(query string) []model.Template {
			var rows []model.Template
			for _, template := range library {
				if strings.Contains(template.Name, query) {
					rows = append(rows, template)
				}
			}
			return rows
		},
		Save: func(before, after model.Template) error {
			if before.ID != secondID || !reflect.DeepEqual(before, library[1]) || after.ID != before.ID {
				t.Fatal("metadata save targeted a different template or stale revision")
			}
			if refuseSave {
				return errors.New("конфликт записи")
			}
			library[1] = after
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// createTemplateManager does not display, activate or focus its window.
	defer func() {
		if managerCurrent == m {
			editorDestroyWindow.Call(uintptr(m.hwnd))
		}
	}()

	procSendMessage.Call(uintptr(m.list), LB_SETCURSEL, 1, 0)
	m.command(managerListID, pickerLBNSelChange, m.list)
	if m.selected.ID != secondID {
		t.Fatalf("selected %q, want %q", m.selected.ID, secondID)
	}
	const description = "Новая строка 🚀"
	input, _ := syscall.UTF16PtrFromString(description)
	field := uintptr(m.fields[managerDescription])
	procSendMessage.Call(field, editorSetSel, 0, ^uintptr(0))
	procSendMessage.Call(field, 0x00C2, 1, uintptr(unsafe.Pointer(input))) // EM_REPLACESEL
	if !m.changed {
		t.Fatal("editing properties did not mark the draft as changed")
	}
	if !editorSetControlText(m.search, "Другое") {
		t.Fatal("failed to populate native search control")
	}
	if len(m.rows) != 0 || !m.changed || m.selected.ID != secondID {
		t.Fatal("filtering replaced the selected template or its pending draft")
	}
	before := library[1]
	refuseSave = true
	if err := m.saveMetadata(); err == nil || !m.changed {
		t.Fatal("failed metadata save did not preserve the draft")
	}
	refuseSave = false
	m.busy = true
	err = m.saveMetadata()
	m.busy = false
	if err != nil {
		t.Fatal(err)
	}
	want := before
	want.Description = description
	if !reflect.DeepEqual(library[1], want) {
		t.Fatalf("metadata save modified unexpected fields: %+v", library[1])
	}
	if m.changed || m.selected.ID != secondID {
		t.Fatal("successful save did not preserve the selected template")
	}
	if !editorSetControlText(m.search, "") {
		t.Fatal("failed to clear native search control")
	}
	row, _, _ := procSendMessage.Call(uintptr(m.list), LB_GETCURSEL, 0, 0)
	if row >= uintptr(len(m.rows)) || m.rows[row].ID != secondID {
		t.Fatalf("restoring the search did not restore selection by ID: row %d", row)
	}
}
