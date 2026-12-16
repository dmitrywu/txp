package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"txp/internal/config"
	"txp/internal/core"
	"txp/internal/gui"
	"txp/internal/model"
	winplat "txp/internal/platform/windows"
	"txp/internal/proto/insertproto"
	"txp/internal/proto/winadapter"
)

type panelRuntime struct {
	store          *core.Store
	hotkeys        *winplat.HotKeyManager
	provider       *winadapter.WinContextProvider
	refresh        func()
	insert         func(string, insertproto.TargetContext, bool)
	trayTarget     insertproto.TargetContext
	keyboardTarget insertproto.TargetContext
	keys           map[int]string
	specs          map[string]string
	failed         map[string]string
}

func (p *panelRuntime) captureExternal() insertproto.TargetContext {
	target, err := p.provider.CurrentContext()
	if err != nil || target.ProcessID == uint32(os.Getpid()) || p.provider.IsForegroundPasswordField() {
		return insertproto.TargetContext{}
	}
	return target
}

func (p *panelRuntime) beforeMenu() {
	p.trayTarget = p.captureExternal()
}

func (p *panelRuntime) openManager() {
	target := p.trayTarget
	if err := gui.OpenPanelManager(gui.PanelCommands{
		Snapshot: p.snapshot,
		Create: func(name string, rows, cols int) error {
			_, result := p.store.CreatePanel(name, rows, cols)
			if err := verifiedSave(result); err != nil {
				return err
			}
			p.refresh()
			return nil
		},
		Save: p.save,
		Remove: func(id string) error {
			if err := verifiedSave(p.store.DeletePanel(id)); err != nil {
				return err
			}
			p.refresh()
			return nil
		},
		Open: func(id string) {
			p.present(id, false, target)
		},
	}); err != nil {
		reportProblem("Не удалось открыть панели: " + err.Error())
	}
}

func (p *panelRuntime) snapshot() ([]model.Panel, []gui.PanelTemplate) {
	snapshot := p.store.Current()
	if snapshot == nil || snapshot.Catalog == nil {
		return nil, nil
	}
	var panels []model.Panel
	if snapshot.Panels != nil {
		panels = make([]model.Panel, len(snapshot.Panels.Panels))
		for i, panel := range snapshot.Panels.Panels {
			panels[i] = core.ClonePanel(panel)
		}
	}
	templates := make([]gui.PanelTemplate, 0, len(snapshot.Catalog.Templates))
	for _, tpl := range snapshot.Catalog.Templates {
		if !tpl.Enabled {
			continue
		}
		var icon string
		if tpl.Icon != nil && *tpl.Icon != "" {
			icon = p.store.ResolveSourcePath(*tpl.Icon)
		}
		templates = append(templates, gui.PanelTemplate{ID: tpl.ID, Name: tpl.Name, Icon: icon})
	}
	return panels, templates
}

func (p *panelRuntime) present(id string, keyboard bool, target insertproto.TargetContext) {
	panels, templates := p.snapshot()
	var panel model.Panel
	for _, candidate := range panels {
		if candidate.ID == id {
			panel = candidate
			break
		}
	}
	if panel.ID == "" {
		reportProblem("Панель больше не существует.")
		return
	}
	for i, cell := range panel.Cells {
		if cell.Icon != nil && *cell.Icon != "" {
			path := p.store.ResolveSourcePath(*cell.Icon)
			panel.Cells[i].Icon = &path
		}
	}
	if err := gui.ShowPanel(panel, templates, keyboard, func(templateID string, fromKeyboard bool) {
		tpl, _, exists := p.store.FindTemplate(templateID)
		if !exists || !tpl.Enabled {
			reportProblem("Шаблон ячейки недоступен.")
			return
		}
		selected := target
		if !fromKeyboard {
			selected = p.captureExternal()
		}
		p.insert(templateID, selected, gui.SubmitAfterPaste())
	}); err != nil {
		reportProblem("Не удалось показать панель: " + err.Error())
	}
}

func (p *panelRuntime) onKey(id int) {
	if panelID, ok := p.keys[id]; ok {
		target := p.captureExternal()
		if target.WindowID == 0 && gui.KeyboardPanelActive() {
			target = p.keyboardTarget
		}
		p.keyboardTarget = target
		p.present(panelID, true, target)
	}
}

func (p *panelRuntime) save(before, after model.Panel) error {
	name := "panel:" + before.ID
	previous := panelHotkey(before)
	spec := panelHotkey(after)
	if spec != "" {
		_, _, canonical, err := winplat.ParseHotkey(spec)
		if err != nil {
			return err
		}
		after.Hotkey = &canonical
		spec = canonical
	} else {
		after.Hotkey = nil
	}
	if spec != "" && spec != previous {
		if _, _, err := p.hotkeys.RegisterOrSwap(name, spec); err != nil {
			return fmt.Errorf("сочетание %s недоступно: %w", spec, err)
		}
	}
	if err := verifiedSave(p.store.UpdatePanelIfUnchanged(before, after)); err != nil {
		if spec != "" && spec != previous {
			if previous == "" {
				p.hotkeys.Unregister(name)
			} else if _, _, rollbackErr := p.hotkeys.RegisterOrSwap(name, previous); rollbackErr != nil {
				err = errors.Join(err, fmt.Errorf("не удалось восстановить сочетание %s: %w", previous, rollbackErr))
			}
			p.sync()
		}
		return err
	}
	p.refresh()
	return nil
}

func (p *panelRuntime) sync() {
	panels, _ := p.snapshot()
	desired := make(map[string]string, len(panels))
	for _, panel := range panels {
		if spec := panelHotkey(panel); spec != "" {
			desired[panel.ID] = spec
		}
	}
	for id := range p.specs {
		if _, retained := desired[id]; !retained {
			p.hotkeys.Unregister("panel:" + id)
		}
	}
	clear(p.keys)
	clear(p.specs)
	for id, spec := range desired {
		name := "panel:" + id
		keyID, _, err := p.hotkeys.RegisterOrSwap(name, spec)
		if err != nil {
			if p.failed[id] != spec {
				reportProblem("Не удалось зарегистрировать клавишу панели: " + spec)
			}
			p.failed[id] = spec
			// Keep any previous registered ID operating on the same panel.
			if previousID, previousSpec, ok := p.hotkeys.Current(name); ok {
				p.keys[previousID] = id
				p.specs[id] = previousSpec
			}
			continue
		}
		delete(p.failed, id)
		p.keys[keyID] = id
		p.specs[id] = spec
	}
	for id := range p.failed {
		if _, present := desired[id]; !present {
			delete(p.failed, id)
		}
	}
}

func panelHotkey(panel model.Panel) string {
	if panel.Hotkey == nil {
		return ""
	}
	return strings.TrimSpace(*panel.Hotkey)
}

func verifiedSave(result config.SaveResult) error {
	if result.Outcome == config.SaveVerified {
		return nil
	}
	if result.Err != nil {
		return result.Err
	}
	return fmt.Errorf("сохранение не подтверждено (%s)", result.Outcome)
}
