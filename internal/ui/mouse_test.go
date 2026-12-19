package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
)

// listScreen is a table of 40 rows that records enter.
type listScreen struct {
	cursor, offset int
	opened         []int
}

func (l *listScreen) Title() string        { return "List" }
func (l *listScreen) Init() tea.Cmd        { return nil }
func (l *listScreen) Keys() []key.Binding  { return nil }
func (l *listScreen) View(w, h int) string { return l.view(w, h) }
func (l *listScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.Type {
		case tea.KeyUp:
			l.cursor = max(0, l.cursor-1)
		case tea.KeyDown:
			l.cursor = min(39, l.cursor+1)
		case tea.KeyEnter:
			l.opened = append(l.opened, l.cursor)
		}
	}
	return l, nil
}

func (l *listScreen) view(w, h int) string {
	rows := make([][]string, 40)
	for i := range rows {
		rows[i] = []string{fmt.Sprintf("row%02d", i)}
	}
	return "Title\n\n" + table([]column{{"NAME", 0}}, rows, l.cursor, &l.offset, w, h-2)
}

func click(m Model, x, y int, b tea.MouseButton) Model {
	tm, _ := m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionPress})
	return tm.(Model)
}

// lineOf is the terminal line that shows s.
func lineOf(t *testing.T, m Model, s string) int {
	t.Helper()
	for i, l := range strings.Split(m.View(), "\n") {
		if strings.Contains(l, s) {
			return i
		}
	}
	t.Fatalf("%q not shown:\n%s", s, m.View())
	return -1
}

func TestMouse(t *testing.T) {
	m := testModel(t, 100, 30)
	ls := &listScreen{}
	m.screens[1] = ls

	if v := m.View(); strings.Contains(v, "\x1b]7717") {
		t.Fatal("row marks reach the terminal")
	}
	// Click the second menu entry: opens the list.
	m = click(m, 3, lineOf(t, m, "2 List"), tea.MouseButtonLeft)
	if m.active != 1 || !m.focusMain {
		t.Fatalf("menu click: active %d focus %v", m.active, m.focusMain)
	}
	checkSize(t, m.View(), 100, 30)

	// Click a row: the cursor goes there; again: enter.
	m = click(m, 40, lineOf(t, m, "row05"), tea.MouseButtonLeft)
	if ls.cursor != 5 || len(ls.opened) != 0 {
		t.Fatalf("row click: cursor %d opened %v", ls.cursor, ls.opened)
	}
	m = click(m, 40, lineOf(t, m, "row05"), tea.MouseButtonLeft)
	if len(ls.opened) != 1 || ls.opened[0] != 5 {
		t.Fatalf("second click should open row 5: %v", ls.opened)
	}
	m = click(m, 40, lineOf(t, m, "row02"), tea.MouseButtonLeft)
	if ls.cursor != 2 {
		t.Fatalf("click up: cursor %d", ls.cursor)
	}
	// A click on the title line does nothing.
	m = click(m, 40, lineOf(t, m, "Title"), tea.MouseButtonLeft)
	if ls.cursor != 2 || len(ls.opened) != 1 {
		t.Fatal("title click changed the list")
	}

	// The wheel scrolls the screen…
	for range 30 {
		m = click(m, 40, 10, tea.MouseButtonWheelDown)
	}
	if ls.cursor != 32 || !strings.Contains(m.View(), "row32") {
		t.Fatalf("wheel: cursor %d", ls.cursor)
	}
	m = click(m, 40, lineOf(t, m, "row30"), tea.MouseButtonLeft)
	if ls.cursor != 30 {
		t.Fatalf("click after scrolling: cursor %d", ls.cursor)
	}
	// …and over the menu it moves the menu.
	m = click(m, 3, 5, tea.MouseButtonWheelDown)
	if m.active != 2 || m.focusMain {
		t.Fatalf("wheel in menu: active %d focus %v", m.active, m.focusMain)
	}
}
