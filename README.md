# gide — Terminal IDE

A lightweight TUI IDE written in Go with a file browser, code editor,
and a live pseudo-terminal panel — styled after the sketch: yellow sidebar,
blue selections, dark editor, green terminal.

```
┌──────────────────┬──────────────────────────────────────┐
│ ▌FILES           │ ✎ main.go  [^S=save] [Esc=browse]   │
│ /home/user/proj  │    1  package main                   │
│ ▶ src/           │    2                                 │
│   main.go        │    3  import (                       │
│   go.mod         │    4      "fmt"                      │
│   README.md      │    5  )                              │
│                  │ ▌TERMINAL  [ : command ]  [^L clear] │
│                  │  $ go build .                        │
│                  │  $ ./gide                            │
└──────────────────┴──────────────────────────────────────┘
 EDIT  row 5/42 col 3 │ PgUp/PgDn │ ^S save │ Esc browse
```

## Key Bindings

### File Browser (default)
| Key        | Action                        |
|------------|-------------------------------|
| `↑` / `↓` | Navigate files                |
| `Enter`    | Open file / enter directory   |
| `Ctrl+F`   | Enter selected directory      |
| `Ctrl+B`   | Go to parent directory        |
| `:`        | Switch to terminal command    |
| `q`        | Quit                          |

### Code Editor
| Key           | Action             |
|---------------|--------------------|
| Arrow keys    | Move cursor        |
| `PgUp`/`PgDn` | Scroll pages       |
| `Home`/`End`  | Start/end of line  |
| `Enter`       | New line           |
| `Backspace`   | Delete before      |
| `Delete`      | Delete after       |
| `Tab`         | Insert 4 spaces    |
| `Ctrl+S`      | Save file          |
| `Esc`         | Return to browse   |
| `:`           | Send terminal cmd  |

### Terminal
| Key       | Action                      |
|-----------|-----------------------------|
| `:`       | Enter command (runs in pty) |
| `Ctrl+C`  | Interrupt running command   |
| `Ctrl+D`  | Send EOF                    |
| `Ctrl+L`  | Clear terminal output       |
| `Esc`     | Return to browse mode       |

## Build

```bash
git clone <repo>
cd gide

# One-shot build with vendored deps (no network needed):
go build -mod=vendor -o gide .

./gide
```

## Requirements
- Go 1.22+
- Linux / macOS (pseudo-terminal via `creack/pty`)
