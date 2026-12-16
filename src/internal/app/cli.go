package app

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

var ErrIncompatibleFlags = errors.New("несовместимые параметры командной строки")

type CLICommand struct {
	ShowHelp    bool
	ShowVersion bool
	ShowPicker  bool
	Quit        bool
	Silent      bool
	Paused      bool
	Quiet       bool
	Verbose     bool
	ConfigArg   string
}

// ParseCLI accepts Windows spellings and the historical -r alias for exit.
func ParseCLI(args []string, errOut io.Writer) (CLICommand, error) {
	var cmd CLICommand
	normalized := make([]string, len(args))
	literal := false
	for i, arg := range args {
		normalized[i] = arg
		if literal {
			continue
		}
		switch arg {
		case "--":
			literal = true
		case "/?":
			normalized[i] = "-h"
		case "/e", "/q", "/w", "/v":
			normalized[i] = "-" + arg[1:]
		}
	}
	fs := flag.NewFlagSet("txp", flag.ContinueOnError)
	if errOut == nil {
		errOut = io.Discard
	}
	fs.SetOutput(errOut)
	for _, name := range []string{"e", "exit", "r"} {
		fs.BoolVar(&cmd.Quit, name, false, "закрыть запущенный TXP")
	}
	for _, name := range []string{"w", "window"} {
		fs.BoolVar(&cmd.ShowPicker, name, false, "показать окно выбора шаблона")
	}
	for _, name := range []string{"v", "version"} {
		fs.BoolVar(&cmd.ShowVersion, name, false, "вывести версию")
	}
	for _, name := range []string{"h", "help"} {
		fs.BoolVar(&cmd.ShowHelp, name, false, "показать справку")
	}
	for _, name := range []string{"q", "quiet"} {
		fs.BoolVar(&cmd.Quiet, name, false, "тихий режим")
	}
	fs.BoolVar(&cmd.Verbose, "verbose", false, "подробный журнал")
	fs.BoolVar(&cmd.Silent, "silent", false, "фоновый запуск")
	fs.BoolVar(&cmd.Paused, "paused", false, "запустить на паузе")

	if err := fs.Parse(normalized); err != nil {
		return CLICommand{}, err
	}
	if fs.NArg() > 1 {
		return CLICommand{}, fmt.Errorf("%w: ожидается один путь к библиотеке", ErrIncompatibleFlags)
	}
	if fs.NArg() == 1 {
		cmd.ConfigArg = fs.Arg(0)
	}
	if cmd.Quit && (cmd.ShowPicker || cmd.Paused || cmd.Silent || cmd.ConfigArg != "") {
		return CLICommand{}, fmt.Errorf("%w: --exit принимает только параметры вывода", ErrIncompatibleFlags)
	}
	if cmd.Silent && cmd.ShowPicker {
		return CLICommand{}, fmt.Errorf("%w: --silent и --window", ErrIncompatibleFlags)
	}
	if cmd.Quiet && cmd.Verbose {
		return CLICommand{}, fmt.Errorf("%w: --quiet и --verbose", ErrIncompatibleFlags)
	}
	return cmd, nil
}

// Paths holds pre-resolved absolute paths so components never depend on global CWD.
type Paths struct {
	ExeDir         string
	StartupCWD     string
	INIPath        string
	CatalogPath    string
	PanelsPath     string
	StatisticsPath string
	LockPath       string
	BackupDir      string
	LogsDir        string
	PromtsDir      string
	LegacyTXTPath  string
	IsLegacyTXT    bool
}

// ResolvePaths computes deterministic absolute paths per TXP Architecture v1.0-rc2 §5.2.
func ResolvePaths(exeDir, startupCWD, configArg string, catalogExists func(string) bool) Paths {
	exeDir = filepath.Clean(exeDir)
	if startupCWD != "" {
		startupCWD = filepath.Clean(startupCWD)
	}
	p := Paths{
		ExeDir:     exeDir,
		StartupCWD: startupCWD,
		INIPath:    filepath.Join(exeDir, "txp.ini"),
		LogsDir:    filepath.Join(exeDir, "logs"),
		PromtsDir:  filepath.Join(exeDir, "promts"),
	}

	defaultJSON := filepath.Join(exeDir, "data", "catalog.json")
	defaultTXT := filepath.Join(exeDir, "config.txt")

	if strings.TrimSpace(configArg) == "" {
		p.CatalogPath = defaultJSON
		p.LegacyTXTPath = defaultTXT
		if catalogExists != nil && !catalogExists(defaultJSON) && catalogExists(defaultTXT) {
			p.IsLegacyTXT = true
		}
	} else {
		resolved := configArg
		if !filepath.IsAbs(resolved) {
			if startupCWD != "" {
				resolved = filepath.Join(startupCWD, resolved)
			} else {
				resolved = filepath.Join(exeDir, resolved)
			}
		}
		resolved = filepath.Clean(resolved)
		if strings.EqualFold(filepath.Ext(resolved), ".json") {
			p.CatalogPath = resolved
		} else {
			p.IsLegacyTXT = true
			p.LegacyTXTPath = resolved
			if strings.EqualFold(resolved, defaultTXT) {
				p.CatalogPath = defaultJSON
			} else {
				p.CatalogPath = filepath.Join(filepath.Dir(resolved), "catalog.json")
			}
		}
	}

	libDataDir := filepath.Dir(p.CatalogPath)
	p.PanelsPath = filepath.Join(libDataDir, "panels.json")
	p.StatisticsPath = filepath.Join(libDataDir, "statistics.json")
	p.LockPath = filepath.Join(libDataDir, "txp.lock")
	p.BackupDir = filepath.Join(libDataDir, "backups")
	return p
}
