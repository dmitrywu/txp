package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"txp/internal/config"
	"txp/internal/engine"
	winplat "txp/internal/platform/windows"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	shell32              = syscall.NewLazyDLL("shell32.dll")
	advapi32             = syscall.NewLazyDLL("advapi32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	uxtheme              = syscall.NewLazyDLL("uxtheme.dll")
	procRegisterClass    = user32.NewProc("RegisterClassExW")
	procCreateWindow     = user32.NewProc("CreateWindowExW")
	procShowWindow       = user32.NewProc("ShowWindow")
	procSetForeground    = user32.NewProc("SetForegroundWindow")
	procSetFocus         = user32.NewProc("SetFocus")
	procDefWindowProc    = user32.NewProc("DefWindowProcW")
	procSendMessage      = user32.NewProc("SendMessageW")
	procGetMetrics       = user32.NewProc("GetSystemMetrics")
	procLoadIcon         = user32.NewProc("LoadIconW")
	procLoadImage        = user32.NewProc("LoadImageW")
	procGetSysColorBrush = user32.NewProc("GetSysColorBrush")
	procGetModuleHandle  = kernel32.NewProc("GetModuleHandleW")
	procSetBkMode        = gdi32.NewProc("SetBkMode")

	procShellNotifyIcon = shell32.NewProc("Shell_NotifyIconW")
	procCreatePopupMenu = user32.NewProc("CreatePopupMenu")
	procAppendMenu      = user32.NewProc("AppendMenuW")
	procTrackPopupMenu  = user32.NewProc("TrackPopupMenu")
	procGetCursorPos    = user32.NewProc("GetCursorPos")
	procDestroyMenu     = user32.NewProc("DestroyMenu")

	procRegCreateKeyEx  = advapi32.NewProc("RegCreateKeyExW")
	procRegOpenKeyEx    = advapi32.NewProc("RegOpenKeyExW")
	procRegSetValueEx   = advapi32.NewProc("RegSetValueExW")
	procRegQueryValueEx = advapi32.NewProc("RegQueryValueExW")
	procRegDeleteValue  = advapi32.NewProc("RegDeleteValueW")
	procRegCloseKey     = advapi32.NewProc("RegCloseKey")

	procSetWindowTheme = uxtheme.NewProc("SetWindowTheme")
)

const (
	WS_EX_TOPMOST     = 0x00000008
	WS_POPUP          = 0x80000000
	WS_BORDER         = 0x00800000
	WS_CHILD          = 0x40000000
	WS_VISIBLE        = 0x10000000
	WS_VSCROLL        = 0x00200000
	LBS_NOTIFY        = 0x0001
	LBS_USETABSTOPS   = 0x0080
	LB_ADDSTRING      = 0x0180
	LB_SETCURSEL      = 0x0186
	LB_GETCURSEL      = 0x0188
	LB_RESETCONTENT   = 0x0184
	LB_SETTABSTOPS    = 0x0192
	LB_GETTOPINDEX    = 0x018E
	LB_SETTOPINDEX    = 0x0197
	SW_SHOW           = 5
	SW_HIDE           = 0
	SM_CXSCREEN       = 0
	SM_CYSCREEN       = 1
	VK_UP             = 0x26
	VK_DOWN           = 0x28
	VK_RETURN         = 0x0D
	VK_ESCAPE         = 0x1B
	WM_KEYDOWN        = 0x0100
	WM_CLOSE          = 0x0010
	WM_CTLCOLORSTATIC = 0x0138
	TRANSPARENT       = 1

	BS_AUTOCHECKBOX = 0x00000003
	BM_GETCHECK     = 0x00F0
	BST_CHECKED     = 1

	NIM_ADD         = 0x00000000
	NIM_MODIFY      = 0x00000001
	NIM_DELETE      = 0x00000002
	NIF_MESSAGE     = 0x00000001
	NIF_ICON        = 0x00000002
	NIF_TIP         = 0x00000004
	WM_USER         = 0x0400
	WM_TRAYICON     = WM_USER + 1
	WM_RBUTTONUP    = 0x0205
	WM_LBUTTONUP    = 0x0202
	TPM_RETURNCMD   = 0x0100
	MF_STRING       = 0x00000000
	MF_CHECKED      = 0x00000008
	MF_POPUP        = 0x00000010
	MF_SEPARATOR    = 0x00000800
	IDI_APPLICATION = 32512

	menuExit       = 1
	menuAutoStart  = 2
	menuTemplates  = 3
	menuSettings   = 4
	menuShow       = 5
	menuManager    = 6
	menuPanels     = 7
	menuStatistics = 12
	menuPause      = 8
	menuReload     = 9
	menuAdmin      = 10
	menuHelp       = 11

	HKEY_CURRENT_USER       = 0x80000001
	KEY_QUERY_VALUE         = 0x0001
	KEY_SET_VALUE           = 0x0002
	REG_OPTION_NON_VOLATILE = 0
	REG_SZ                  = 1

	autoStartRunKey    = `Software\Microsoft\Windows\CurrentVersion\Run`
	autoStartValueName = `TXP`
)

type WNDCLASSEXW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     syscall.Handle
	HIcon         syscall.Handle
	HCursor       syscall.Handle
	HbrBackground syscall.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       syscall.Handle
}

type NOTIFYICONDATAW struct {
	CbSize           uint32
	Hwnd             syscall.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            syscall.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	TimeoutOrVersion uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     syscall.Handle
}

var (
	hwndSentinel syscall.Handle // Скрытое окно-маяк для FindWindow и WM_CLOSE
	hwndMain     syscall.Handle // Окно с попапом для списка шаблонов
	hwndList     syscall.Handle
	hwndSubmit   syscall.Handle
	guiVisible   bool
	guiTriggers  []config.Trigger // Отсортированный список триггеров
	guiMu        sync.RWMutex
	trayActions  TrayActions
	taskbarMsg   uint32
)

type TrayActions struct {
	Show, Edit, Manager, Panels, Settings, Statistics, Reload, Exit func()
	Insert                                                          func(config.Trigger)
	TogglePause                                                     func()
	IsPaused                                                        func() bool
	BeforeMenu                                                      func()
	OnSessionLock                                                   func()
	OnHotKey                                                        func(id int)
	LibraryPath                                                     string
	InsertTemplate                                                  func(id string, submit bool)
	OnEditTemplate, CopyTemplate                                    func(id string)
	PreviewTemplate                                                 func(id string) (string, error)
	ToggleAdmin, Help                                               func()
	IsAdminStartup                                                  func() bool
}

func ConfigureTray(actions TrayActions) {
	trayActions = actions
}

// Notify presents a non-activating tray balloon. Call from the UI queue so all
// tray state is owned by the same thread. Windows may suppress it by user policy.
func Notify(title, message string) bool {
	if hwndMain == 0 {
		return false
	}
	const nifInfo = 0x10
	const niifInfoNoSound = 0x01 | 0x10
	nid := NOTIFYICONDATAW{
		CbSize: uint32(unsafe.Sizeof(NOTIFYICONDATAW{})), Hwnd: hwndMain,
		UID: 1, UFlags: nifInfo, DwInfoFlags: niifInfoNoSound,
	}
	copyTrayText(nid.SzInfoTitle[:], title)
	copyTrayText(nid.SzInfo[:], message)
	ret, _, _ := procShellNotifyIcon.Call(1 /* NIM_MODIFY */, uintptr(unsafe.Pointer(&nid)))
	return ret != 0
}

// UpdateLibraryPath refreshes the tray's open-folder action after migration.
func UpdateLibraryPath(path string) { trayActions.LibraryPath = path }

func copyTrayText(dst []uint16, text string) {
	if len(dst) == 0 {
		return
	}
	u16, _ := syscall.UTF16FromString(strings.ReplaceAll(text, "\x00", ""))
	n := len(u16)
	if n > len(dst) {
		n = len(dst)
	}
	if n > 0 {
		n--
	} // reserve terminating NUL
	if n > 0 && u16[n-1] >= 0xD800 && u16[n-1] <= 0xDBFF {
		n--
	}
	copy(dst, u16[:n])
	dst[n] = 0
}

func ClipboardOwner() syscall.Handle { return hwndSentinel }

const ShowMessage = 0x8001

// Create регистрирует класс и создает главное окно со списком шаблонов
func Create(triggers []config.Trigger) error {
	// Сортировка: триггеры с горячими клавишами идут первыми по алфавиту, остальные — в конце
	sort.Slice(triggers, func(i, j int) bool {
		sI := strings.ToUpper(triggers[i].ShortcutKey)
		sJ := strings.ToUpper(triggers[j].ShortcutKey)
		if sI == "" && sJ != "" {
			return false
		}
		if sI != "" && sJ == "" {
			return true
		}
		if sI != sJ {
			return sI < sJ
		}
		return triggers[i].Trigger < triggers[j].Trigger
	})

	guiMu.Lock()
	guiTriggers = triggers
	guiMu.Unlock()

	className, _ := syscall.UTF16PtrFromString("TXPPopupV2")
	windowName, _ := syscall.UTF16PtrFromString("TXP — выбор шаблона")
	sentinelTitle, _ := syscall.UTF16PtrFromString("TXP_SENTINEL_v2")

	hInst, _, _ := procGetModuleHandle.Call(0)
	hIcon, _, _ := procLoadImage.Call(hInst, 101, 1, 32, 32, 0x00008000) // IMAGE_ICON = 1, LR_SHARED = 0x00008000
	hIconSm, _, _ := procLoadImage.Call(hInst, 101, 1, 16, 16, 0x00008000)
	if hIcon == 0 {
		hIcon, _, _ = procLoadIcon.Call(0, uintptr(IDI_APPLICATION))
		hIconSm = hIcon
	}

	var wc WNDCLASSEXW
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	wc.LpfnWndProc = syscall.NewCallback(WndProc)
	wc.LpszClassName = className
	wc.HbrBackground = syscall.Handle(6) // COLOR_WINDOW + 1
	wc.HIcon = syscall.Handle(hIcon)
	wc.HIconSm = syscall.Handle(hIconSm)
	wc.HInstance = syscall.Handle(hInst)

	if atom, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("регистрация окна Win32: %w", err)
	}

	// Создаём скрытое message-only окно-маяк с заголовком "TXP_SENTINEL_v2".
	// Оно обрабатывает WM_CLOSE для корректного завершения по ключу -r.
	// Родитель HWND_MESSAGE делает окно невидимым, но доступным через FindWindowExW.
	const HWND_MESSAGE = ^uintptr(2) // (HWND)(-3)
	hSentinel, _, createErr := procCreateWindow.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(sentinelTitle)),
		0,
		0, 0, 0, 0,
		HWND_MESSAGE, 0, hInst, 0,
	)
	if hSentinel == 0 {
		return fmt.Errorf("служебное окно Win32: %w", createErr)
	}
	hwndSentinel = syscall.Handle(hSentinel)
	taskbarMsg = winplat.RegisterTaskbarCreated()
	winplat.RegisterSessionNotifications(uintptr(hwndSentinel))

	screenWidth, _, _ := procGetMetrics.Call(SM_CXSCREEN)
	screenHeight, _, _ := procGetMetrics.Call(SM_CYSCREEN)
	winWidth := min(int32(800), max(int32(520), int32(screenWidth)-24))
	winHeight := min(int32(700), max(int32(330), int32(screenHeight)-100))
	posX := (int32(screenWidth) - winWidth) / 2
	posY := (int32(screenHeight) - winHeight) / 2

	hwnd, _, createErr := procCreateWindow.Call(
		uintptr(WS_EX_TOPMOST),
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowName)),
		uintptr(WS_POPUP|WS_BORDER),
		uintptr(posX), uintptr(posY), uintptr(winWidth), uintptr(winHeight),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("окно выбора Win32: %w", createErr)
	}
	hwndMain = syscall.Handle(hwnd)

	listClass, _ := syscall.UTF16PtrFromString("LISTBOX")
	hList, _, _ := procCreateWindow.Call(
		0,
		uintptr(unsafe.Pointer(listClass)),
		0,
		uintptr(WS_CHILD|WS_VISIBLE|LBS_NOTIFY|LBS_USETABSTOPS|WS_VSCROLL|WS_BORDER),
		10,
		10,
		uintptr(winWidth-25),
		uintptr(winHeight-65),
		uintptr(hwndMain),
		pickerLBNotifyID,
		0,
		0,
	)
	hwndList = syscall.Handle(hList)

	setListColumns()

	buttonClass, _ := syscall.UTF16PtrFromString("BUTTON")
	submitLabel, _ := syscall.UTF16PtrFromString("Вставить и нажать Enter")
	hSubmit, _, _ := procCreateWindow.Call(
		0,
		uintptr(unsafe.Pointer(buttonClass)),
		uintptr(unsafe.Pointer(submitLabel)),
		uintptr(WS_CHILD|WS_VISIBLE|BS_AUTOCHECKBOX),
		10,
		uintptr(winHeight-45),
		260,
		24,
		uintptr(hwndMain),
		0,
		0,
		0,
	)
	hwndSubmit = syscall.Handle(hSubmit)
	createPickerControls(int(winWidth), int(winHeight))
	if hwndList == 0 || hwndSubmit == 0 || pickerSearch == 0 || pickerStatus == 0 ||
		pickerCopyButton == 0 || pickerEditButton == 0 || pickerPreviewButton == 0 || pickerPreview == 0 {
		return fmt.Errorf("не удалось создать элементы окна выбора")
	}

	emptyTheme, _ := syscall.UTF16PtrFromString("")
	procSetWindowTheme.Call(uintptr(hwndSubmit), uintptr(unsafe.Pointer(emptyTheme)), uintptr(unsafe.Pointer(emptyTheme)))

	guiMu.RLock()
	for _, t := range guiTriggers {
		addTriggerToList(t)
	}
	guiMu.RUnlock()

	procSendMessage.Call(uintptr(hwndList), LB_SETCURSEL, 0, 0)

	// Добавляем иконку в системный трей
	AddTrayIcon()
	return nil
}

// Update перечитывает и обновляет список триггеров в GUI
func Update(triggers []config.Trigger) {
	// Сортировка: триггеры с горячими клавишами идут первыми по алфавиту, остальные — в конце
	sort.Slice(triggers, func(i, j int) bool {
		sI := strings.ToUpper(triggers[i].ShortcutKey)
		sJ := strings.ToUpper(triggers[j].ShortcutKey)
		if sI == "" && sJ != "" {
			return false
		}
		if sI != "" && sJ == "" {
			return true
		}
		if sI != sJ {
			return sI < sJ
		}
		return triggers[i].Trigger < triggers[j].Trigger
	})

	guiMu.Lock()
	if triggersEqual(guiTriggers, triggers) {
		guiMu.Unlock()
		return
	}
	guiTriggers = triggers
	guiMu.Unlock()

	// Если окно ListBox уже создано, обновляем его содержимое в реальном времени.
	// Метод SendMessageW потокобезопасен (потоки перенаправляются Windows).
	if hwndList != 0 {
		selected, _, _ := procSendMessage.Call(uintptr(hwndList), LB_GETCURSEL, 0, 0)
		topIndex, _, _ := procSendMessage.Call(uintptr(hwndList), LB_GETTOPINDEX, 0, 0)

		procSendMessage.Call(uintptr(hwndList), LB_RESETCONTENT, 0, 0)
		setListColumns()

		guiMu.RLock()
		for _, t := range guiTriggers {
			addTriggerToList(t)
		}
		guiMu.RUnlock()

		if len(triggers) > 0 {
			selectedIndex := int(selected)
			if selectedIndex < 0 || selectedIndex >= len(triggers) {
				selectedIndex = 0
			}

			scrollIndex := int(topIndex)
			if scrollIndex < 0 {
				scrollIndex = 0
			}
			if scrollIndex >= len(triggers) {
				scrollIndex = len(triggers) - 1
			}

			procSendMessage.Call(uintptr(hwndList), LB_SETCURSEL, uintptr(selectedIndex), 0)
			procSendMessage.Call(uintptr(hwndList), LB_SETTOPINDEX, uintptr(scrollIndex), 0)
		}
	}
}

func triggersEqual(a, b []config.Trigger) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func setListColumns() {
	tabStops := []int32{14, 63}
	procSendMessage.Call(uintptr(hwndList), LB_SETTABSTOPS, uintptr(len(tabStops)), uintptr(unsafe.Pointer(&tabStops[0])))
}

func addTriggerToList(t config.Trigger) {
	description := strings.ReplaceAll(t.Description, "\n", " ")
	displayStr := fmt.Sprintf("%s\t%s\t%s", strings.ToUpper(t.ShortcutKey), t.Trigger, description)
	utf16Str, _ := syscall.UTF16FromString(displayStr)
	procSendMessage.Call(uintptr(hwndList), LB_ADDSTRING, 0, uintptr(unsafe.Pointer(&utf16Str[0])))
}

// AddTrayIcon регистрирует иконку приложения в системном трее Windows
func AddTrayIcon() {
	hInst, _, _ := procGetModuleHandle.Call(0)
	hIcon, _, _ := procLoadImage.Call(hInst, 101, 1, 16, 16, 0x00008000) // IMAGE_ICON = 1, LR_SHARED = 0x00008000
	if hIcon == 0 {
		hIcon, _, _ = procLoadIcon.Call(0, uintptr(IDI_APPLICATION))
	}

	nid := NOTIFYICONDATAW{
		Hwnd:             hwndMain,
		UID:              1,
		UFlags:           NIF_MESSAGE | NIF_ICON | NIF_TIP,
		UCallbackMessage: WM_TRAYICON,
		HIcon:            syscall.Handle(hIcon),
	}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	copyToU16Array(nid.SzTip[:], "TXP - Text Expander")

	procShellNotifyIcon.Call(NIM_ADD, uintptr(unsafe.Pointer(&nid)))
}

// RemoveTrayIcon удаляет иконку из трея
func RemoveTrayIcon() {
	nid := NOTIFYICONDATAW{
		Hwnd: hwndMain,
		UID:  1,
	}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	procShellNotifyIcon.Call(NIM_DELETE, uintptr(unsafe.Pointer(&nid)))
}

func copyToU16Array(dst []uint16, src string) {
	u16, _ := syscall.UTF16FromString(src)
	copy(dst, u16)
}

// AutoStartRegisteredPath returns the cleaned executable path configured in HKCU Run for TXP, if any.
func AutoStartRegisteredPath() string {
	hKey, ok := openAutoStartKey(KEY_QUERY_VALUE)
	if !ok {
		return ""
	}
	defer closeRegistryKey(hKey)

	valueName, _ := syscall.UTF16PtrFromString(autoStartValueName)
	var dataType uint32
	var dataSize uint32
	ret, _, _ := procRegQueryValueEx.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(unsafe.Pointer(&dataType)),
		0,
		uintptr(unsafe.Pointer(&dataSize)),
	)
	if ret != 0 || dataSize < 2 || dataSize > 32768 {
		return ""
	}
	buf := make([]uint16, dataSize/2+1)
	ret, _, _ = procRegQueryValueEx.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(unsafe.Pointer(&dataType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&dataSize)),
	)
	if ret != 0 {
		return ""
	}
	raw := strings.TrimSpace(syscall.UTF16ToString(buf))
	if strings.HasPrefix(raw, `"`) {
		if end := strings.Index(raw[1:], `"`); end >= 0 {
			raw = raw[1 : 1+end]
		}
	} else if sp := strings.IndexByte(raw, ' '); sp > 0 {
		raw = raw[:sp]
	}
	if raw == "" {
		return ""
	}
	return filepath.Clean(raw)
}

// IsAutoStartEnabled проверяет, указывает ли запись автозапуска HKCU Run именно на текущий исполняемый файл.
func IsAutoStartEnabled() bool {
	regExe := AutoStartRegisteredPath()
	if regExe == "" {
		return false
	}
	curExe, err := os.Executable()
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(regExe), filepath.Clean(curExe))
}

// ToggleAutoStart переключает запуск TXP вместе с Windows.
func ToggleAutoStart() bool {
	if IsAutoStartEnabled() {
		return DisableAutoStart()
	}
	return EnableAutoStart()
}

// EnableAutoStart добавляет TXP в автозапуск текущего пользователя Windows.
func EnableAutoStart() bool {
	exePath, err := os.Executable()
	if err != nil {
		return false
	}

	hKey, ok := createAutoStartKey()
	if !ok {
		return false
	}
	defer closeRegistryKey(hKey)

	valueName, _ := syscall.UTF16PtrFromString(autoStartValueName)
	command := fmt.Sprintf("\"%s\"", exePath)
	data, err := syscall.UTF16FromString(command)
	if err != nil {
		return false
	}

	ret, _, _ := procRegSetValueEx.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		REG_SZ,
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)*2),
	)

	return ret == 0
}

// DisableAutoStart удаляет TXP из автозапуска текущего пользователя Windows.
func DisableAutoStart() bool {
	hKey, ok := openAutoStartKey(KEY_SET_VALUE)
	if !ok {
		return true
	}
	defer closeRegistryKey(hKey)

	valueName, _ := syscall.UTF16PtrFromString(autoStartValueName)
	ret, _, _ := procRegDeleteValue.Call(uintptr(hKey), uintptr(unsafe.Pointer(valueName)))
	return ret == 0 || ret == 2 // ERROR_FILE_NOT_FOUND
}

func createAutoStartKey() (syscall.Handle, bool) {
	subKey, _ := syscall.UTF16PtrFromString(autoStartRunKey)
	var hKey syscall.Handle
	ret, _, _ := procRegCreateKeyEx.Call(
		uintptr(HKEY_CURRENT_USER),
		uintptr(unsafe.Pointer(subKey)),
		0,
		0,
		REG_OPTION_NON_VOLATILE,
		KEY_SET_VALUE,
		0,
		uintptr(unsafe.Pointer(&hKey)),
		0,
	)
	return hKey, ret == 0
}

func openAutoStartKey(access uintptr) (syscall.Handle, bool) {
	subKey, _ := syscall.UTF16PtrFromString(autoStartRunKey)
	var hKey syscall.Handle
	ret, _, _ := procRegOpenKeyEx.Call(
		uintptr(HKEY_CURRENT_USER),
		uintptr(unsafe.Pointer(subKey)),
		0,
		access,
		uintptr(unsafe.Pointer(&hKey)),
	)
	return hKey, ret == 0
}

func closeRegistryKey(hKey syscall.Handle) {
	if hKey != 0 {
		procRegCloseKey.Call(uintptr(hKey))
	}
}

// Show makes the picker visible with initial focus on the list.
func Show() {
	if !guiVisible {
		if pickerActive && readPickerSearch() != "" {
			setPickerText(pickerSearch, "")
		}
		guiVisible = true
		procShowWindow.Call(uintptr(hwndMain), SW_SHOW)
		updatePickerPreview()
	}
	procSetForeground.Call(uintptr(hwndMain))
	procSetFocus.Call(uintptr(hwndList))
}

// Hide скрывает окно GUI
func Hide() {
	if !guiVisible {
		return
	}
	guiVisible = false
	pickerPendingKey = 0
	procShowWindow.Call(uintptr(hwndMain), SW_HIDE)
}

// IsVisible возвращает передвигаемое состояние видимости GUI
func IsVisible() bool {
	return guiVisible
}

// HandleKey перехватывает и обрабатывает клавиши для GUI
func HandleKey(vkCode uint32) bool {
	if !guiVisible {
		return false
	}

	guiMu.RLock()
	defer guiMu.RUnlock()

	// Проверяем, совпадает ли нажатая клавиша с какой-либо горячей клавишей
	for _, t := range guiTriggers {
		if t.ShortcutKey != "" {
			vk := getVKCode(t.ShortcutKey)
			if vkCode == vk {
				selected := t
				Hide()
				time.Sleep(100 * time.Millisecond)
				if trayActions.Insert != nil {
					go trayActions.Insert(selected)
				} else {
					PasteReplacement(selected.ReplaceText, 0)
				}
				return true
			}
		}
	}

	switch vkCode {
	case VK_RETURN:
		ret, _, _ := procSendMessage.Call(uintptr(hwndList), LB_GETCURSEL, 0, 0)
		idx := int(ret)
		if idx >= 0 && idx < len(guiTriggers) {
			selected := guiTriggers[idx]
			Hide()
			time.Sleep(100 * time.Millisecond)
			if trayActions.Insert != nil {
				go trayActions.Insert(selected)
			} else {
				PasteReplacement(selected.ReplaceText, 0)
			}
		}
		return true

	case VK_ESCAPE:
		Hide()
		return true

	case VK_UP, VK_DOWN:
		procSendMessage.Call(uintptr(hwndList), WM_KEYDOWN, uintptr(vkCode), 0)
		return true
	}

	return false
}

// SubmitAfterPaste возвращает режим вставки: только вставить или вставить и нажать Enter.
func SubmitAfterPaste() bool {
	if hwndSubmit == 0 {
		return false
	}
	ret, _, _ := procSendMessage.Call(uintptr(hwndSubmit), BM_GETCHECK, 0, 0)
	return ret == BST_CHECKED
}

// SetSubmitAfterPaste applies the saved checkbox state on the window thread.
func SetSubmitAfterPaste(enabled bool) {
	var state uintptr
	if enabled {
		state = BST_CHECKED
	}
	procSendMessage.Call(uintptr(hwndSubmit), 0x00F1, state, 0) // BM_SETCHECK
}

// PasteReplacement вставляет шаблон, заменяя уже набранные символы триггера.
func PasteReplacement(text string, backspaces int) {
	if engine.PasteText(hwndSentinel, engine.Evaluate(text), backspaces) && SubmitAfterPaste() {
		time.Sleep(120 * time.Millisecond)
		engine.SendEnter()
	}
}

func getVKCode(shortcut string) uint32 {
	if len(shortcut) == 0 {
		return 0
	}
	char := strings.ToUpper(shortcut)[0]
	return uint32(char)
}

// WndProc обрабатывает сообщения окна, включая события трея и закрытия
func WndProc(hwnd syscall.Handle, msg uintptr, wParam uintptr, lParam uintptr) uintptr {
	switch msg {
	case pickerWMCommand:
		if hwnd == hwndMain && pickerCommand(wParam&0xffff, (wParam>>16)&0xffff, syscall.Handle(lParam)) {
			return 0
		}

	case pickerWMActivate:
		if hwnd == hwndMain && wParam&0xffff == 0 { // WA_INACTIVE
			pickerPendingKey = 0
		}

	case WM_TRAYICON:
		if lParam == WM_LBUTTONUP {
			if trayActions.Show != nil {
				trayActions.Show()
			} else {
				Show()
			}
			return 0
		} else if lParam == WM_RBUTTONUP {
			if trayActions.BeforeMenu != nil {
				trayActions.BeforeMenu()
			}
			hMenu, _, _ := procCreatePopupMenu.Call()
			if hMenu != 0 {
				defer procDestroyMenu.Call(hMenu)

				addTrayMenuItem(hMenu, menuShow, "Показать шаблоны")
				if trayActions.Panels != nil {
					addTrayMenuItem(hMenu, menuPanels, "Панели")
				}
				if trayActions.Settings != nil {
					addTrayMenuItem(hMenu, menuSettings, "Настройки")
				}
				if trayActions.Manager != nil {
					addTrayMenuItem(hMenu, menuManager, "Менеджер шаблонов")
				}
				if trayActions.Statistics != nil {
					addTrayMenuItem(hMenu, menuStatistics, "Статистика")
				}
				if trayActions.Edit != nil {
					addTrayMenuItem(hMenu, menuTemplates, "Редактор шаблонов")
				}
				if trayActions.TogglePause != nil {
					addTrayToggle(hMenu, menuPause, "Пауза автозамены", trayActions.IsPaused != nil && trayActions.IsPaused())
				}
				if trayActions.Reload != nil {
					addTrayMenuItem(hMenu, menuReload, "Перезагрузить каталог")
				}
				if trayActions.Settings == nil {
					addTrayToggle(hMenu, menuAutoStart, "Запускать вместе с Windows", IsAutoStartEnabled())
					if trayActions.ToggleAdmin != nil {
						addTrayToggle(hMenu, menuAdmin, "Запускать от имени администратора", trayActions.IsAdminStartup != nil && trayActions.IsAdminStartup())
					}
				}
				if trayActions.Help != nil {
					addTrayMenuItem(hMenu, menuHelp, "Справка")
				}
				procAppendMenu.Call(hMenu, MF_SEPARATOR, 0, 0)
				exitText, _ := syscall.UTF16PtrFromString("Выход")
				procAppendMenu.Call(hMenu, MF_STRING, menuExit, uintptr(unsafe.Pointer(exitText)))

				var pos struct{ X, Y int32 }
				procGetCursorPos.Call(uintptr(unsafe.Pointer(&pos)))

				procSetForeground.Call(uintptr(hwndMain))

				cmd, _, _ := procTrackPopupMenu.Call(
					hMenu,
					TPM_RETURNCMD,
					uintptr(pos.X),
					uintptr(pos.Y),
					0,
					uintptr(hwndMain),
					0,
				)

				switch cmd {
				case menuShow:
					if trayActions.Show != nil {
						trayActions.Show()
					}
				case menuManager:
					if trayActions.Manager != nil {
						trayActions.Manager()
					}
				case menuPanels:
					if trayActions.Panels != nil {
						trayActions.Panels()
					}
				case menuTemplates:
					trayActions.Edit()
				case menuPause:
					if trayActions.TogglePause != nil {
						trayActions.TogglePause()
					}
				case menuReload:
					if trayActions.Reload != nil {
						trayActions.Reload()
					}
				case menuSettings:
					trayActions.Settings()
				case menuStatistics:
					trayActions.Statistics()
				case menuAutoStart:
					ToggleAutoStart()
				case menuAdmin:
					trayActions.ToggleAdmin()
				case menuHelp:
					trayActions.Help()
				case menuExit:
					requestExit()
				}
			}
			return 0
		}

	case WM_CTLCOLORSTATIC:
		hdc := wParam
		procSetBkMode.Call(hdc, TRANSPARENT)
		hBrush, _, _ := procGetSysColorBrush.Call(5) // COLOR_WINDOW = 5
		return hBrush

	case ShowMessage:
		if trayActions.Show != nil {
			trayActions.Show()
		} else {
			Show()
		}
		return 0

	case winplat.WMHotKey:
		if trayActions.OnHotKey != nil {
			trayActions.OnHotKey(int(wParam))
		}
		return 0

	case winplat.WMWTSSession:
		if wParam == winplat.WTSSessionLock && trayActions.OnSessionLock != nil {
			trayActions.OnSessionLock()
		}
		return 0

	case winplat.WMPowerBroadcast:
		if wParam == winplat.PBTAPMSuspend && trayActions.OnSessionLock != nil {
			trayActions.OnSessionLock()
		}
		return 1

	case winplat.WMCopyData:
		if lParam == 0 {
			return 0
		}
		cds := (*winplat.CopyDataStruct)(unsafe.Pointer(lParam))
		if cds.DwData != winplat.CopyDataMagic || cds.CbData == 0 || cds.CbData > 32768 || cds.LpData == 0 {
			return 0
		}
		raw := unsafe.Slice((*byte)(unsafe.Pointer(cds.LpData)), cds.CbData)
		cmd, reqLib, ok := winplat.DecodeInstanceCommand(raw)
		if !ok {
			return 0
		}
		if cmd != "QUIT" && trayActions.LibraryPath != "" && reqLib != "" {
			if !strings.EqualFold(filepath.Clean(trayActions.LibraryPath), filepath.Clean(reqLib)) {
				return winplat.CopyReplyMismatch
			}
		}
		switch cmd {
		case "SHOW":
			if trayActions.Show != nil {
				trayActions.Show()
			} else {
				Show()
			}
		case "MANAGER":
			if trayActions.Manager != nil {
				trayActions.Manager()
			} else if trayActions.Show != nil {
				trayActions.Show()
			}
		case "QUIT":
			requestExit()
		}
		return winplat.CopyReplyOK

	case WM_CLOSE:
		if hwnd == hwndMain {
			Hide()
		} else {
			requestExit()
		}
		return 0
	}

	if taskbarMsg != 0 && uint32(msg) == taskbarMsg {
		AddTrayIcon()
		return 0
	}

	ret, _, _ := procDefWindowProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func requestExit() {
	if trayActions.Exit != nil {
		trayActions.Exit()
		return
	}
	RemoveTrayIcon()
	os.Exit(0)
}

func addTrayMenuItem(menu, command uintptr, label string) {
	name, _ := syscall.UTF16PtrFromString(label)
	procAppendMenu.Call(menu, MF_STRING, command, uintptr(unsafe.Pointer(name)))
}

func addTrayToggle(menu, command uintptr, label string, checked bool) {
	flags := uintptr(MF_STRING)
	if checked {
		flags |= MF_CHECKED
	}
	name, _ := syscall.UTF16PtrFromString(label)
	procAppendMenu.Call(menu, flags, command, uintptr(unsafe.Pointer(name)))
}
