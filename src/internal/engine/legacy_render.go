package engine

import (
	"strings"
	"time"
)

// Evaluate обрабатывает динамические шаблоны, такие как {{date}} и {{time}}
func Evaluate(text string) string {
	res := text
	if strings.Contains(res, "{{date}}") {
		res = strings.ReplaceAll(res, "{{date}}", time.Now().Format("2006-01-02"))
	}
	if strings.Contains(res, "{{time}}") {
		res = strings.ReplaceAll(res, "{{time}}", time.Now().Format("15:04:05"))
	}
	return res
}
