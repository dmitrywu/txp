# TXP — text expander for Windows

[Русский](README.md)

TXP expands abbreviations as you type and inserts saved templates into the active field. It uses Go and the native Windows API.

- Press **Alt+Space** to open the picker. Use the arrow keys and **Enter**, or press the template's assigned key.
- Press **Ctrl+F** to search by name, trigger, or description. **F3** previews the selected template, and **Ctrl+C** copies it.
- Press **F2** to edit the text and **Ctrl+S** to save. If the file changes externally, the editor reports the conflict and keeps the draft open.
- Use the notification-area menu to pause expansion, reload the library, or exit.

## Panels, settings, and the library

- Open **Panels** from the notification-area menu. Build a grid and assign templates, labels, and optional icons. Click a cell to insert into the focused field without moving its focus. A panel opened with its hotkey supports arrow keys, Enter, and cell shortcuts.
- Use **Settings** to change the picker shortcut, expansion, Enter after insertion, and startup behavior. Administrator launch is off by default and takes effect on the next launch.
- Use **Template Manager** to create, duplicate, or edit template cards and import TXT or Markdown files from a folder. With a TXT library, the manager offers a migration to JSON with a backup. Existing files and panel assignments are preserved.
- **Statistics** are off by default. When enabled, TXP stores local counts of dispatched insertions and successful copies by template ID.

## Build and run

You need Windows x64, PowerShell 7, Go 1.26.3 or later, and MinGW-w64's `windres` on PATH.

```powershell
git clone https://github.com/dmitrywu/txp.git
Set-Location txp
pwsh -NoProfile -File .\src\build.ps1
if (!(Test-Path .\src\dist\config.txt)) {
    Copy-Item .\examples\config.txt .\src\dist\config.txt
}
Start-Process .\src\dist\txp.exe
```

The example library contains two templates. Type `:example` into a text field or find the template in the picker. When a short trigger is also a prefix of a longer one, press **Tab** to confirm the short trigger.

## Data and diagnostics

Panels and usage counts are stored locally with the library data. TXP reads `config.txt` and the `promts` directory next to the executable and stores preferences in `txp.ini`. Pass another library path as a positional argument. Only one instance runs at a time.

| Flag | Action |
| --- | --- |
| `--window`, `-w` | Open the picker |
| `--exit`, `-e` | Exit gracefully |
| `--help`, `-h` | Show help |
| `--version`, `-v` | Show the version |
| `--verbose` | Write a local diagnostic log |

Build the console variant with `pwsh -NoProfile -File .\src\build.ps1 -Console` for terminal output. Run the tests on Windows with `go -C src test ./...`.

[Changelog](CHANGELOG.md) · [Dependency licenses](THIRD_PARTY_NOTICES.md)
