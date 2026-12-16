package gui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"txp/internal/config"
	"txp/internal/model"
)

// ManagerCommands connects the manager to the active template catalog.
type ManagerCommands struct {
	List      func(query string) []model.Template
	Create    func(name string) (model.Template, error)
	Save      func(before, after model.Template) error
	Duplicate func(id string) (model.Template, error)
	Remove    func(id string) error
	EditText  func(id string)
	Import    func(folder string) (string, error)
}

const managerTitle = "TXP — Менеджер шаблонов"

const (
	managerSearchID = 601 + iota
	managerListID
	managerNewID
	managerCreateID
	managerDuplicateID
	managerRemoveID
	managerFolderID
	managerImportID
	managerSaveID
	managerEditTextID
	managerActivationID
	managerEnabledID
)

const (
	managerName = iota
	managerDescription
	managerTriggers
	managerShortcut
	managerCategory
	managerTags
	managerFieldCount
)

const (
	managerMinWidth   = 680
	managerMinHeight  = 560
	managerTextLimit  = 2 * config.DefaultMaxJSONBytes
	managerQueryLimit = 1024
	managerPathLimit  = 32767
	managerSingleLine = WS_BORDER | 0x0080 // ES_AUTOHSCROLL
	managerMultiLine  = WS_BORDER | WS_VSCROLL | editorEditStyle
	managerClick      = 0x00F5 // BM_CLICK
	managerSetCheck   = 0x00F1 // BM_SETCHECK
)

var (
	managerCurrent         *templateManager
	managerClassReady      bool
	managerEnableWindow    = user32.NewProc("EnableWindow")
	managerWindowEnabled   = user32.NewProc("IsWindowEnabled")
	managerIsIconic        = user32.NewProc("IsIconic")
	managerActivationModes = [...]struct {
		mode  model.ActivationMode
		label string
	}{
		{model.ActivationImmediate, "Сразу"},
		{model.ActivationSpace, "По пробелу"},
		{model.ActivationTab, "По Tab"},
		{model.ActivationEnter, "По Enter"},
		{model.ActivationManual, "Вручную"},
	}
)

type managerForm struct {
	text       [managerFieldCount]string
	activation model.ActivationMode
	enabled    bool
}

type templateManager struct {
	hwnd, search, list, newName, create, duplicate, remove, folder, importButton syscall.Handle
	activation, enabled, save, edit, status, activationLabel                     syscall.Handle
	fields, labels                                                               [managerFieldCount]syscall.Handle
	commands                                                                     ManagerCommands
	rows                                                                         []model.Template
	selected                                                                     model.Template
	baseline                                                                     managerForm
	query                                                                        string
	busy, changed                                                                bool
}

// OpenTemplateManager opens or activates the manager on the window thread.
func OpenTemplateManager(commands ManagerCommands) error {
	if m := managerCurrent; m != nil {
		m.activate()
		if !m.busy {
			m.busy = true
			m.refresh(m.selected.ID, m.changed)
			m.busy = false
		}
		return nil
	}
	if commands.List == nil {
		return errors.New("каталог шаблонов недоступен")
	}
	m, err := createTemplateManager(commands)
	if err != nil {
		return err
	}
	procShowWindow.Call(uintptr(m.hwnd), SW_SHOW)
	procSetForeground.Call(uintptr(m.hwnd))
	procSetFocus.Call(uintptr(m.search))
	return nil
}

func (m *templateManager) activate() {
	if minimized, _, _ := managerIsIconic.Call(uintptr(m.hwnd)); minimized != 0 {
		procShowWindow.Call(uintptr(m.hwnd), 9) // SW_RESTORE
	}
	procSetForeground.Call(uintptr(m.hwnd))
}

func createTemplateManager(commands ManagerCommands) (*templateManager, error) {
	instance, _, _ := procGetModuleHandle.Call(0)
	className, _ := syscall.UTF16PtrFromString("TXPTemplateManager")
	if !managerClassReady {
		cursor, _, _ := editorLoadCursor.Call(0, 32512) // IDC_ARROW
		wc := WNDCLASSEXW{
			LpfnWndProc:   syscall.NewCallback(managerWindowProc),
			HInstance:     syscall.Handle(instance),
			HCursor:       syscall.Handle(cursor),
			HbrBackground: 16, // COLOR_BTNFACE + 1
			LpszClassName: className,
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		if result, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); result == 0 {
			return nil, fmt.Errorf("не удалось зарегистрировать менеджер шаблонов: %w", err)
		}
		managerClassReady = true
	}

	title, _ := syscall.UTF16PtrFromString(managerTitle)
	screenWidth, _, _ := procGetMetrics.Call(SM_CXSCREEN)
	screenHeight, _, _ := procGetMetrics.Call(SM_CYSCREEN)
	width := max(managerMinWidth, min(890, int(screenWidth)-24))
	height := max(managerMinHeight, min(625, int(screenHeight)-64))
	hwnd, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)),
		0x00CF0000, // WS_OVERLAPPEDWINDOW
		uintptr(max(0, (int(screenWidth)-width)/2)), uintptr(max(0, (int(screenHeight)-height)/2)),
		uintptr(width), uintptr(height), 0, 0, instance, 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("не удалось открыть менеджер шаблонов: %w", err)
	}

	m := &templateManager{hwnd: syscall.Handle(hwnd), commands: commands, busy: true}
	managerCurrent = m
	if err := m.createControls(); err != nil {
		editorDestroyWindow.Call(hwnd)
		return nil, err
	}
	m.layout()
	m.refresh("", false)
	m.busy = false
	return m, nil
}

func (m *templateManager) createControls() error {
	const staticStyle = 0x80               // SS_NOPREFIX
	const comboStyle = WS_VSCROLL | 0x0003 // CBS_DROPDOWNLIST
	for _, control := range []struct {
		handle       *syscall.Handle
		class, label string
		style, id    uintptr
	}{
		{&m.search, "EDIT", "", managerSingleLine, managerSearchID},
		{&m.list, "LISTBOX", "", WS_BORDER | WS_VSCROLL | LBS_NOTIFY | 0x0100, managerListID}, // LBS_NOINTEGRALHEIGHT
		{&m.duplicate, "BUTTON", "Дублировать", 0, managerDuplicateID},
		{&m.remove, "BUTTON", "Удалить", 0, managerRemoveID},
		{&m.newName, "EDIT", "", managerSingleLine, managerNewID},
		{&m.create, "BUTTON", "Создать", 0, managerCreateID},
		{&m.folder, "EDIT", "", managerSingleLine, managerFolderID},
		{&m.importButton, "BUTTON", "Импорт", 0, managerImportID},
		{&m.activationLabel, "STATIC", "Активация триггера", staticStyle, 0},
		{&m.activation, "COMBOBOX", "", comboStyle, managerActivationID},
		{&m.enabled, "BUTTON", "Шаблон включён", BS_AUTOCHECKBOX, managerEnabledID},
		{&m.save, "BUTTON", "Сохранить (Ctrl+S)", 0, managerSaveID},
		{&m.edit, "BUTTON", "Изменить текст", 0, managerEditTextID},
		{&m.status, "STATIC", "", staticStyle, 0},
	} {
		*control.handle = editorControl(m.hwnd, control.class, control.label, control.style, control.id)
		if *control.handle == 0 {
			return errors.New("не удалось создать элемент менеджера шаблонов")
		}
	}
	for i, field := range [...]struct {
		label string
		style uintptr
	}{
		{"Название", managerSingleLine},
		{"Описание", managerMultiLine},
		{"Триггеры (по одному на строку)", managerMultiLine},
		{"Клавиша в списке (A–Z, 0–9)", managerSingleLine},
		{"Категория", managerSingleLine},
		{"Метки (по одной на строку)", managerMultiLine},
	} {
		m.labels[i] = editorControl(m.hwnd, "STATIC", field.label, staticStyle, 0)
		m.fields[i] = editorControl(m.hwnd, "EDIT", "", field.style, 0)
		if m.labels[i] == 0 || m.fields[i] == 0 {
			return errors.New("не удалось создать поля шаблона")
		}
		procSendMessage.Call(uintptr(m.fields[i]), editorLimitText, managerTextLimit, 0)
	}
	for _, entry := range []struct {
		handle syscall.Handle
		cue    string
		limit  uintptr
	}{
		{m.search, "Поиск шаблонов", managerQueryLimit},
		{m.newName, "Название нового шаблона", managerTextLimit},
		{m.folder, "Папка с файлами .txt и .md", managerPathLimit},
	} {
		cue, _ := syscall.UTF16PtrFromString(entry.cue)
		procSendMessage.Call(uintptr(entry.handle), pickerCueBanner, 1, uintptr(unsafe.Pointer(cue)))
		procSendMessage.Call(uintptr(entry.handle), editorLimitText, entry.limit, 0)
	}
	for _, mode := range managerActivationModes {
		label, _ := syscall.UTF16PtrFromString(mode.label)
		i, _, _ := procSendMessage.Call(uintptr(m.activation), 0x0143, 0, uintptr(unsafe.Pointer(label))) // CB_ADDSTRING
		if int32(i) < 0 {
			return errors.New("не удалось заполнить список способов активации")
		}
	}
	managerEnable(m.create, m.commands.Create != nil)
	managerEnable(m.newName, m.commands.Create != nil)
	managerEnable(m.importButton, m.commands.Import != nil)
	managerEnable(m.folder, m.commands.Import != nil)
	return nil
}

func (m *templateManager) layout() {
	var client [4]int32
	editorGetClientRect.Call(uintptr(m.hwnd), uintptr(unsafe.Pointer(&client)))
	w, h := int(client[2]), int(client[3])
	const margin, gap, editHeight = 12, 8, 24
	left := min(380, max(240, w/3))
	x := 2*margin + left
	right := w - x - margin
	editorPlace(m.search, margin, margin, left, editHeight)
	editorPlace(m.list, margin, 44, left, h-190)
	editorPlace(m.duplicate, margin, h-138, (left-gap)/2, 26)
	editorPlace(m.remove, margin+(left+gap)/2, h-138, left-(left+gap)/2, 26)
	editorPlace(m.newName, margin, h-104, left-86-gap, editHeight)
	editorPlace(m.create, margin+left-86, h-104, 86, editHeight)
	editorPlace(m.folder, margin, h-72, left-86-gap, editHeight)
	editorPlace(m.importButton, margin+left-86, h-72, 86, editHeight)

	y := margin
	field := func(i, px, width, height int) {
		editorPlace(m.labels[i], px, y, width, 18)
		editorPlace(m.fields[i], px, y+18, width, height)
	}
	multiline := 46 + max(0, h-520)/3
	field(managerName, x, right, editHeight)
	y += 49
	field(managerDescription, x, right, multiline)
	y += multiline + 25
	field(managerTriggers, x, right, multiline)
	y += multiline + 25
	half := (right - gap) / 2
	field(managerShortcut, x, half, editHeight)
	field(managerCategory, x+half+gap, right-half-gap, editHeight)
	y += 49
	field(managerTags, x, right, multiline)
	y += multiline + 25
	editorPlace(m.activationLabel, x, y, half, 18)
	editorPlace(m.activation, x, y+18, half, 170) // Includes space for the dropdown.
	editorPlace(m.enabled, x+half+gap, y+18, right-half-gap, editHeight)
	editorPlace(m.save, x, h-72, 155, 27)
	editorPlace(m.edit, x+155+gap, h-72, 145, 27)
	editorPlace(m.status, margin, h-30, w-2*margin, 19)
}

// HandleManagerMessage handles keyboard navigation on the window thread.
func HandleManagerMessage(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) bool {
	m := managerCurrent
	if m == nil || m.busy || msg != WM_KEYDOWN {
		return false
	}
	controls := [...]syscall.Handle{m.search, m.list, m.duplicate, m.remove, m.newName, m.create, m.folder, m.importButton,
		m.fields[managerName], m.fields[managerDescription], m.fields[managerTriggers], m.fields[managerShortcut],
		m.fields[managerCategory], m.fields[managerTags], m.activation, m.enabled, m.save, m.edit}
	index := -1
	if hwnd != m.hwnd {
		for i, child := range controls {
			if child == hwnd {
				index = i
				break
			}
		}
		if index < 0 {
			return false
		}
	}
	ctrl := editorKeyPressed(0x11) // VK_CONTROL
	switch {
	case wParam == 0x09 && !ctrl: // VK_TAB
		step := 1
		if editorKeyPressed(0x10) { // VK_SHIFT
			step = -1
			if index < 0 {
				index = 0
			}
		}
		for range controls {
			index = (index + step + len(controls)) % len(controls)
			if ok, _, _ := managerWindowEnabled.Call(uintptr(controls[index])); ok != 0 {
				procSetFocus.Call(uintptr(controls[index]))
				break
			}
		}
	case wParam == 'F' && ctrl:
		procSetFocus.Call(uintptr(m.search))
		procSendMessage.Call(uintptr(m.search), editorSetSel, 0, ^uintptr(0))
	case wParam == 'S' && ctrl:
		if lParam&(1<<30) == 0 {
			m.command(managerSaveID, 0, m.save)
		}
	case wParam == VK_ESCAPE:
		if hwnd == m.activation {
			dropped, _, _ := procSendMessage.Call(uintptr(m.activation), 0x0157, 0, 0) // CB_GETDROPPEDSTATE
			if dropped != 0 {
				return false
			}
		}
		CanCloseTemplateManager()
	case wParam == VK_RETURN && !ctrl:
		switch hwnd {
		case m.newName, m.create:
			if lParam&(1<<30) == 0 {
				procSendMessage.Call(uintptr(m.create), managerClick, 0, 0)
			}
		case m.folder, m.importButton:
			if lParam&(1<<30) == 0 {
				procSendMessage.Call(uintptr(m.importButton), managerClick, 0, 0)
			}
		case m.duplicate, m.remove, m.enabled, m.save, m.edit:
			if lParam&(1<<30) == 0 {
				procSendMessage.Call(uintptr(hwnd), managerClick, 0, 0)
			}
		case m.search:
			procSetFocus.Call(uintptr(m.list))
		default:
			return false
		}
	default:
		return false
	}
	return true
}

// CanCloseTemplateManager resolves unsaved metadata before closing.
func CanCloseTemplateManager() bool {
	m := managerCurrent
	if m == nil {
		return true
	}
	if m.busy {
		return false
	}
	m.busy = true
	defer func() { m.busy = false }()
	if !m.resolveDraft() {
		return false
	}
	ok, _, err := editorDestroyWindow.Call(uintptr(m.hwnd))
	if ok == 0 {
		m.showError(err)
	}
	return ok != 0
}

func managerWindowProc(hwnd syscall.Handle, msg, wParam, lParam uintptr) uintptr {
	if m := managerCurrent; m != nil && m.hwnd == hwnd {
		switch msg {
		case editorSize:
			if wParam != 1 { // SIZE_MINIMIZED
				m.layout()
			}
			return 0
		case editorMinMax:
			if lParam != 0 {
				info := (*[10]int32)(unsafe.Pointer(lParam))
				info[6], info[7] = managerMinWidth, managerMinHeight
			}
			return 0
		case 0x0006: // WM_ACTIVATE
			if wParam&0xffff != 0 && !m.busy {
				m.busy = true
				m.refresh(m.selected.ID, m.changed)
				m.busy = false
			}
		case editorCommand:
			if m.command(wParam&0xffff, (wParam>>16)&0xffff, syscall.Handle(lParam)) {
				return 0
			}
		case WM_CLOSE:
			CanCloseTemplateManager()
			return 0
		case editorNCDestroy:
			managerCurrent = nil
		}
	}
	result, _, _ := procDefWindowProc.Call(uintptr(hwnd), msg, wParam, lParam)
	return result
}

func (m *templateManager) command(id, notification uintptr, source syscall.Handle) bool {
	if m.busy || source == 0 {
		return true
	}
	m.busy = true
	defer func() { m.busy = false }()
	switch {
	case source == m.search && notification == pickerENChange:
		query, err := editorReadControl(m.search, managerQueryLimit)
		if err != nil {
			m.showError(err)
			return true
		}
		m.query = query
		m.refresh(m.selected.ID, m.selected.ID != "")
	case source == m.list && notification == pickerLBNSelChange:
		index, _, _ := procSendMessage.Call(uintptr(m.list), LB_GETCURSEL, 0, 0)
		if index < uintptr(len(m.rows)) {
			id := m.rows[index].ID
			if id != m.selected.ID {
				m.selectRow(m.selected.ID)
				if m.resolveDraft() {
					m.loadRow(id)
				}
			}
		}
	case source == m.list && notification == pickerLBNDblClick:
		m.editText()
	case source == m.activation && notification == 1, source == m.enabled && notification == 0:
		m.markChanged()
	case notification == pickerENChange:
		for _, field := range m.fields {
			if source == field {
				m.markChanged()
				break
			}
		}
	case notification == 0:
		switch id {
		case managerCreateID:
			m.createTemplate()
		case managerDuplicateID:
			m.duplicateTemplate()
		case managerRemoveID:
			m.removeTemplate()
		case managerSaveID:
			if err := m.saveMetadata(); err != nil {
				m.showError(err)
			}
		case managerEditTextID:
			m.editText()
		case managerImportID:
			m.importFolder()
		}
	default:
		return false
	}
	return true
}

func (m *templateManager) refresh(id string, keepDraft bool) {
	procSendMessage.Call(uintptr(m.list), 0x000B, 0, 0) // WM_SETREDRAW
	procSendMessage.Call(uintptr(m.list), LB_RESETCONTENT, 0, 0)
	m.rows = m.rows[:0]
	var selected model.Template
	singleLine := strings.NewReplacer("\r", " ", "\n", " ", "\t", " ", "\x00", "�")
	for _, template := range m.commands.List(m.query) {
		label := template.Name
		if len(template.Triggers) > 0 {
			label += " · " + template.Triggers[0]
		}
		if !template.Enabled {
			label += " (выключен)"
		}
		text, _ := syscall.UTF16PtrFromString(singleLine.Replace(label))
		index, _, _ := procSendMessage.Call(uintptr(m.list), LB_ADDSTRING, 0, uintptr(unsafe.Pointer(text)))
		if int32(index) < 0 {
			continue
		}
		m.rows = append(m.rows, template)
		if template.ID == id {
			selected = template
		}
	}
	if keepDraft {
		selected = m.selected
	} else {
		if selected.ID == "" && id != "" && strings.TrimSpace(m.query) != "" {
			for _, template := range m.commands.List("") {
				if template.ID == id {
					selected = template
					break
				}
			}
		}
		if selected.ID == "" && len(m.rows) != 0 {
			selected = m.rows[0]
		}
	}
	m.selectRow(selected.ID)
	procSendMessage.Call(uintptr(m.list), 0x000B, 1, 0) // WM_SETREDRAW
	pickerInvalidate.Call(uintptr(m.list), 0, 1)
	if !keepDraft {
		if err := m.loadForm(selected); err != nil {
			m.showError(err)
			return
		}
	}
	m.setStatus("")
}

func (m *templateManager) loadRow(id string) {
	for _, row := range m.rows {
		if row.ID == id {
			m.selectRow(id)
			if err := m.loadForm(row); err != nil {
				m.showError(err)
			} else {
				m.setStatus("")
			}
			return
		}
	}
}

func (m *templateManager) selectRow(id string) {
	index := ^uintptr(0)
	for i, template := range m.rows {
		if template.ID == id {
			index = uintptr(i)
			break
		}
	}
	procSendMessage.Call(uintptr(m.list), LB_SETCURSEL, index, 0)
}

func (m *templateManager) loadForm(template model.Template) error {
	for i, text := range [managerFieldCount]string{
		template.Name, template.Description, strings.Join(template.Triggers, "\n"), managerValue(template.Shortcut),
		managerValue(template.Category), strings.Join(template.Tags, "\n"),
	} {
		visible := strings.ReplaceAll(editorNormalize(text), "\n", "\r\n")
		if !editorSetControlText(m.fields[i], strings.ReplaceAll(visible, "\x00", "�")) {
			return errors.New("не удалось заполнить поля шаблона")
		}
	}
	activation := ^uintptr(0)
	for i, mode := range managerActivationModes {
		if mode.mode == template.Activation {
			activation = uintptr(i)
			break
		}
	}
	procSendMessage.Call(uintptr(m.activation), 0x014E, activation, 0) // CB_SETCURSEL
	check := uintptr(0)
	if template.Enabled {
		check = BST_CHECKED
	}
	procSendMessage.Call(uintptr(m.enabled), managerSetCheck, check, 0)
	form, err := m.readForm()
	if err != nil {
		return err
	}
	m.selected, m.baseline, m.changed = template, form, false
	m.enableFields()
	return nil
}

func (m *templateManager) enableFields() {
	selected := m.selected.ID != ""
	editable := selected && m.commands.Save != nil
	for _, field := range m.fields {
		managerEnable(field, editable)
	}
	managerEnable(m.activation, editable)
	managerEnable(m.enabled, editable)
	managerEnable(m.save, editable && m.changed)
	managerEnable(m.duplicate, selected && m.commands.Duplicate != nil)
	managerEnable(m.remove, selected && m.commands.Remove != nil)
	managerEnable(m.edit, selected && m.commands.EditText != nil)
}

func (m *templateManager) readForm() (managerForm, error) {
	var form managerForm
	for i, field := range m.fields {
		text, err := editorReadControl(field, managerTextLimit)
		if err != nil {
			return form, err
		}
		form.text[i] = editorNormalize(text)
	}
	activation, _, _ := procSendMessage.Call(uintptr(m.activation), 0x0147, 0, 0) // CB_GETCURSEL
	if activation < uintptr(len(managerActivationModes)) {
		form.activation = managerActivationModes[activation].mode
	}
	enabled, _, _ := procSendMessage.Call(uintptr(m.enabled), BM_GETCHECK, 0, 0)
	form.enabled = enabled == BST_CHECKED
	return form, nil
}

func (m *templateManager) markChanged() {
	if m.selected.ID != "" && m.commands.Save != nil {
		m.changed = true
		managerEnable(m.save, true)
		m.setStatus("")
	}
}

func (m *templateManager) saveMetadata() error {
	if !m.changed || m.selected.ID == "" || m.commands.Save == nil {
		return nil
	}
	form, err := m.readForm()
	if err != nil {
		return err
	}
	if form == m.baseline {
		m.changed = false
		managerEnable(m.save, false)
		m.setStatus("")
		return nil
	}
	updated, err := form.apply(m.selected, m.baseline)
	if err != nil {
		return err
	}
	if err := m.commands.Save(m.selected, updated); err != nil {
		return err
	}
	m.refresh(updated.ID, false)
	m.setStatus("Свойства шаблона сохранены.")
	return nil
}

func (form managerForm) apply(template model.Template, baseline managerForm) (model.Template, error) {
	if form.text[managerName] != baseline.text[managerName] {
		template.Name = strings.TrimSpace(form.text[managerName])
		if template.Name == "" {
			return template, errors.New("Введите название шаблона.")
		}
	}
	if form.text[managerDescription] != baseline.text[managerDescription] {
		template.Description = form.text[managerDescription]
	}
	if form.text[managerTriggers] != baseline.text[managerTriggers] {
		template.Triggers = managerLines(form.text[managerTriggers])
		for _, alias := range template.Triggers {
			if problem := model.ValidateTriggerAlias(alias); problem != "" {
				return template, fmt.Errorf("Триггер %q должен содержать от 1 до 128 символов без пробелов и управляющих знаков.", alias)
			}
		}
	}
	if form.text[managerShortcut] != baseline.text[managerShortcut] {
		key := strings.ToUpper(strings.TrimSpace(form.text[managerShortcut]))
		if key != "" && (len(key) != 1 || !(key[0] >= 'A' && key[0] <= 'Z' || key[0] >= '0' && key[0] <= '9')) {
			return template, errors.New("Укажите одну латинскую букву A–Z или цифру 0–9 для клавиши в списке.")
		}
		template.Shortcut = managerOptionalText(key)
	}
	if form.text[managerCategory] != baseline.text[managerCategory] {
		template.Category = managerOptionalText(strings.TrimSpace(form.text[managerCategory]))
	}
	if form.text[managerTags] != baseline.text[managerTags] {
		template.Tags = managerLines(form.text[managerTags])
	}
	if form.activation != baseline.activation {
		template.Activation = form.activation
	}
	if form.enabled != baseline.enabled {
		template.Enabled = form.enabled
	}
	return template, nil
}

func (m *templateManager) resolveDraft() bool {
	if !m.changed {
		return true
	}
	form, err := m.readForm()
	if err == nil && form == m.baseline {
		m.changed = false
		managerEnable(m.save, false)
		m.setStatus("")
		return true
	}
	m.activate()
	switch m.messageBox("Сохранить изменения свойств шаблона?", 0x03|0x30|0x200) { // YESNOCANCEL, warning, Cancel by default
	case 6: // IDYES
		if err := m.saveMetadata(); err != nil {
			m.showError(err)
			return false
		}
	case 7: // IDNO
		m.refresh(m.selected.ID, false)
	default:
		return false
	}
	return true
}

func (m *templateManager) createTemplate() {
	if m.commands.Create == nil {
		return
	}
	name, err := editorReadControl(m.newName, managerTextLimit)
	if err != nil {
		m.showError(err)
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		procSetFocus.Call(uintptr(m.newName))
		m.setStatus("Введите название нового шаблона.")
		return
	}
	if !m.resolveDraft() {
		return
	}
	template, err := m.commands.Create(name)
	if err != nil {
		m.showError(err)
		return
	}
	editorSetControlText(m.newName, "")
	m.showResult(template.ID, "Шаблон создан.")
}

func (m *templateManager) duplicateTemplate() {
	id := m.selected.ID
	if id == "" || m.commands.Duplicate == nil || !m.resolveDraft() {
		return
	}
	template, err := m.commands.Duplicate(id)
	if err != nil {
		m.showError(err)
		return
	}
	m.showResult(template.ID, "Копия шаблона создана.")
}

func (m *templateManager) removeTemplate() {
	if m.selected.ID == "" || m.commands.Remove == nil {
		return
	}
	question := fmt.Sprintf("Удалить шаблон «%s» из каталога?\nСвязанные файлы останутся на диске.", m.selected.Name)
	if m.changed {
		question += "\nЧерновик свойств шаблона будет удалён."
	}
	if m.messageBox(question, 0x04|0x30|0x100) != 6 { // YESNO, warning, No by default
		return
	}
	if err := m.commands.Remove(m.selected.ID); err != nil {
		m.showError(err)
		return
	}
	m.refresh("", false)
	m.setStatus("Шаблон удалён из каталога.")
}

func (m *templateManager) editText() {
	id := m.selected.ID
	if id != "" && m.commands.EditText != nil && m.resolveDraft() {
		m.commands.EditText(id)
	}
}

func (m *templateManager) importFolder() {
	if m.commands.Import == nil {
		return
	}
	folder, err := editorReadControl(m.folder, managerPathLimit)
	if err != nil {
		m.showError(err)
		return
	}
	folder = strings.Trim(strings.TrimSpace(folder), "\"")
	if !filepath.IsAbs(folder) {
		procSetFocus.Call(uintptr(m.folder))
		m.setStatus("Укажите полный путь к папке с файлами .txt и .md.")
		return
	}
	message, err := m.commands.Import(folder)
	if err != nil {
		m.showError(err)
		return
	}
	m.refresh(m.selected.ID, m.changed)
	if message != "" {
		m.messageBox(message, 0x40) // MB_ICONINFORMATION
	}
}

func (m *templateManager) showResult(id, message string) {
	m.refresh(id, false)
	row, _, _ := procSendMessage.Call(uintptr(m.list), LB_GETCURSEL, 0, 0)
	if row >= uintptr(len(m.rows)) && m.query != "" {
		m.query = ""
		editorSetControlText(m.search, "")
		m.refresh(id, false)
	}
	m.setStatus(message)
}

func (m *templateManager) setStatus(message string) {
	switch {
	case message != "":
	case m.changed:
		message = "Есть несохранённые свойства шаблона."
	case len(m.rows) == 0:
		if strings.TrimSpace(m.query) == "" {
			message = "В каталоге пока нет шаблонов."
		} else {
			message = "Шаблоны не найдены."
		}
	default:
		message = fmt.Sprintf("Шаблонов в списке: %d", len(m.rows))
	}
	if m.selected.ID != "" {
		visible, _, _ := procSendMessage.Call(uintptr(m.list), LB_GETCURSEL, 0, 0)
		if visible >= uintptr(len(m.rows)) {
			message += " Выбранный шаблон скрыт поиском."
		}
	}
	editorSetControlText(m.status, message)
}

func (m *templateManager) showError(err error) {
	m.setStatus("Действие не выполнено.")
	m.messageBox(err.Error(), 0x10) // MB_ICONERROR
}

func (m *templateManager) messageBox(message string, flags uintptr) uintptr {
	text, _ := syscall.UTF16PtrFromString(strings.ReplaceAll(message, "\x00", ""))
	title, _ := syscall.UTF16PtrFromString(managerTitle)
	result, _, _ := editorMessageBox.Call(uintptr(m.hwnd), uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), flags)
	return result
}

func managerEnable(control syscall.Handle, enabled bool) {
	var value uintptr
	if enabled {
		value = 1
	}
	managerEnableWindow.Call(uintptr(control), value)
}

func managerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func managerOptionalText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func managerLines(text string) []string {
	lines := strings.Split(text, "\n")
	values := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			values = append(values, line)
		}
	}
	return values
}
