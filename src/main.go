package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"txp/internal/app"
	"txp/internal/config"
	"txp/internal/core"
	"txp/internal/engine"
	"txp/internal/gui"
	"txp/internal/hook"
	"txp/internal/model"
	winplat "txp/internal/platform/windows"
	"txp/internal/proto/insertproto"
	"txp/internal/proto/winadapter"
	"txp/internal/trigger"
)

const (
	version       = "0.6.0"
	title         = "TXP"
	uiWorkMessage = 0x8101
)

var (
	user32              = windows.NewLazySystemDLL("user32.dll")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	postMessage         = user32.NewProc("PostMessageW")
	postQuitMessage     = user32.NewProc("PostQuitMessage")
	windowThreadProcess = user32.NewProc("GetWindowThreadProcessId")
	getForeground       = user32.NewProc("GetForegroundWindow")
	messageBox          = user32.NewProc("MessageBoxW")
)

const helpText = `TXP [ключи] [config.txt или catalog.json]
Alt+Space — список шаблонов. Enter или назначенная клавиша — вставить.
Ctrl+F — поиск в списке. F2 — редактировать текст. Esc — скрыть список.
В редакторе Ctrl+S сохраняет правки.
-w, --window, /w       Показать список
-e, --exit, /e, -r     Завершить работающий TXP
-h, --help, /?         Справка
-v, --version, /v      Версия
-q, --quiet, /q        Тихий режим
--silent             Фоновый запуск
--paused             Запуск на паузе
--verbose            Диагностический журнал`

func main() {
	runtime.LockOSThread()
	attachOutput()
	cmd, err := app.ParseCLI(os.Args[1:], io.Discard)
	if err != nil {
		fmt.Fprintln(os.Stderr, err, "Справка: txp --help")
		os.Exit(2)
	}
	header := title + " " + version + " (c) dmut, 2026\nhttps://github.com/dmitrywu/txp"
	if cmd.ShowVersion || cmd.ShowHelp {
		fmt.Println(header)
		if cmd.ShowHelp {
			fmt.Println(helpText)
		}
		return
	}
	if err := run(cmd); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if !cmd.Silent && !cmd.Quiet && !cmd.Quit {
			winplat.ShowErrorMessageBox(title, err.Error())
		}
		os.Exit(1)
	}
}

func run(cmd app.CLICommand) error {
	if cmd.Quit {
		return requestExit()
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	paths := app.ResolvePaths(filepath.Dir(exe), cwd, cmd.ConfigArg, func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	})
	if paths.IsLegacyTXT && config.IsMigratedLegacyCatalog(paths.LegacyTXTPath, paths.CatalogPath) {
		paths.IsLegacyTXT = false
	}
	activePath := paths.CatalogPath
	if paths.IsLegacyTXT {
		activePath = paths.LegacyTXTPath
	}
	if hwnd := winplat.FindLegacySentinel(); hwnd != 0 {
		command := "PING"
		if cmd.ShowPicker {
			command = "SHOW"
		}
		reply, sent := winplat.SendInstanceCommand(command, activePath)
		if !sent || reply == 0 {
			return errors.New("запущенный экземпляр TXP не ответил")
		}
		if reply == winplat.CopyReplyMismatch {
			return errors.New("TXP уже открыт с другой библиотекой")
		}
		return nil
	}

	guard, err := winplat.AcquireInstanceMutex(winplat.LegacyMutexName)
	if err != nil {
		return err
	}
	defer guard.Release()
	replacer := winplat.WinFileReplacer{}
	prefs, prefsHash, prefsExists, prefsErr := app.LoadPreferencesSnapshot(paths.INIPath, replacer)
	savePreferences := func(next app.Preferences) error {
		hash, err := app.WritePreferencesIfUnchanged(paths.INIPath, next, replacer, prefsHash, prefsExists)
		if err != nil {
			return err
		}
		prefsHash, prefsExists = hash, true
		return nil
	}
	if _, _, canonical, err := winplat.ParseHotkey(prefs.Hotkey); err == nil {
		prefs.Hotkey = canonical
	} else {
		prefs.Hotkey = app.DefaultPreferences().Hotkey
		prefsErr = errors.Join(prefsErr, err)
	}
	if prefs.RunAsAdministrator && !windows.GetCurrentProcessToken().IsElevated() {
		// Release the mutex before starting the elevated process.
		guard.Release()
		return launchElevated(exe, cwd, os.Args[1:])
	}
	lock, err := winplat.AcquireLibraryLock(paths.LockPath)
	if err != nil {
		return fmt.Errorf("библиотека недоступна: %w", err)
	}
	defer lock.Release()

	logger := app.NewSafeLogger(io.Discard, false)
	if cmd.Verbose {
		writer, err := app.NewRotatingWriter(filepath.Join(paths.LogsDir, "txp.log"), app.MaxLogBytes, app.MaxLogBackups)
		if err != nil {
			return fmt.Errorf("не удалось открыть журнал: %w", err)
		}
		defer writer.Close()
		logger = app.NewSafeLogger(writer, true)
	}

	store := core.NewStore(paths.CatalogPath, paths.PanelsPath, paths.ExeDir, paths.BackupDir, replacer)
	var snapshot *core.RuntimeSnapshot
	if paths.IsLegacyTXT {
		snapshot, err = store.LoadLegacyCompatibility(paths.LegacyTXTPath)
	} else {
		snapshot, err = store.LoadFromDisk()
	}
	if err != nil {
		return fmt.Errorf("не удалось открыть библиотеку: %w", err)
	}

	if err := gui.Create(nil); err != nil {
		return err
	}
	owner := uintptr(gui.ClipboardOwner())
	if owner == 0 {
		return errors.New("не удалось создать системное окно TXP")
	}
	defer winplat.UnregisterSessionNotifications(owner)
	defer gui.RemoveTrayIcon()

	ctx, cancel := context.WithCancel(context.Background())
	provider := winadapter.NewWinContextProvider()
	clip := winadapter.NewWinClipboard(owner)
	executor := insertproto.NewExecutor(provider, clip, winadapter.NewWinInput(), insertproto.DefaultMaxSnapshotBytes)
	defer func() {
		cancel()
		deadline, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		if err := executor.Shutdown(deadline); err != nil {
			logger.Warn("shutdown", "error", err.Error())
		}
	}()

	var queue uiQueue
	post := func(work func()) {
		if ctx.Err() == nil {
			queue.push(work)
			postMessage.Call(owner, uiWorkMessage, 0, 0)
		}
	}
	rec := trigger.NewRecognizer(snapshot.Index)
	rec.SetPaused(cmd.Paused || !prefs.AutoExpand)
	stats := core.NewStatsTracker(paths.StatisticsPath, paths.BackupDir, snapshot.Catalog.LibraryID, prefs.Stats, replacer)
	var panels *panelRuntime
	refresh := func() {
		if current := store.Current(); current != nil {
			rec.SwapIndex(current.Index)
			gui.SetPickerItems(pickerItems(current.Catalog))
			stats.Rebind(store.StatsPath(), store.BackupDir(), current.Catalog.LibraryID)
			if panels != nil {
				panels.sync()
			}
		}
	}
	reload := func() error {
		_, err := store.ReloadCurrent()
		if err == nil {
			refresh()
		}
		return err
	}
	go config.WatchFilesDynamic(ctx, store.WatchPaths, 1500*time.Millisecond, func() {
		if _, err := store.ReloadCurrent(); err == nil {
			post(refresh)
		} else {
			logger.Warn("reload_failed")
		}
	})
	refresh()

	var target insertproto.TargetContext
	showPicker := func() {
		if !gui.IsVisible() {
			target = insertproto.TargetContext{}
			if current, err := provider.CurrentContext(); err == nil && current.ProcessID != uint32(os.Getpid()) {
				target = current
			}
		}
		gui.Show()
		if target.WindowID == 0 {
			gui.SetPickerStatus("Для вставки вызовите TXP из нужного поля. Копирование и редактор доступны.")
		}
	}
	report := func(library, id string, result insertproto.InsertReport, err error) {
		if err == nil && result.Input == insertproto.InputDispatched {
			if err := stats.RecordInsertDispatchedForLibrary(library, id, time.Now()); err != nil {
				logger.Warn("statistics_write_failed")
			}
		}
		logger.Info("insert", "input", string(result.Input), "clipboard", string(result.Clipboard), "reason", result.Reason)
		if message := insertProblem(result, err); message != "" {
			post(func() { reportProblem(message) })
		}
	}
	dispatchInsert := func(id string, selected insertproto.TargetContext, submit bool) {
		if selected.WindowID == 0 {
			reportProblem("Вызовите TXP из поля, в которое нужно вставить текст.")
			return
		}
		fresh, err := provider.CurrentContext()
		if err == nil && (fresh.NavGen != selected.NavGen || fresh.InputGen != selected.InputGen) {
			reportProblem("Вставка отменена: фокус или ввод изменились.")
			return
		}
		if foreground, _, _ := getForeground.Call(); foreground != selected.WindowID {
			winplat.AllowSetForeground(selected.ProcessID)
			winplat.BringWindowToForeground(selected.WindowID)
		}
		library := libraryID(store)
		go func() {
			deadline := time.Now().Add(220 * time.Millisecond)
			for ctx.Err() == nil {
				current, err := provider.CurrentContext()
				if err == nil && current == selected {
					if !provider.IsForegroundPasswordField() {
						result, err := store.ExecuteTemplateInsert(ctx, executor, id, 0, selected, submit)
						report(library, id, result, err)
						return
					}
					break
				}
				if time.Now().After(deadline) || (err == nil && (current.NavGen != selected.NavGen || current.InputGen != selected.InputGen)) {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			post(func() {
				reportProblem("Вставка отменена: исходное поле недоступно или изменилось.")
			})
		}()
	}
	insert := func(id string, submit bool) {
		selected := target
		target = insertproto.TargetContext{}
		if selected.WindowID == 0 {
			gui.Show()
		}
		dispatchInsert(id, selected, submit)
	}
	copyTemplate := func(id string) {
		library := libraryID(store)
		go func() {
			result, err := store.ExecuteTemplateCopy(ctx, executor, id, clip.ReadTextForVariable)
			if err == nil && result.Outcome == insertproto.CopySucceeded {
				if err := stats.RecordCopySucceededForLibrary(library, id, time.Now()); err != nil {
					logger.Warn("statistics_write_failed")
				}
			}
			post(func() {
				switch {
				case err != nil:
					reportProblem("Не удалось скопировать: " + err.Error())
				case result.Outcome == insertproto.CopySucceeded:
					gui.SetPickerStatus("Шаблон скопирован.")
				case result.Outcome == insertproto.CopyPartialOrUncertain:
					reportProblem("Полная запись в буфер обмена не подтверждена.")
				case result.BusyRejected:
					reportProblem("Другая операция TXP ещё выполняется.")
				default:
					reportProblem("Не удалось скопировать шаблон: " + result.Reason)
				}
			})
		}()
	}
	editTemplate := func(id string) {
		target = insertproto.TargetContext{}
		if err := openTemplateEditor(store, id, reload, refresh); err != nil {
			gui.Show()
			gui.SetPickerStatus("Не удалось открыть редактор: " + err.Error())
		}
	}

	hotkeys := winplat.NewHotKeyManager(owner)
	hotkeyID, _, hotkeyErr := hotkeys.RegisterOrSwap("picker", prefs.Hotkey)
	defer hotkeys.UnregisterAll()
	panels = &panelRuntime{
		hotkeys: hotkeys, store: store, provider: provider, refresh: refresh, insert: dispatchInsert,
		keys: make(map[int]string), specs: make(map[string]string), failed: make(map[string]string),
	}
	panels.sync()
	gui.ConfigurePanelIcons(store.ResolveSourcePath("."))
	openSettings := func() {
		view := prefs
		view.Submit = gui.SubmitAfterPaste()
		view.AutoStart = gui.IsAutoStartEnabled()
		startupBefore := view.AutoStart
		if err := gui.OpenSettingsWindow(view, func(draft app.Preferences) error {
			explicitLibrary := ""
			if cmd.ConfigArg != "" {
				explicitLibrary = store.ActiveCatalogPath()
			}
			next, err := applySettingsDraft(prefs, draft, draft.AutoStart != startupBefore, savePreferences, exe, explicitLibrary, hotkeys)
			if id, _, ok := hotkeys.Current("picker"); ok {
				hotkeyID, hotkeyErr = id, nil
			} else if err != nil {
				hotkeyErr = err
			}
			if err != nil {
				return err
			}
			if prefs.AutoExpand != next.AutoExpand {
				rec.SetPaused(!next.AutoExpand)
			}
			prefs = next
			startupBefore = next.AutoStart
			gui.SetSubmitAfterPaste(prefs.Submit)
			return nil
		}); err != nil {
			reportProblem("Не удалось открыть настройки: " + err.Error())
		}
	}
	openManager := func() {
		if err := showTemplateManager(store, paths, reload, refresh, func() {
			target = insertproto.TargetContext{}
			stats.Rebind(store.StatsPath(), store.BackupDir(), libraryID(store))
		}); err != nil {
			winplat.ShowErrorMessageBox(title, err.Error())
		}
	}
	openUsage := func() {
		err := gui.OpenUsageWindow(gui.UsageCommands{
			Load:    func() ([]gui.UsageRow, error) { return usageRows(store, stats) },
			Enabled: stats.IsEnabled,
			SetEnabled: func(enabled bool) error {
				next := prefs
				next.Stats = enabled
				if err := savePreferences(next); err != nil {
					return err
				}
				prefs = next
				stats.SetEnabled(enabled)
				return nil
			},
			Reset: stats.Reset,
		})
		if err != nil {
			reportProblem("Не удалось открыть статистику: " + err.Error())
		}
	}
	gui.ConfigureTray(gui.TrayActions{
		LibraryPath:     activePath,
		Show:            showPicker,
		Panels:          panels.openManager,
		BeforeMenu:      panels.beforeMenu,
		Settings:        openSettings,
		Manager:         openManager,
		Statistics:      openUsage,
		InsertTemplate:  insert,
		CopyTemplate:    copyTemplate,
		OnEditTemplate:  editTemplate,
		PreviewTemplate: func(id string) (string, error) { return previewTemplate(store, id) },
		TogglePause: func() {
			next := prefs
			next.AutoExpand = rec.IsPaused()
			rec.SetPaused(!next.AutoExpand)
			if err := savePreferences(next); err != nil {
				reportProblem("Режим изменён на этот сеанс. Настройки не сохранены: " + err.Error())
				return
			}
			prefs = next
		},
		IsPaused: rec.IsPaused,
		ToggleAdmin: func() {
			next := prefs
			next.RunAsAdministrator = !next.RunAsAdministrator
			if err := savePreferences(next); err != nil {
				reportProblem("Настройки запуска не сохранены: " + err.Error())
				return
			}
			prefs = next
			gui.Notify(title, "Настройка запуска применяется при следующем запуске.")
		},
		IsAdminStartup: func() bool { return prefs.RunAsAdministrator },
		Help: func() {
			body, _ := syscall.UTF16PtrFromString("TXP " + version + "\nhttps://github.com/dmitrywu/txp\n\n" + strings.Replace(helpText, "Alt+Space", prefs.Hotkey, 1))
			caption, _ := syscall.UTF16PtrFromString(title)
			messageBox.Call(0, uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(caption)), 0x40)
		},
		OnSessionLock: func() {
			rec.Reset()
			provider.BumpNavGen()
			target = insertproto.TargetContext{}
			panels.trayTarget = insertproto.TargetContext{}
			panels.keyboardTarget = insertproto.TargetContext{}
			gui.Hide()
			gui.HideActivePanel()
		},
		Reload: func() {
			if err := reload(); err != nil {
				reportProblem("Не удалось перечитать библиотеку: " + err.Error())
			} else {
				gui.SetPickerStatus("Библиотека перечитана.")
			}
		},
		OnHotKey: func(id int) {
			if id == hotkeyID {
				rec.Reset()
				showPicker()
				return
			}
			panels.onKey(id)
		},
		Exit: func() {
			if gui.CanCloseTextEditor() && gui.CanClosePanelManager() && gui.CanCloseSettingsWindow() && gui.CanCloseTemplateManager() {
				postQuitMessage.Call(0)
			}
		},
	})
	gui.SetSubmitAfterPaste(prefs.Submit)

	stopHook, err := hook.InstallRuntime(hook.RuntimeHooks{
		Recognizer: rec,
		Show:       func() { post(showPicker) },
		Hotkey: func(vk uint32, alt, control bool) bool {
			if vk != 0x20 || hotkeyErr == nil {
				return false
			}
			switch prefs.Hotkey {
			case "Ctrl+Space":
				return control && !alt
			case "Ctrl+Alt+Space":
				return control && alt
			case "Alt+Space":
				return alt && !control
			default:
				return false
			}
		},
		AllowExpand: func(foreground uintptr) bool {
			var pid uint32
			windowThreadProcess.Call(foreground, uintptr(unsafe.Pointer(&pid)))
			return pid != 0 && pid != uint32(os.Getpid()) && !rec.IsPaused() && !provider.IsForegroundPasswordStyleFast()
		},
		IsBusy:      executor.IsBusy,
		OnInputBump: provider.BumpInputGen,
		OnNavBump:   provider.BumpNavGen,
		OnMatch: func(match trigger.TriggerMatch) {
			fresh, err := provider.CurrentContext()
			if err != nil || provider.IsForegroundPasswordStyleFast() {
				return
			}
			submit := gui.SubmitAfterPaste()
			library := libraryID(store)
			go func() {
				result, err := store.ExecuteTemplateInsert(ctx, executor, match.TemplateID, match.Backspaces, fresh, submit)
				report(library, match.TemplateID, result, err)
			}()
		},
	})
	if err != nil {
		return fmt.Errorf("не удалось подключить обработку ввода: %w", err)
	}
	defer stopHook()

	if cmd.ShowPicker {
		showPicker()
	}
	if prefsErr != nil {
		reportProblem("Не удалось прочитать или создать настройки: " + prefsErr.Error())
	}
	if hotkeyErr != nil {
		logger.Warn("hotkey_fallback")
	}

	var msg hook.MSG
	for {
		result, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(result) {
		case 0:
			return nil
		case -1:
			return err
		}
		if msg.Message == uiWorkMessage && uintptr(msg.Hwnd) == owner {
			for _, work := range queue.take() {
				work()
			}
			continue
		}
		if gui.HandleEditorMessage(msg.Hwnd, msg.Message, msg.WParam, msg.LParam) ||
			gui.HandlePickerMessage(msg.Hwnd, msg.Message, msg.WParam, msg.LParam) ||
			gui.HandlePanelMessage(msg.Hwnd, msg.Message, msg.WParam, msg.LParam) ||
			gui.HandleSettingsMessage(msg.Hwnd, msg.Message, msg.WParam, msg.LParam) ||
			gui.HandleManagerMessage(msg.Hwnd, msg.Message, msg.WParam, msg.LParam) {
			continue
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

type uiQueue struct {
	mu      sync.Mutex
	pending []func()
}

func (q *uiQueue) push(work func()) {
	q.mu.Lock()
	q.pending = append(q.pending, work)
	q.mu.Unlock()
}

func (q *uiQueue) take() []func() {
	q.mu.Lock()
	defer q.mu.Unlock()
	pending := q.pending
	q.pending = nil
	return pending
}

func pickerItems(catalog *model.Catalog) []gui.PickerItem {
	if catalog == nil {
		return nil
	}
	out := make([]gui.PickerItem, 0, len(catalog.Templates))
	for _, tpl := range catalog.Templates {
		if !tpl.Enabled {
			continue
		}
		var first, key string
		if len(tpl.Triggers) > 0 {
			first = tpl.Triggers[0]
		}
		if tpl.Shortcut != nil {
			key = *tpl.Shortcut
		}
		out = append(out, gui.PickerItem{
			ID: tpl.ID, Name: tpl.Name, Trigger: first, Description: tpl.Description,
			Shortcut: key, Aliases: strings.Join(tpl.Triggers, " "),
		})
	}
	return out
}

func previewTemplate(store *core.Store, id string) (string, error) {
	tpl, _, found := store.FindTemplate(id)
	if !found {
		return "", core.ErrTemplateNotFound
	}
	raw, _, _, err := store.ReadSourceText(tpl)
	if err != nil {
		return "", err
	}
	preview, err := engine.InspectTemplate(raw, tpl.RenderMode)
	if err != nil {
		return "", err
	}
	if preview.NeedsClipboard {
		return "Предпросмотр без подстановки буфера обмена.\r\n\r\n" + preview.Text, nil
	}
	return preview.Text, nil
}

func reportProblem(message string) {
	gui.SetPickerStatus(message)
	if !gui.IsVisible() {
		gui.Notify(title, message)
	}
}

func insertProblem(result insertproto.InsertReport, err error) string {
	switch {
	case err != nil:
		return "Вставка не выполнена: " + err.Error()
	case result.BusyRejected:
		return "Другая операция TXP ещё выполняется."
	case result.Input == insertproto.InputDispatched && result.Clipboard == insertproto.ClipboardRestored &&
		result.PostAction != insertproto.PostActionFailed && result.PostAction != insertproto.PostActionSkipped:
		return ""
	case result.Input == insertproto.InputDispatched:
		return "Команда вставки отправлена. Состояние буфера или последующего действия: " +
			string(result.Clipboard) + ", " + string(result.PostAction) + "."
	case result.EventsAccepted != 0:
		return "Вставка выполнена частично или её результат неопределён. " + result.Reason
	default:
		return "Вставка отменена: " + result.Reason
	}
}

func openTemplateEditor(store *core.Store, id string, reload func() error, refresh func()) error {
	if store.IsLegacy() {
		path := store.ActiveCatalogPath()
		snapshot := store.Current()
		if snapshot == nil || snapshot.Catalog == nil {
			return core.ErrTemplateNotFound
		}
		index := -1
		for i, tpl := range snapshot.Catalog.Templates {
			if tpl.ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return core.ErrTemplateNotFound
		}
		entries, raw, err := config.ParseLegacyReadOnly(path)
		if err != nil {
			return err
		}
		if config.SHA256Hex(raw) != snapshot.CatalogSHA256 || index >= len(entries) {
			return errors.New("библиотека изменилась, перечитайте список и повторите выбор")
		}
		edit, err := config.OpenEditFromSnapshot(path, index, entries[index], snapshot.CatalogSHA256)
		if err != nil {
			return err
		}
		edit.SetReplacer(winplat.WinFileReplacer{})
		return gui.OpenTextEditor(snapshot.Catalog.Templates[index].Name, edit.Text, func(text string) (string, error) {
			if err := edit.Save(text); err != nil {
				return "", err
			}
			if err := reload(); err != nil {
				return "Текст записан. Список пока не обновлён: " + err.Error(), nil
			}
			return "Текст сохранён.", nil
		})
	}

	edit, err := store.BeginEdit(id)
	if err != nil {
		return err
	}
	return gui.OpenTextEditor(edit.Template.Name, edit.Text, func(text string) (string, error) {
		result := store.SaveEdit(edit, text)
		if result.Outcome != config.SaveVerified {
			if result.TextSaved {
				refresh()
			}
			return "", fmt.Errorf("сохранение (%s): %v", result.Outcome, result.Err)
		}
		refresh()
		return "Текст сохранён.", nil
	})
}

func launchElevated(exe, cwd string, args []string) error {
	escaped := make([]string, len(args))
	for i, arg := range args {
		escaped[i] = syscall.EscapeArg(arg)
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	path, _ := windows.UTF16PtrFromString(exe)
	params, _ := windows.UTF16PtrFromString(strings.Join(escaped, " "))
	workDir, _ := windows.UTF16PtrFromString(cwd)
	if err := windows.ShellExecute(0, verb, path, params, workDir, 1); err != nil {
		return fmt.Errorf("запуск от имени администратора: %w", err)
	}
	return nil
}

func requestExit() error {
	hwnd := winplat.FindLegacySentinel()
	if hwnd == 0 {
		if guard, err := winplat.AcquireInstanceMutex(winplat.LegacyMutexName); err == nil {
			guard.Release()
			return nil
		}
		return errors.New("работающий TXP пока не принимает команды")
	}
	var pid uint32
	windowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return errors.New("не удалось определить экземпляр TXP")
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	if sent, _, err := postMessage.Call(hwnd, 0x0010, 0, 0); sent == 0 {
		return fmt.Errorf("не удалось запросить выход: %w", err)
	}
	status, err := windows.WaitForSingleObject(process, 12000)
	if err != nil {
		return err
	}
	if status != windows.WAIT_OBJECT_0 {
		return errors.New("завершение TXP не подтверждено")
	}
	return nil
}
