package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Trigger описывает один триггер автозамены
type Trigger struct {
	Trigger     string // Строка-триггер, например ":psyan"
	Description string // Описание (необязательное)
	ShortcutKey string // Горячая клавиша в GUI, например "A"
	Source      string // "replace" (по умолчанию) или имя файла
	Replace     string // Текст замены или имя файла
	ReplaceText string // Вычисленный текст для замены
}

// defaultConfig — содержимое конфига по умолчанию
const defaultConfig = `[trigger]: :date
key: D
description: Текущая дата
replace: {{date}}

[trigger]: :hello
key: H
description: Приветствие
replace: Здравствуйте, рады вас приветствовать.

[trigger]: :sign
key: S
description: Подпись
replace: С уважением, команда проекта.

[trigger]: :txp
replace: Привет от TXP - Text Expander.

[trigger]: :shrug
replace: ¯\_(ツ)_/¯
`

// Load загружает триггеры из текстового конфигурационного файла.
// Если файл отсутствует, он создается со значениями по умолчанию.
func Load(path string) ([]Trigger, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		result := SafeSave(SafeSaveOptions{TargetPath: path, Data: []byte(defaultConfig), ExpectedAbsent: true, AllowCreateNew: true})
		if result.Outcome != SaveVerified && !errors.Is(result.Err, ErrExternalConflict) {
			return nil, result.Err
		}
	}

	triggers, err := parseFile(path)
	if err != nil {
		return nil, err
	}

	for i := range triggers {
		t := &triggers[i]
		text := t.Replace

		// Определяем источник данных для замены
		source := strings.TrimSpace(strings.ToLower(t.Source))

		if source == "" || source == "replace" {
			// Текст берется напрямую из поля replace
			t.ReplaceText = text
		} else {
			// source содержит имя файла — читаем его содержимое
			fileName := strings.TrimSpace(t.Source)
			filePath := ResolveLegacySourcePath(path, fileName)
			data, err := ReadLimitedSource(filePath, DefaultMaxSourceBytes)
			if err != nil {
				return nil, fmt.Errorf("template %q source %s: %w", t.Trigger, fileName, err)
			}
			if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
				return nil, fmt.Errorf("template %q source is not UTF-8 text without NUL", t.Trigger)
			}
			t.ReplaceText = string(data)
		}
	}

	return triggers, nil
}

// parseFile разбирает конфигурационный файл построчно
func parseFile(path string) ([]Trigger, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return parse(file)
}

func parse(reader io.Reader) ([]Trigger, error) {
	var triggers []Trigger
	var current *Trigger
	var lastField string // какое поле было последним для многострочности

	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		line := scanner.Text()

		// Начало нового блока триггера
		if strings.HasPrefix(line, "[trigger]:") {
			// Сохраняем предыдущий триггер, если был
			if current != nil {
				current.Replace = strings.TrimRight(current.Replace, "\n")
				triggers = append(triggers, *current)
			}
			key := strings.TrimSpace(strings.TrimPrefix(line, "[trigger]:"))
			current = &Trigger{Trigger: key}
			lastField = ""
			continue
		}

		// Если мы ещё не внутри блока, пропускаем строку
		if current == nil {
			continue
		}

		// Проверяем известные поля
		if strings.HasPrefix(line, "key:") {
			current.ShortcutKey = strings.TrimSpace(strings.TrimPrefix(line, "key:"))
			lastField = "key"
			continue
		}
		if strings.HasPrefix(line, "description:") {
			current.Description = strings.TrimSpace(strings.TrimPrefix(line, "description:"))
			lastField = "description"
			continue
		}
		if strings.HasPrefix(line, "source:") {
			current.Source = strings.TrimSpace(strings.TrimPrefix(line, "source:"))
			lastField = "source"
			continue
		}
		if strings.HasPrefix(line, "replace:") {
			current.Replace = strings.TrimSpace(strings.TrimPrefix(line, "replace:"))
			lastField = "replace"
			continue
		}

		// Пустая строка между блоками — если не внутри replace, считаем разделителем
		if strings.TrimSpace(line) == "" {
			if lastField == "replace" {
				current.Replace += "\n"
			}
			continue
		}

		// Многострочное продолжение — добавляем к последнему активному полю
		if lastField == "replace" {
			current.Replace += "\n" + line
		} else if lastField == "description" {
			current.Description += "\n" + line
		}
	}

	// Сохраняем последний триггер
	if current != nil {
		current.Replace = strings.TrimRight(current.Replace, "\n")
		triggers = append(triggers, *current)
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return triggers, nil
}
