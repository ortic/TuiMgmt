package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Keys are shown in three places:
//   - the status bar: the screen's first keys that fit (screens list their
//     keys most important first, and only those that apply to the selected
//     row), then "? all keys";
//   - the key help (?): every key of the screen as it is now, and the global ones;
//   - the action menu (enter or space where the screen doesn't use them):
//     the screen's actions as a list to pick from.

// Selector is implemented by screens that can name what their selected row
// is (a domain, an app): the action menu shows it as its title.
type Selector interface{ Selection() string }

// navKeys move around rather than do something: they are left out of the
// status bar and the action menu (the key help lists them).
var navKeys = []key.Binding{kMove, kPage, kEnds, dashScroll, kSQLHist, kSQLScroll, kBack, kSQLClose, kFilterIn, kInput}

func sameBinding(a, b key.Binding) bool {
	return a.Help() == b.Help() && strings.Join(a.Keys(), "\x00") == strings.Join(b.Keys(), "\x00")
}

func isNav(b key.Binding) bool {
	for _, n := range append(navKeys, formKeys...) {
		if sameBinding(b, n) {
			return true
		}
	}
	return false
}

// actionsOf is what the action menu offers of a screen's keys.
func actionsOf(bs []key.Binding) []key.Binding {
	var out []key.Binding
	for _, b := range bs {
		if b.Enabled() && b.Help().Key != "" && len(b.Keys()) > 0 && !isNav(b) {
			out = append(out, b)
		}
	}
	return out
}

func boundBy(bs []key.Binding, msg tea.KeyMsg) bool {
	for _, b := range bs {
		if key.Matches(msg, b) {
			return true
		}
	}
	return false
}

// withDesc is b with another description (lock or unlock, start or stop).
func withDesc(b key.Binding, desc string) key.Binding {
	return key.NewBinding(key.WithKeys(b.Keys()...), key.WithHelp(b.Help().Key, desc))
}

// keyMsgFor makes the key press a binding's key name stands for.
func keyMsgFor(k string) tea.KeyMsg {
	named := map[string]tea.KeyType{
		"enter": tea.KeyEnter, " ": tea.KeySpace, "esc": tea.KeyEsc, "tab": tea.KeyTab,
		"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
		"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "ctrl+t": tea.KeyCtrlT,
	}
	if t, ok := named[k]; ok {
		return tea.KeyMsg{Type: t}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}

// barView puts the keys on one line: as many of first as fit, then all of
// tail. more is shown in front of tail when keys of first were left out.
func (m Model) barView(first, tail []key.Binding, more key.Binding) string {
	st := m.help.Styles
	sep := st.ShortSeparator.Render(" • ")
	item := func(b key.Binding) string {
		return st.ShortKey.Render(b.Help().Key) + " " + st.ShortDesc.Render(b.Help().Desc)
	}
	join := func(bs []key.Binding) string {
		parts := make([]string, 0, len(bs))
		for _, b := range bs {
			if b.Enabled() && b.Help().Key != "" {
				parts = append(parts, item(b))
			}
		}
		return strings.Join(parts, sep)
	}
	var shown []key.Binding
	for _, b := range first {
		if b.Enabled() && b.Help().Key != "" && !isNav(b) {
			shown = append(shown, b)
		}
	}
	avail := m.width - 1
	for n := len(shown); n >= 0; n-- {
		t := tail
		if n < len(shown) && more.Help().Key != "" {
			t = append([]key.Binding{more}, tail...)
		}
		head, rest := join(shown[:n]), join(t)
		line := head
		if head != "" && rest != "" {
			line += sep
		}
		line += rest
		if lipgloss.Width(line) <= avail || n == 0 {
			return fit(" "+line, m.width, 1)
		}
	}
	return ""
}

var (
	kMoreKeys = key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "all keys"))
	kActEnter = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "actions"))
	kActSpace = key.NewBinding(key.WithKeys(" "), key.WithHelp("space", "actions"))
	kJump     = key.NewBinding(key.WithKeys("1"), key.WithHelp("1…0", "jump"))
)

// actionKey is the key that opens the action menu of the active screen
// (enter, or space where the screen uses enter), if it has one.
func (m Model) actionKey() (key.Binding, bool) {
	ks := m.screens[m.active].Keys()
	if len(actionsOf(ks)) == 0 {
		return key.Binding{}, false
	}
	if !boundBy(ks, tea.KeyMsg{Type: tea.KeyEnter}) {
		return kActEnter, true
	}
	if !boundBy(ks, tea.KeyMsg{Type: tea.KeySpace}) {
		return kActSpace, true
	}
	return key.Binding{}, false
}

// actionMenu is the list of a screen's actions, opened over it.
type actionMenu struct {
	title  string
	items  []key.Binding
	cursor int
}

func (m *Model) openMenu() bool {
	s := m.screens[m.active]
	items := actionsOf(s.Keys())
	if len(items) == 0 {
		return false
	}
	title := s.Title()
	if sel, ok := s.(Selector); ok && sel.Selection() != "" {
		title = sel.Selection()
	}
	m.menu = &actionMenu{title: title, items: items}
	return true
}

func (m Model) menuKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	mn := m.menu
	switch msg.String() {
	case "up", "k":
		mn.cursor = (mn.cursor - 1 + len(mn.items)) % len(mn.items)
		return m, nil
	case "down", "j":
		mn.cursor = (mn.cursor + 1) % len(mn.items)
		return m, nil
	case "home", "g":
		mn.cursor = 0
		return m, nil
	case "end", "G":
		mn.cursor = len(mn.items) - 1
		return m, nil
	case "esc", "left", "q", "?":
		m.menu = nil
		return m, nil
	case "enter", " ", "right":
		m.menu = nil
		return m.toScreen(keyMsgFor(mn.items[mn.cursor].Keys()[0]))
	}
	for _, b := range mn.items {
		if key.Matches(msg, b) {
			m.menu = nil
			return m.toScreen(msg)
		}
	}
	return m, nil
}

func (m Model) toScreen(msg tea.Msg) (tea.Model, tea.Cmd) {
	var c tea.Cmd
	m.screens[m.active], c = m.screens[m.active].Update(msg)
	return m, c
}

// box draws the action menu, at most maxH lines high.
func (mn *actionMenu) box(maxW, maxH int) string {
	keyW := 0
	for _, b := range mn.items {
		keyW = max(keyW, lipgloss.Width(b.Help().Key))
	}
	w := lipgloss.Width(mn.title)
	for _, b := range mn.items {
		w = max(w, keyW+2+lipgloss.Width(b.Help().Desc))
	}
	w = min(w+2, maxW-2) // padding inside, border outside
	rows := min(len(mn.items), max(1, maxH-4))
	off := min(max(0, mn.cursor-rows+1), len(mn.items)-rows)
	lines := []string{" " + styleSection.Render(ansi.Truncate(mn.title, w-2, "…"))}
	for i := off; i < off+rows; i++ {
		b := mn.items[i]
		text := fmt.Sprintf("%-*s  %s", keyW, b.Help().Key, b.Help().Desc)
		text = ansi.Truncate(text, w-2, "…")
		text += strings.Repeat(" ", max(0, w-2-lipgloss.Width(text)))
		if i == mn.cursor {
			lines = append(lines, styleMenuActive.Render(text))
		} else {
			lines = append(lines, styleMenuItem.Render(text))
		}
	}
	foot := "↑↓ enter · esc"
	if rows < len(mn.items) {
		foot = fmt.Sprintf("%d/%d · ", mn.cursor+1, len(mn.items)) + foot
	}
	lines = append(lines, " "+styleDim.Render(ansi.Truncate(foot, w-2, "")))
	return panelStyle(true).Render(lipgloss.NewStyle().Width(w).Render(strings.Join(lines, "\n")))
}

// overlay draws box over bg, with its top left corner at x, y.
func overlay(bg, box string, x, y int) string {
	ls := splitLines(bg)
	for i, bl := range splitLines(box) {
		if y+i < 0 || y+i >= len(ls) {
			continue
		}
		l := ls[y+i]
		left := ansi.Truncate(l, x, "")
		left += strings.Repeat(" ", max(0, x-ansi.StringWidth(left)))
		right := ansi.TruncateLeft(l, x+ansi.StringWidth(bl), "")
		ls[y+i] = left + "\x1b[0m" + bl + "\x1b[0m" + right
	}
	return strings.Join(ls, "\n")
}

// helpView lists the keys of the active screen and the global ones.
func (m Model) helpView(width int) string {
	var b strings.Builder
	cols := func(rows [][2]string) {
		keyW, descW := 0, 0
		for _, r := range rows {
			keyW, descW = max(keyW, lipgloss.Width(r[0])), max(descW, lipgloss.Width(r[1]))
		}
		cellW := 2 + keyW + 2 + descW + 2
		n := max(1, min(3, width/cellW))
		perCol := (len(rows) + n - 1) / n
		for i := range perCol {
			var line string
			for c := range n {
				j := c*perCol + i
				if j >= len(rows) {
					break
				}
				cell := "  " + styleBold.Render(fmt.Sprintf("%-*s", keyW, rows[j][0])) + "  " + rows[j][1]
				if c < n-1 {
					cell += strings.Repeat(" ", max(0, cellW-lipgloss.Width(cell)))
				}
				line += cell
			}
			b.WriteString(line + "\n")
		}
	}
	if m.focusMain {
		var rows [][2]string
		for _, k := range m.screens[m.active].Keys() {
			if k.Enabled() && k.Help().Key != "" {
				rows = append(rows, [2]string{k.Help().Key, k.Help().Desc})
			}
		}
		if ak, ok := m.actionKey(); ok {
			rows = append(rows, [2]string{ak.Help().Key, "menu of these actions"})
		}
		if len(rows) > 0 {
			b.WriteString(styleSection.Render(m.screens[m.active].Title()) + "\n")
			cols(rows)
			b.WriteString("\n")
		}
	}
	b.WriteString(styleSection.Render("Everywhere") + "\n")
	cols([][2]string{
		{"↑↓ / j k", "move in the menu"},
		{"enter / →", "open the screen"},
		{"esc / ←", "back to the menu"},
		{"tab", "switch menu/screen"},
		{"1 … 9, 0", "jump to a screen"},
		{"?", "show / hide this help"},
		{"q / ctrl+c", "quit"},
		{"mouse", "click a row (again: open)"},
		{"shift+drag", "select text"},
	})
	b.WriteString("\n" + styleDim.Render("esc or ? closes this help · start it with: ssh -t <server> sudo tuimgmt"))
	return b.String()
}
