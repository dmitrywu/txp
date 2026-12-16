package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"txp/internal/app"
	"txp/internal/config"
	"txp/internal/core"
	"txp/internal/gui"
	"txp/internal/model"
	winplat "txp/internal/platform/windows"
)

func prepareManagerMigration(store *core.Store, paths app.Paths) (*config.MigrationPlan, error) {
	before := store.Current()
	if before == nil || before.Catalog == nil || !store.IsLegacy() {
		return nil, errors.New("текущая TXT-библиотека недоступна")
	}
	opts := config.MigrationOptions{
		LegacyConfigArg: store.ActiveCatalogPath(),
		ExeDir:          paths.ExeDir,
		TargetCatalog:   paths.CatalogPath,
		Replacer:        winplat.WinFileReplacer{},
	}
	if _, err := os.Stat(paths.INIPath); err == nil {
		opts.LegacyINIPath = paths.INIPath
	}
	plan, err := config.PrepareMigration(opts)
	if err != nil {
		return nil, err
	}
	if err := preserveMigrationIDs(plan, before); err != nil {
		return nil, err
	}
	return plan, nil
}

func preserveMigrationIDs(plan *config.MigrationPlan, before *core.RuntimeSnapshot) error {
	if plan == nil || plan.Catalog == nil || before == nil || before.Catalog == nil ||
		plan.Revision.LegacyConfigSHA256 != before.CatalogSHA256 ||
		len(plan.Mappings) != len(plan.Catalog.Templates) ||
		len(plan.Mappings) != len(before.Catalog.Templates) {
		return errors.New("TXT-библиотека изменилась во время подготовки, перечитайте список")
	}
	seen := make(map[int]bool, len(plan.Mappings))
	for index, mapping := range plan.Mappings {
		oldIndex := mapping.LegacyIndex - 1
		if oldIndex < 0 || oldIndex >= len(before.Catalog.Templates) || seen[oldIndex] {
			return errors.New("не удалось сопоставить шаблоны с ячейками панелей")
		}
		seen[oldIndex] = true
		id := before.Catalog.Templates[oldIndex].ID
		plan.Mappings[index].TemplateID = id
		plan.Catalog.Templates[index].ID = id
	}
	plan.LibraryID = before.Catalog.LibraryID
	plan.Catalog.LibraryID = before.Catalog.LibraryID
	if issues := model.ValidateCatalog(plan.Catalog); len(issues) != 0 {
		return issues[0]
	}
	return nil
}

func confirmManagerMigration(plan *config.MigrationPlan) bool {
	summary := fmt.Sprintf("Для менеджера нужна библиотека JSON.\n\nШаблонов: %d\nНовый каталог: %s\nРезервная копия: %s\n\nИсходные файлы и назначения панелей сохранятся.",
		len(plan.Catalog.Templates), plan.TargetCatalog, plan.BackupDir)
	if len(plan.Warnings) > 0 {
		summary += fmt.Sprintf("\n\nПредупреждений: %d", len(plan.Warnings))
		for i, warning := range plan.Warnings {
			if i == 3 {
				break
			}
			summary += "\n" + warning
		}
	}
	text, _ := syscall.UTF16PtrFromString(summary + "\n\nПеренести библиотеку?")
	caption, _ := syscall.UTF16PtrFromString("TXP — перенос библиотеки")
	const confirmDefaultCancel = 0x0001 | 0x0020 | 0x0100
	result, _, _ := messageBox.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(caption)), confirmDefaultCancel)
	return result == 1
}

func showTemplateManager(store *core.Store, paths app.Paths, reload func() error, refresh func(), migrated func()) error {
	if store.IsLegacy() {
		if !gui.CanCloseTextEditor() || !gui.CanClosePanelManager() {
			return nil
		}
		plan, err := prepareManagerMigration(store, paths)
		if err != nil {
			return err
		}
		if !confirmManagerMigration(plan) {
			return nil
		}
		if err := config.CommitMigration(plan, false, winplat.WinFileReplacer{}); err != nil {
			reportProblem("Перенос библиотеки: " + err.Error())
			if plan.Stage != "published" {
				return nil
			}
		}
		if _, err := store.ActivateCatalog(plan.TargetCatalog, paths.PanelsPath, paths.BackupDir); err != nil {
			return fmt.Errorf("каталог записан, но не удалось переключить библиотеку: %w", err)
		}
		gui.UpdateLibraryPath(store.ActiveCatalogPath())
		migrated()
		refresh()
	}
	return gui.OpenTemplateManager(gui.ManagerCommands{
		List: store.ListTemplates,
		Create: func(name string) (model.Template, error) {
			tpl, err := model.NewTemplate(name, model.NewInlineSource(""))
			if err != nil {
				return model.Template{}, err
			}
			tpl.Activation = model.ActivationManual
			if err := verifiedSave(store.CreateTemplate(tpl)); err != nil {
				return model.Template{}, err
			}
			refresh()
			return tpl, nil
		},
		Save: func(before, after model.Template) error {
			if err := verifiedSave(store.UpdateTemplateIfUnchanged(before, after)); err != nil {
				return err
			}
			refresh()
			return nil
		},
		Duplicate: func(id string) (model.Template, error) {
			tpl, result := store.DuplicateTemplate(id, false)
			if err := verifiedSave(result); err != nil {
				return model.Template{}, err
			}
			refresh()
			return tpl, nil
		},
		Remove: func(id string) error {
			if err := verifiedSave(store.DeleteTemplate(id)); err != nil {
				return err
			}
			refresh()
			return nil
		},
		EditText: func(id string) {
			if err := openTemplateEditor(store, id, reload, refresh); err != nil {
				winplat.ShowErrorMessageBox(title, err.Error())
			}
		},
		Import: func(folder string) (string, error) {
			summary := store.ImportFromFolder(strings.TrimSpace(folder))
			if err := verifiedSave(summary.Save); err != nil {
				return "", err
			}
			refresh()
			message := fmt.Sprintf("Добавлено: %d. Пропущено: %d.", summary.Imported, summary.Skipped)
			if len(summary.Errors) > 0 {
				message += " " + strings.Join(summary.Errors, "; ")
			}
			return message, nil
		},
	})
}
