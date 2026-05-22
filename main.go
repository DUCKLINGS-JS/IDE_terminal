// gide — a terminal IDE with file browser, code editor, and pseudo-terminal
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/creack/pty"
	"github.com/gdamore/tcell/v2"
)

// ─────────────────────────────────────────────────────────────────
// Layout constants
// ─────────────────────────────────────────────────────────────────

const (
	sideW  = 24 // sidebar total width (including border col)
	lineNW = 5  // line-number column width in editor
)

// ─────────────────────────────────────────────────────────────────
// Colour palette
// ─────────────────────────────────────────────────────────────────

var (
	stDefault = tcell.StyleDefault

	// Sidebar
	stSideTitle  = tcell.StyleDefault.Background(tcell.ColorYellow).Foreground(tcell.ColorBlack).Bold(true)
	stSideCwd    = tcell.StyleDefault.Background(tcell.ColorBlack).Foreground(tcell.ColorYellow)
	stSideItem   = tcell.StyleDefault.Background(tcell.ColorBlack).Foreground(tcell.ColorSilver)
	stSideDir    = tcell.StyleDefault.Background(tcell.ColorBlack).Foreground(tcell.ColorYellow)
	stSideSel    = tcell.StyleDefault.Background(tcell.ColorBlue).Foreground(tcell.ColorWhite).Bold(true)
	stSideBorder = tcell.StyleDefault.Background(tcell.ColorBlack).Foreground(tcell.ColorYellow)

	// Editor
	stEdHead    = tcell.StyleDefault.Background(tcell.NewRGBColor(35, 35, 60)).Foreground(tcell.ColorWhite).Bold(true)
	stEdBody    = tcell.StyleDefault.Background(tcell.NewRGBColor(12, 12, 22)).Foreground(tcell.ColorWhite)
	stEdLineNum = tcell.StyleDefault.Background(tcell.NewRGBColor(12, 12, 22)).Foreground(tcell.NewRGBColor(65, 65, 90))
	stEdCursor  = tcell.StyleDefault.Background(tcell.ColorWhite).Foreground(tcell.ColorBlack)
	stEdRowHi   = tcell.StyleDefault.Background(tcell.NewRGBColor(25, 25, 45)).Foreground(tcell.ColorWhite)

	// Terminal
	stTermHead = tcell.StyleDefault.Background(tcell.NewRGBColor(30, 55, 30)).Foreground(tcell.ColorWhite).Bold(true)
	stTermBody = tcell.StyleDefault.Background(tcell.ColorBlack).Foreground(tcell.NewRGBColor(100, 220, 100))
	stTermCmd  = tcell.StyleDefault.Background(tcell.NewRGBColor(20, 50, 20)).Foreground(tcell.ColorWhite)

	// Status bar
	stStatus     = tcell.StyleDefault.Background(tcell.ColorYellow).Foreground(tcell.ColorBlack)
	stStatusTerm = tcell.StyleDefault.Background(tcell.NewRGBColor(30, 100, 30)).Foreground(tcell.ColorWhite).Bold(true)
	stStatusEdit = tcell.StyleDefault.Background(tcell.NewRGBColor(40, 40, 100)).Foreground(tcell.ColorWhite)
)

// ─────────────────────────────────────────────────────────────────
// Edit mode
// ─────────────────────────────────────────────────────────────────

type editMode int

const (
	modeBrowse   editMode = iota // browsing the file tree
	modeEdit                     // editing a file
	modeCmdEntry                 // typing `:` command
	modeLiveTerm                 // terminal has focus
)

// ─────────────────────────────────────────────────────────────────
// IDE state
// ─────────────────────────────────────────────────────────────────

type IDE struct {
	scr  tcell.Screen
	w, h int
	mode editMode

	// File browser
	cwd     string
	entries []os.DirEntry
	fSel    int // selected index (absolute)
	fOff    int // scroll offset

	// Editor
	fPath  string
	fLines []string
	eRow   int // cursor row (absolute)
	eCol   int // cursor col (rune offset)
	eOff   int // vertical scroll offset

	// Terminal / pty
	cmdBuf string
	tLines []string
	tMu    sync.Mutex
	ptmx   *os.File
	ptCmd  *exec.Cmd
}

// ─────────────────────────────────────────────────────────────────
// Constructor
// ─────────────────────────────────────────────────────────────────

func newIDE() (*IDE, error) {
	scr, err := tcell.NewScreen()
	if err != nil {
		return nil, err
	}
	if err = scr.Init(); err != nil {
		return nil, err
	}
	scr.SetStyle(stDefault)
	scr.Clear()

	cwd, _ := os.Getwd()
	ide := &IDE{
		scr:  scr,
		cwd:  cwd,
		mode: modeBrowse,
	}
	ide.loadDir()
	ide.startShell()
	return ide, nil
}

// loadDir reads the current directory into ide.entries and resets scroll.
func (ide *IDE) loadDir() {
	entries, _ := os.ReadDir(ide.cwd)
	ide.entries = entries
	ide.fSel = 0
	ide.fOff = 0
}

// startShell spawns a shell inside a pseudo-terminal and begins piping output.
func (ide *IDE) startShell() {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}

	// Build a clean environment: strip colour/prompt vars, then override.
	env := make([]string, 0, len(os.Environ()))
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "TERM=") ||
			strings.HasPrefix(e, "PS1=") ||
			strings.HasPrefix(e, "PS2=") ||
			strings.HasPrefix(e, "PROMPT_COMMAND=") {
			continue
		}
		env = append(env, e)
	}
	env = append(env,
		"TERM=dumb",
		"PS1=$ ",
		"PS2=> ",
	)

	cmd := exec.Command(shell)
	cmd.Dir = ide.cwd
	cmd.Env = env

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 200})
	if err != nil {
		ide.tLines = append(ide.tLines, "⚠ shell error: "+err.Error())
		return
	}
	ide.ptmx = ptmx
	ide.ptCmd = cmd

	// Read pty output in background and append to tLines.
	go func() {
		buf := make([]byte, 4096)
		var pending string
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				pending += string(buf[:n])
				for {
					nl := strings.IndexByte(pending, '\n')
					if nl < 0 {
						break
					}
					line := stripCtrl(pending[:nl])
					pending = pending[nl+1:]
					ide.tMu.Lock()
					ide.tLines = append(ide.tLines, line)
					if len(ide.tLines) > 8000 {
						ide.tLines = ide.tLines[len(ide.tLines)-8000:]
					}
					ide.tMu.Unlock()
				}
				// Signal redraw
				ide.scr.PostEvent(tcell.NewEventInterrupt(nil))
			}
			if err != nil {
				if err != io.EOF {
					ide.tMu.Lock()
					ide.tLines = append(ide.tLines, "[pty: "+err.Error()+"]")
					ide.tMu.Unlock()
					ide.scr.PostEvent(tcell.NewEventInterrupt(nil))
				}
				return
			}
		}
	}()
}

// ─────────────────────────────────────────────────────────────────
// Main loop
// ─────────────────────────────────────────────────────────────────

func (ide *IDE) run() {
	ide.w, ide.h = ide.scr.Size()
	for {
		ide.draw()
		ev := ide.scr.PollEvent()
		switch ev := ev.(type) {
		case *tcell.EventResize:
			ide.w, ide.h = ev.Size()
			ide.scr.Sync()
		case *tcell.EventKey:
			if ide.onKey(ev) {
				return
			}
		case *tcell.EventInterrupt:
			// terminal output arrived — just redraw (loop continues)
		}
	}
}

// ─────────────────────────────────────────────────────────────────
// Key dispatch
// ─────────────────────────────────────────────────────────────────

func (ide *IDE) onKey(ev *tcell.EventKey) (quit bool) {
	switch ide.mode {
	case modeBrowse:
		return ide.keyBrowse(ev)
	case modeEdit:
		return ide.keyEdit(ev)
	case modeCmdEntry:
		return ide.keyCmdEntry(ev)
	case modeLiveTerm:
		return ide.keyLiveTerm(ev)
	}
	return false
}

// ── Browse ────────────────────────────────────────────────────────

func (ide *IDE) keyBrowse(ev *tcell.EventKey) bool {
	listH := ide.fileListH()
	switch ev.Key() {
	case tcell.KeyRune:
		switch ev.Rune() {
		case 'q':
			return true
		case ':':
			ide.mode = modeCmdEntry
			ide.cmdBuf = ""
		}
	case tcell.KeyUp:
		if ide.fSel > 0 {
			ide.fSel--
			if ide.fSel < ide.fOff {
				ide.fOff = ide.fSel
			}
		}
	case tcell.KeyDown:
		if ide.fSel < len(ide.entries)-1 {
			ide.fSel++
			if ide.fSel >= ide.fOff+listH {
				ide.fOff = ide.fSel - listH + 1
			}
		}
	case tcell.KeyEnter:
		ide.openEntry()
	case tcell.KeyCtrlF:
		ide.enterDir()
	case tcell.KeyCtrlB:
		parent := filepath.Dir(ide.cwd)
		if parent != ide.cwd {
			ide.cwd = parent
			ide.loadDir()
		}
	case tcell.KeyEscape:
		// noop in browse
	}
	return false
}

func (ide *IDE) openEntry() {
	if ide.fSel >= len(ide.entries) {
		return
	}
	e := ide.entries[ide.fSel]
	if e.IsDir() {
		ide.enterDir()
		return
	}
	p := filepath.Join(ide.cwd, e.Name())
	data, err := os.ReadFile(p)
	if err != nil {
		ide.tMu.Lock()
		ide.tLines = append(ide.tLines, "error opening "+p+": "+err.Error())
		ide.tMu.Unlock()
		return
	}
	ide.fPath = p
	text := string(data)
	// normalise CRLF
	text = strings.ReplaceAll(text, "\r\n", "\n")
	ide.fLines = strings.Split(text, "\n")
	ide.eRow = 0
	ide.eCol = 0
	ide.eOff = 0
	ide.mode = modeEdit
}

func (ide *IDE) enterDir() {
	if ide.fSel >= len(ide.entries) {
		return
	}
	e := ide.entries[ide.fSel]
	if !e.IsDir() {
		return
	}
	ide.cwd = filepath.Join(ide.cwd, e.Name())
	ide.loadDir()
}

// ── Editor ────────────────────────────────────────────────────────

func (ide *IDE) keyEdit(ev *tcell.EventKey) bool {
	edH := ide.editorContentH()
	switch ev.Key() {
	case tcell.KeyEscape:
		ide.mode = modeBrowse
	case tcell.KeyRune:
		r := ev.Rune()
		if r == ':' {
			ide.mode = modeCmdEntry
			ide.cmdBuf = ""
		} else {
			ide.insertRune(r)
		}
	case tcell.KeyUp:
		if ide.eRow > 0 {
			ide.eRow--
			if ide.eRow < ide.eOff {
				ide.eOff = ide.eRow
			}
			ide.clampCol()
		}
	case tcell.KeyDown:
		if ide.eRow < len(ide.fLines)-1 {
			ide.eRow++
			if ide.eRow >= ide.eOff+edH {
				ide.eOff = ide.eRow - edH + 1
			}
			ide.clampCol()
		}
	case tcell.KeyLeft:
		if ide.eCol > 0 {
			ide.eCol--
		} else if ide.eRow > 0 {
			ide.eRow--
			ide.eCol = len([]rune(ide.fLines[ide.eRow]))
		}
	case tcell.KeyRight:
		if ide.eRow < len(ide.fLines) {
			line := []rune(ide.fLines[ide.eRow])
			if ide.eCol < len(line) {
				ide.eCol++
			} else if ide.eRow < len(ide.fLines)-1 {
				ide.eRow++
				ide.eCol = 0
			}
		}
	case tcell.KeyHome:
		ide.eCol = 0
	case tcell.KeyEnd:
		if ide.eRow < len(ide.fLines) {
			ide.eCol = len([]rune(ide.fLines[ide.eRow]))
		}
	case tcell.KeyPgUp:
		ide.eRow -= edH
		if ide.eRow < 0 {
			ide.eRow = 0
		}
		ide.eOff -= edH
		if ide.eOff < 0 {
			ide.eOff = 0
		}
		ide.clampCol()
	case tcell.KeyPgDn:
		ide.eRow += edH
		if ide.eRow >= len(ide.fLines) {
			ide.eRow = len(ide.fLines) - 1
		}
		ide.eOff += edH
		maxOff := len(ide.fLines) - edH
		if maxOff < 0 {
			maxOff = 0
		}
		if ide.eOff > maxOff {
			ide.eOff = maxOff
		}
		ide.clampCol()
	case tcell.KeyEnter:
		ide.insertNewline()
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		ide.deleteBefore()
	case tcell.KeyDelete:
		ide.deleteAfter()
	case tcell.KeyTab:
		for i := 0; i < 4; i++ {
			ide.insertRune(' ')
		}
	case tcell.KeyCtrlS:
		ide.saveFile()
	}
	return false
}

func (ide *IDE) insertRune(r rune) {
	if ide.eRow >= len(ide.fLines) {
		return
	}
	line := []rune(ide.fLines[ide.eRow])
	col := ide.eCol
	if col > len(line) {
		col = len(line)
	}
	newLine := make([]rune, 0, len(line)+1)
	newLine = append(newLine, line[:col]...)
	newLine = append(newLine, r)
	newLine = append(newLine, line[col:]...)
	ide.fLines[ide.eRow] = string(newLine)
	ide.eCol = col + 1
}

func (ide *IDE) insertNewline() {
	if ide.eRow >= len(ide.fLines) {
		return
	}
	line := []rune(ide.fLines[ide.eRow])
	col := ide.eCol
	if col > len(line) {
		col = len(line)
	}
	before := string(line[:col])
	after := string(line[col:])
	ide.fLines[ide.eRow] = before
	rest := make([]string, len(ide.fLines[ide.eRow+1:]))
	copy(rest, ide.fLines[ide.eRow+1:])
	ide.fLines = append(ide.fLines[:ide.eRow+1], append([]string{after}, rest...)...)
	ide.eRow++
	ide.eCol = 0
	edH := ide.editorContentH()
	if ide.eRow >= ide.eOff+edH {
		ide.eOff = ide.eRow - edH + 1
	}
}

func (ide *IDE) deleteBefore() {
	if ide.eRow >= len(ide.fLines) {
		return
	}
	if ide.eCol > 0 {
		line := []rune(ide.fLines[ide.eRow])
		col := ide.eCol
		if col > len(line) {
			col = len(line)
		}
		ide.fLines[ide.eRow] = string(line[:col-1]) + string(line[col:])
		ide.eCol = col - 1
	} else if ide.eRow > 0 {
		prevLine := ide.fLines[ide.eRow-1]
		ide.eCol = len([]rune(prevLine))
		ide.fLines[ide.eRow-1] = prevLine + ide.fLines[ide.eRow]
		ide.fLines = append(ide.fLines[:ide.eRow], ide.fLines[ide.eRow+1:]...)
		ide.eRow--
		if ide.eRow < ide.eOff {
			ide.eOff = ide.eRow
		}
	}
}

func (ide *IDE) deleteAfter() {
	if ide.eRow >= len(ide.fLines) {
		return
	}
	line := []rune(ide.fLines[ide.eRow])
	if ide.eCol < len(line) {
		ide.fLines[ide.eRow] = string(line[:ide.eCol]) + string(line[ide.eCol+1:])
	} else if ide.eRow < len(ide.fLines)-1 {
		ide.fLines[ide.eRow] = ide.fLines[ide.eRow] + ide.fLines[ide.eRow+1]
		ide.fLines = append(ide.fLines[:ide.eRow+1], ide.fLines[ide.eRow+2:]...)
	}
}

func (ide *IDE) clampCol() {
	if ide.eRow < len(ide.fLines) {
		l := len([]rune(ide.fLines[ide.eRow]))
		if ide.eCol > l {
			ide.eCol = l
		}
	}
}

func (ide *IDE) saveFile() {
	if ide.fPath == "" {
		return
	}
	content := strings.Join(ide.fLines, "\n")
	if err := os.WriteFile(ide.fPath, []byte(content), 0644); err != nil {
		ide.tMu.Lock()
		ide.tLines = append(ide.tLines, "save error: "+err.Error())
		ide.tMu.Unlock()
	} else {
		ide.tMu.Lock()
		ide.tLines = append(ide.tLines, "✓ saved "+ide.fPath)
		ide.tMu.Unlock()
	}
}

// ── Command entry (after :) ───────────────────────────────────────

func (ide *IDE) keyCmdEntry(ev *tcell.EventKey) bool {
	switch ev.Key() {
	case tcell.KeyEscape:
		ide.mode = modeBrowse
		ide.cmdBuf = ""
	case tcell.KeyEnter:
		cmd := strings.TrimSpace(ide.cmdBuf)
		ide.cmdBuf = ""
		ide.mode = modeLiveTerm
		if cmd != "" {
			ide.sendToShell(cmd)
		}
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		r := []rune(ide.cmdBuf)
		if len(r) > 0 {
			ide.cmdBuf = string(r[:len(r)-1])
		}
	case tcell.KeyRune:
		ide.cmdBuf += string(ev.Rune())
	}
	return false
}

func (ide *IDE) sendToShell(cmd string) {
	if ide.ptmx != nil {
		_, _ = ide.ptmx.WriteString(cmd + "\n")
	} else {
		// Fallback: run command directly and capture output
		go func() {
			parts := strings.Fields(cmd)
			if len(parts) == 0 {
				return
			}
			c := exec.Command(parts[0], parts[1:]...)
			c.Dir = ide.cwd
			out, err := c.CombinedOutput()
			ide.tMu.Lock()
			ide.tLines = append(ide.tLines, "$ "+cmd)
			for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
				ide.tLines = append(ide.tLines, l)
			}
			if err != nil {
				ide.tLines = append(ide.tLines, "exit: "+err.Error())
			}
			ide.tMu.Unlock()
			ide.scr.PostEvent(tcell.NewEventInterrupt(nil))
		}()
	}
}

// ── Live terminal (terminal has focus) ───────────────────────────

func (ide *IDE) keyLiveTerm(ev *tcell.EventKey) bool {
	switch ev.Key() {
	case tcell.KeyEscape:
		ide.mode = modeBrowse
	case tcell.KeyRune:
		r := ev.Rune()
		if r == ':' {
			ide.mode = modeCmdEntry
			ide.cmdBuf = ""
		} else if ide.ptmx != nil {
			_, _ = ide.ptmx.WriteString(string(r))
		}
	case tcell.KeyEnter:
		if ide.ptmx != nil {
			_, _ = ide.ptmx.WriteString("\n")
		}
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if ide.ptmx != nil {
			_, _ = ide.ptmx.WriteString("\x7f")
		}
	case tcell.KeyCtrlC:
		if ide.ptmx != nil {
			_, _ = ide.ptmx.WriteString("\x03")
		}
	case tcell.KeyCtrlD:
		if ide.ptmx != nil {
			_, _ = ide.ptmx.WriteString("\x04")
		}
	case tcell.KeyCtrlL:
		ide.tMu.Lock()
		ide.tLines = nil
		ide.tMu.Unlock()
	}
	return false
}

// ─────────────────────────────────────────────────────────────────
// Layout helpers
// ─────────────────────────────────────────────────────────────────

// fileListH returns the number of visible rows in the file list.
func (ide *IDE) fileListH() int {
	// row 0 = title, row 1 = cwd, rows 2..h-2 = list, row h-1 = status
	n := ide.h - 3
	if n < 0 {
		n = 0
	}
	return n
}

// editorContentH returns the number of content rows in the editor panel.
func (ide *IDE) editorContentH() int {
	// Total height minus status bar = ide.h - 1 usable rows.
	// Editor gets top 65%, row 0 is the header → content rows = 65%*(h-1) - 1
	usable := ide.h - 1
	h := usable*65/100 - 1
	if h < 1 {
		h = 1
	}
	return h
}

// dividerY returns the row index of the terminal divider bar.
func (ide *IDE) dividerY() int {
	return 1 + ide.editorContentH() // header + content rows
}

// termContentY returns the first row of terminal output.
func (ide *IDE) termContentY() int {
	return ide.dividerY() + 1
}

// termContentH returns the number of terminal output rows.
func (ide *IDE) termContentH() int {
	h := ide.h - 1 - ide.termContentY() // -1 for status bar
	if h < 0 {
		h = 0
	}
	return h
}

// ─────────────────────────────────────────────────────────────────
// Drawing
// ─────────────────────────────────────────────────────────────────

func (ide *IDE) draw() {
	ide.scr.Clear()
	ide.drawSidebar()
	ide.drawEditor()
	ide.drawTerminal()
	ide.drawStatus()
	ide.scr.Show()
}

// ── Sidebar ───────────────────────────────────────────────────────

func (ide *IDE) drawSidebar() {
	uw := sideW - 1 // usable width (border is at col sideW-1)

	// Title
	title := pad(" ▌FILES", uw)
	for i, r := range []rune(title) {
		setCell(ide.scr, i, 0, r, stSideTitle)
	}

	// cwd
	cwdStr := pad(trunc(" "+ide.cwd, uw), uw)
	for i, r := range []rune(cwdStr) {
		setCell(ide.scr, i, 1, r, stSideCwd)
	}

	// File list
	listH := ide.fileListH()
	for row := 0; row < listH; row++ {
		y := row + 2
		idx := row + ide.fOff

		// Blank row
		for x := 0; x < uw; x++ {
			setCell(ide.scr, x, y, ' ', stSideItem)
		}
		if idx >= len(ide.entries) {
			continue
		}
		e := ide.entries[idx]

		var label string
		var base editMode = modeBrowse
		_ = base
		st := stSideItem
		if e.IsDir() {
			label = "▶ " + e.Name() + "/"
			st = stSideDir
		} else {
			label = "  " + e.Name()
		}
		if idx == ide.fSel {
			st = stSideSel
		}
		label = trunc(label, uw)
		for x := 0; x < uw; x++ {
			r := []rune(label)
			if x < len(r) {
				setCell(ide.scr, x, y, r[x], st)
			} else {
				setCell(ide.scr, x, y, ' ', st)
			}
		}
	}

	// Vertical border
	for y := 0; y < ide.h-1; y++ {
		setCell(ide.scr, sideW-1, y, '│', stSideBorder)
	}
}

// ── Editor ────────────────────────────────────────────────────────

func (ide *IDE) drawEditor() {
	startX := sideW
	edH := ide.editorContentH()

	// Header bar
	header := " CODE EDITOR"
	if ide.fPath != "" {
		rel, err := filepath.Rel(ide.cwd, ide.fPath)
		if err != nil {
			rel = filepath.Base(ide.fPath)
		}
		header = " ✎ " + rel
		if ide.mode == modeEdit {
			header += "  [^S=save] [Esc=browse]"
		}
	}
	fillLine(ide.scr, startX, 0, ide.w-startX, ' ', stEdHead)
	drawStr(ide.scr, startX, 0, trunc(header, ide.w-startX), stEdHead)

	// Content rows
	for row := 0; row < edH; row++ {
		y := row + 1
		lineIdx := row + ide.eOff

		// Determine row style (highlight current row)
		rowSt := stEdBody
		if ide.mode == modeEdit && lineIdx == ide.eRow {
			rowSt = stEdRowHi
		}

		// Line number
		numStr := fmt.Sprintf("%4d ", lineIdx+1)
		for i, r := range numStr {
			if startX+i < ide.w {
				setCell(ide.scr, startX+i, y, r, stEdLineNum)
			}
		}

		// Clear rest of row
		for x := startX + lineNW; x < ide.w; x++ {
			setCell(ide.scr, x, y, ' ', rowSt)
		}

		if lineIdx >= len(ide.fLines) {
			continue
		}
		line := []rune(ide.fLines[lineIdx])

		for col, r := range line {
			x := startX + lineNW + col
			if x >= ide.w {
				break
			}
			st := rowSt
			if ide.mode == modeEdit && lineIdx == ide.eRow && col == ide.eCol {
				st = stEdCursor
			}
			ch := r
			if ch == '\t' {
				ch = '›'
			}
			setCell(ide.scr, x, y, ch, st)
		}
		// Cursor at end of line
		if ide.mode == modeEdit && lineIdx == ide.eRow && ide.eCol == len(line) {
			x := startX + lineNW + len(line)
			if x < ide.w {
				setCell(ide.scr, x, y, ' ', stEdCursor)
			}
		}
	}
}

// ── Terminal ──────────────────────────────────────────────────────

func (ide *IDE) drawTerminal() {
	startX := sideW
	divY := ide.dividerY()
	bodyY := ide.termContentY()
	termH := ide.termContentH()

	// Divider / header
	divLabel := pad(" ▌TERMINAL  [ : command ]  [^L clear]", ide.w-startX)
	drawStr(ide.scr, startX, divY, trunc(divLabel, ide.w-startX), stTermHead)
	fillLine(ide.scr, startX+len([]rune(divLabel)), divY, ide.w-startX-len([]rune(divLabel)), ' ', stTermHead)

	// Terminal output body
	ide.tMu.Lock()
	lines := make([]string, len(ide.tLines))
	copy(lines, ide.tLines)
	ide.tMu.Unlock()

	start := len(lines) - termH
	if start < 0 {
		start = 0
	}
	visible := lines[start:]

	for i := 0; i < termH; i++ {
		y := bodyY + i
		if y >= ide.h-1 {
			break
		}
		fillLine(ide.scr, startX, y, ide.w-startX, ' ', stTermBody)
		if i < len(visible) {
			drawStr(ide.scr, startX+1, y, trunc(visible[i], ide.w-startX-1), stTermBody)
		}
	}
}

// ── Status bar ────────────────────────────────────────────────────

func (ide *IDE) drawStatus() {
	y := ide.h - 1
	var text string
	st := stStatus

	switch ide.mode {
	case modeBrowse:
		text = " BROWSE  ↑↓ navigate │ Enter open file │ ^F enter dir │ ^B parent dir │ : terminal │ q quit"
	case modeEdit:
		text = fmt.Sprintf(" EDIT  row %d/%d col %d │ PgUp/PgDn │ ^S save │ Esc browse │ : terminal",
			ide.eRow+1, len(ide.fLines), ide.eCol+1)
		st = stStatusEdit
	case modeCmdEntry:
		text = " CMD ▶ " + ide.cmdBuf + "█"
		st = stStatusTerm
	case modeLiveTerm:
		text = " TERMINAL LIVE │ : new command │ ^C interrupt │ ^D EOF │ ^L clear │ Esc browse"
		st = stStatusTerm
	}
	text = pad(trunc(text, ide.w), ide.w)
	drawStr(ide.scr, 0, y, text, st)
}

// ─────────────────────────────────────────────────────────────────
// Rendering helpers
// ─────────────────────────────────────────────────────────────────

func setCell(scr tcell.Screen, x, y int, r rune, st tcell.Style) {
	scr.SetContent(x, y, r, nil, st)
}

func drawStr(scr tcell.Screen, x, y int, s string, st tcell.Style) {
	for i, r := range []rune(s) {
		scr.SetContent(x+i, y, r, nil, st)
	}
}

func fillLine(scr tcell.Screen, x, y, w int, r rune, st tcell.Style) {
	for i := 0; i < w; i++ {
		scr.SetContent(x+i, y, r, nil, st)
	}
}

// trunc shortens s to at most max runes, prepending '…' if trimmed.
func trunc(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return "…" + string(r[len(r)-max+1:])
}

// pad right-pads s with spaces to exactly width runes.
func pad(s string, width int) string {
	r := []rune(s)
	if len(r) >= width {
		return string(r[:width])
	}
	return s + strings.Repeat(" ", width-len(r))
}

// stripCtrl removes ANSI escape sequences and non-printable control chars.
func stripCtrl(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == '\x1b': // ESC — skip escape sequence
			i++
			if i < len(s) && s[i] == '[' { // CSI sequence
				i++
				for i < len(s) {
					ch := s[i]
					i++
					if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' {
						break
					}
				}
			} else if i < len(s) { // other escape
				i++
			}
		case c == '\r': // CR — skip
			i++
		case c < 0x20 && c != '\t': // other control chars — skip
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// ─────────────────────────────────────────────────────────────────
// Entry point
// ─────────────────────────────────────────────────────────────────

func main() {
	ide, err := newIDE()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gide:", err)
		os.Exit(1)
	}
	defer func() {
		ide.scr.Fini()
		if ide.ptmx != nil {
			_ = ide.ptmx.Close()
		}
		if ide.ptCmd != nil && ide.ptCmd.Process != nil {
			_ = ide.ptCmd.Process.Kill()
		}
	}()
	ide.run()
}
