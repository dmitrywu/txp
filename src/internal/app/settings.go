package app

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"txp/internal/config"
)

type Placement struct {
	X, Y, Width, Height int
}

type Preferences struct {
	Hotkey             string
	Theme              string
	Profile            string
	AutoExpand         bool
	Submit             bool
	AutoStart          bool
	RunAsAdministrator bool
	CloseToTray        bool
	Stats              bool // Disabled by default per RC decision.
	Picker             Placement
	Editor             Placement
	Settings           Placement
}

// RuntimeSettings distinguishes saved INI state from applied session state (e.g. --paused or save failure).
type RuntimeSettings struct {
	Saved          Preferences
	AppliedAutoExp bool
	SavedDirty     bool
	LastSaveError  error
	PausedByCLI    bool
}

func DefaultPreferences() Preferences {
	return Preferences{
		Hotkey:      "Alt+Space",
		Theme:       "dark",
		Profile:     "cryo",
		AutoExpand:  true,
		CloseToTray: true,
		Stats:       false,
	}
}

func LoadPreferences(path string) (Preferences, error) {
	return LoadPreferencesWithReplacer(path, nil)
}

func LoadPreferencesWithReplacer(path string, replacer config.FileReplacer) (Preferences, error) {
	p, _, _, err := LoadPreferencesSnapshot(path, replacer)
	return p, err
}

// LoadPreferencesSnapshot returns the hash of the exact bytes parsed as preferences.
func LoadPreferencesSnapshot(path string, replacer config.FileReplacer) (Preferences, string, bool, error) {
	p := DefaultPreferences()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		hash, saveErr := WritePreferencesIfUnchanged(path, p, replacer, "", false)
		return p, hash, saveErr == nil, saveErr
	}
	if err != nil {
		return p, "", false, err
	}
	sections := readINI(string(raw))
	gen, appSec := sections["general"], sections["appearance"]
	for key, dst := range map[string]*bool{
		"auto_expand":          &p.AutoExpand,
		"submit_after_paste":   &p.Submit,
		"start_with_windows":   &p.AutoStart,
		"run_as_administrator": &p.RunAsAdministrator,
		"close_to_tray":        &p.CloseToTray,
		"statistics_enabled":   &p.Stats,
	} {
		if v, err := strconv.ParseBool(gen[key]); err == nil {
			*dst = v
		}
	}
	if hotkey := strings.TrimSpace(gen["hotkey"]); hotkey != "" {
		p.Hotkey = hotkey
	}
	if appSec["theme"] == "light" {
		p.Theme = "light"
	}
	if prof := appSec["color_profile"]; prof != "" {
		p.Profile = prof
	}
	for name, dst := range map[string]*Placement{"picker": &p.Picker, "editor": &p.Editor, "settings": &p.Settings} {
		v := sections[name]
		dst.X, _ = strconv.Atoi(v["x"])
		dst.Y, _ = strconv.Atoi(v["y"])
		dst.Width, _ = strconv.Atoi(v["width"])
		dst.Height, _ = strconv.Atoi(v["height"])
	}
	return p, config.SHA256Hex(raw), true, nil
}

func SavePreferences(path string, p Preferences, replacer config.FileReplacer) error {
	hash, exists, err := config.FileSHA256(path)
	if err != nil {
		return err
	}
	return SavePreferencesIfUnchanged(path, p, replacer, hash, exists)
}

func SavePreferencesIfUnchanged(path string, p Preferences, replacer config.FileReplacer, expHash string, exists bool) error {
	_, err := WritePreferencesIfUnchanged(path, p, replacer, expHash, exists)
	return err
}

func WritePreferencesIfUnchanged(path string, p Preferences, replacer config.FileReplacer, expHash string, exists bool) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "[General]\nhotkey = %s\nauto_expand = %t\nsubmit_after_paste = %t\nstart_with_windows = %t\nrun_as_administrator = %t\nclose_to_tray = %t\nstatistics_enabled = %t\n\n[Appearance]\ntheme = %s\ncolor_profile = %s\n",
		p.Hotkey, p.AutoExpand, p.Submit, p.AutoStart, p.RunAsAdministrator, p.CloseToTray, p.Stats, p.Theme, p.Profile)
	for _, w := range []struct {
		name string
		pos  Placement
	}{{"Picker", p.Picker}, {"Editor", p.Editor}, {"Settings", p.Settings}} {
		if w.pos.Width > 0 && w.pos.Height > 0 {
			fmt.Fprintf(&b, "\n[%s]\nx = %d\ny = %d\nwidth = %d\nheight = %d\n", w.name, w.pos.X, w.pos.Y, w.pos.Width, w.pos.Height)
		}
	}

	res := config.SafeSave(config.SafeSaveOptions{
		TargetPath:     path,
		Data:           []byte(b.String()),
		ExpectedSHA256: expHash,
		AllowCreateNew: !exists,
		ExpectedAbsent: !exists,
		Replacer:       replacer,
	})
	if res.Outcome != config.SaveVerified {
		if res.Err != nil {
			return "", res.Err
		}
		return "", fmt.Errorf("preferences: %s", res.Outcome)
	}
	return res.NewSHA256, nil
}

func NewRuntimeSettings(saved Preferences, pausedByCLI bool) *RuntimeSettings {
	applied := saved.AutoExpand
	if pausedByCLI {
		applied = false
	}
	return &RuntimeSettings{
		Saved:          saved,
		AppliedAutoExp: applied,
		PausedByCLI:    pausedByCLI,
	}
}

// SetPause updates session pause immediately and persists unless paused-by-CLI only.
// If saving fails when pausing, AppliedAutoExp stays false (safe) and SavedDirty is marked true.
func (r *RuntimeSettings) SetPause(iniPath string, paused bool, replacer config.FileReplacer) error {
	r.AppliedAutoExp = !paused
	r.Saved.AutoExpand = !paused
	if err := SavePreferences(iniPath, r.Saved, replacer); err != nil {
		r.SavedDirty = true
		r.LastSaveError = err
		return err
	}
	r.SavedDirty = false
	r.LastSaveError = nil
	return nil
}

func readINI(data string) map[string]map[string]string {
	sections := make(map[string]map[string]string)
	var section map[string]string
	for _, line := range strings.Split(strings.TrimPrefix(data, "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := strings.ToLower(line[1 : len(line)-1])
			if sections[name] == nil {
				sections[name] = make(map[string]string)
			}
			section = sections[name]
			continue
		}
		if section == nil || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			section[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	return sections
}
