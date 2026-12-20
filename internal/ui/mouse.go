package ui

import (
	"fmt"
	"regexp"
	"strconv"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Mouse support: wheel scrolls, a click on the menu opens a screen, a click
// on a table row moves the cursor there, a click on the selected row opens
// it (enter).
//
// Tables put an invisible mark (an OSC sequence no terminal acts on) in
// front of each row; View strips them. A click renders the frame again and
// reads the mark of the line under the pointer, so the screens need no
// knowledge of where they are drawn.

var rowMarkRE = regexp.MustCompile("\x1b\\]7717;row=(\\d+),(\\d+)\x07")

func rowMark(row, cursor int) string {
	return fmt.Sprintf("\x1b]7717;row=%d,%d\x07", row, cursor)
}

func stripMarks(s string) string { return rowMarkRE.ReplaceAllString(s, "") }

// markAt finds the row mark in line y of the frame.
func markAt(frame string, y int) (row, cursor int, ok bool) {
	lines := splitLines(frame)
	if y < 0 || y >= len(lines) {
		return 0, 0, false
	}
	sm := rowMarkRE.FindStringSubmatch(lines[y])
	if sm == nil {
		return 0, 0, false
	}
	row, _ = strconv.Atoi(sm[1])
	cursor, _ = strconv.Atoi(sm[2])
	return row, cursor, true
}

func splitLines(s string) []string {
	var ls []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			ls = append(ls, s[start:i])
			start = i + 1
		}
	}
	return append(ls, s[start:])
}

func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}
	wheel := map[tea.MouseButton]tea.KeyType{tea.MouseButtonWheelUp: tea.KeyUp, tea.MouseButtonWheelDown: tea.KeyDown}
	if m.wizard != nil {
		if k, ok := wheel[msg.Button]; ok {
			return m, m.wizard.Update(tea.KeyMsg{Type: k})
		}
		return m, nil
	}
	if m.width < 60 || m.height < 16 {
		return m, nil
	}
	if m.menu != nil {
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			return m.menuKey(tea.KeyMsg{Type: tea.KeyUp})
		case tea.MouseButtonWheelDown:
			return m.menuKey(tea.KeyMsg{Type: tea.KeyDown})
		}
		m.menu = nil
		return m, nil
	}
	top := lipgloss.Height(m.headerView())
	inMenu := msg.X < sidebarWidth+2
	if msg.Y < top || msg.Y >= m.height-lipgloss.Height(m.statusView()) {
		return m, nil
	}
	if k, ok := wheel[msg.Button]; ok {
		if inMenu {
			m.focusMain = false
		} else if !m.focusMain {
			m.focusMain = true
		}
		return m.handleKey(tea.KeyMsg{Type: k})
	}
	if msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	if inMenu {
		// The panel's top border is the first line of the body.
		if i := msg.Y - top - 1; i >= 0 && i < len(m.screens) {
			m.active, m.focusMain = i, true
		} else {
			m.focusMain = false
		}
		return m, nil
	}
	wasFocused := m.focusMain
	m.focusMain = true
	if m.showHelp {
		return m, nil
	}
	if c, ok := m.screens[m.active].(InputCapturer); ok && c.CapturesInput() {
		return m, nil
	}
	row, cursor, ok := markAt(m.frame(), msg.Y)
	if !ok {
		return m, nil
	}
	var keys []tea.KeyType
	switch {
	case row == cursor && wasFocused:
		// Like the enter key: opens the row, or its action menu.
		return m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})
	case row < cursor:
		for range cursor - row {
			keys = append(keys, tea.KeyUp)
		}
	default:
		for range row - cursor {
			keys = append(keys, tea.KeyDown)
		}
	}
	var cmds []tea.Cmd
	for _, k := range keys {
		var c tea.Cmd
		m.screens[m.active], c = m.screens[m.active].Update(tea.KeyMsg{Type: k})
		cmds = append(cmds, c)
	}
	return m, tea.Batch(cmds...)
}
