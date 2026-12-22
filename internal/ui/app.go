// Package ui is the Bubble Tea interface of tuimgmt.
package ui

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/sys"
)

// Deps is what the screens need from the outside.
type Deps struct {
	Runner       sys.Runner
	Files        sys.Files
	Paths        sys.Paths
	OS           sys.OSRelease
	Version      string
	DryRun       bool
	Bootstrapped bool
	// Wizard starts the setup wizard instead of the menu.
	Wizard bool
	// Lenient turns root and OS problems into warnings (--dev, --force).
	Lenient bool
	// LogRoot is prepended to log paths (tests).
	LogRoot string
	// DNS is the DNS validation that waits for its records; New makes it.
	DNS *certs.DNSPrompt

	running *atomic.Int32 // changes going on; set by New
}

// Screen is one entry of the menu.
type Screen interface {
	Title() string
	Init() tea.Cmd
	Update(msg tea.Msg) (Screen, tea.Cmd)
	View(width, height int) string
	Keys() []key.Binding
}

// InputCapturer is implemented by screens that currently take text input,
// so that keys like q aren't taken as commands.
type InputCapturer interface{ CapturesInput() bool }

// SubViewer is implemented by screens with a view inside them (a log, a
// jail): esc and ← close that view instead of going back to the menu.
type SubViewer interface{ InSubView() bool }

type globalKeys struct {
	Quit, Help, Next, Prev, Focus, Back, Up, Down key.Binding
}

var keys = globalKeys{
	Quit:  key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
	Help:  key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
	Next:  key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "switch panel")),
	Prev:  key.NewBinding(key.WithKeys("shift+tab")),
	Focus: key.NewBinding(key.WithKeys("enter", "right", "l"), key.WithHelp("enter", "open")),
	Back:  key.NewBinding(key.WithKeys("esc", "left"), key.WithHelp("esc", "menu")),
	Up:    key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
	Down:  key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
}

const sidebarWidth = 18

// Model is the root of the interface: menu on the left, screen on the right.
type Model struct {
	deps      Deps
	screens   []Screen
	active    int
	focusMain bool
	showHelp  bool
	width     int
	height    int
	help      help.Model
	wizard    *wizard
	quitArmed bool        // quit was pressed once while a change runs
	menu      *actionMenu // the action menu, when it is open
}

// New builds the interface with all screens.
func New(deps Deps) Model {
	deps.running = new(atomic.Int32)
	if deps.DNS == nil {
		deps.DNS = &certs.DNSPrompt{}
	}
	screens := []Screen{
		newDashboard(deps),
		newSitesScreen(deps),
		newAppsScreen(deps),
		newLogsScreen(deps),
		newUsersScreen(deps),
		newMariaDBScreen(deps),
		newFirewallScreen(deps),
		newFail2banScreen(deps),
		newCertsScreen(deps),
		newSettingsScreen(deps),
	}
	m := Model{deps: deps, screens: screens, help: help.New()}
	if deps.Wizard {
		m.wizard = newWizard(&bootstrap.Env{
			Runner: deps.Runner, Files: deps.Files, Paths: deps.Paths, OS: deps.OS,
			DryRun: deps.DryRun, Version: deps.Version,
		}, deps.Lenient)
	}
	return m
}

func (m Model) Init() tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(m.screens)+1)
	if m.wizard != nil {
		cmds = append(cmds, m.wizard.Init())
	}
	for _, s := range m.screens {
		cmds = append(cmds, s.Init())
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case BootstrapDoneMsg:
		m.wizard = nil
		m.deps.Bootstrapped = true
	case openLogMsg:
		for i, s := range m.screens {
			if _, ok := s.(*logsScreen); ok {
				m.active, m.focusMain = i, true
			}
		}
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case tea.KeyMsg:
		if m.wizard != nil {
			return m.wizardKey(msg)
		}
		return m.handleKey(msg)
	}
	// Results of background jobs go to every screen; each one ignores
	// the messages that aren't its own.
	var cmds []tea.Cmd
	if m.wizard != nil {
		cmds = append(cmds, m.wizard.Update(msg))
	}
	for i, s := range m.screens {
		var c tea.Cmd
		m.screens[i], c = s.Update(msg)
		cmds = append(cmds, c)
	}
	return m, tea.Batch(cmds...)
}

func (m Model) wizardKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	w := m.wizard
	switch msg.String() {
	case "ctrl+c":
		// Quitting in the middle of apt leaves dpkg half done: ask twice.
		if w.Running() && !w.quitArmed {
			w.quitArmed = true
			return m, nil
		}
		return m, tea.Quit
	case "q":
		if !w.Running() && !w.CapturesInput() {
			return m, tea.Quit
		}
	}
	return m, w.Update(msg)
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	capturing := false
	if c, ok := m.screens[m.active].(InputCapturer); ok && m.focusMain {
		capturing = c.CapturesInput()
	}
	wasArmed := m.quitArmed
	m.quitArmed = false
	quit := func() (tea.Model, tea.Cmd) {
		// Quitting in the middle of apt or a restore leaves it half done.
		if m.deps.running.Load() > 0 && !wasArmed {
			m.quitArmed = true
			return m, nil
		}
		return m, tea.Quit
	}
	if msg.String() == "ctrl+c" {
		return quit()
	}
	if m.menu != nil {
		return m.menuKey(msg)
	}
	if m.showHelp && !capturing && (msg.String() == "esc" || msg.String() == "left") {
		m.showHelp = false
		return m, nil
	}
	if !capturing {
		switch {
		case key.Matches(msg, keys.Quit):
			return quit()
		case key.Matches(msg, keys.Help):
			m.showHelp = !m.showHelp
			return m, nil
		case key.Matches(msg, keys.Next), key.Matches(msg, keys.Prev):
			m.focusMain = !m.focusMain
			return m, nil
		}
		// 1..9, 0 jump straight to a screen.
		if s := msg.String(); len(s) == 1 && s[0] >= '0' && s[0] <= '9' {
			i := int(s[0] - '1')
			if s == "0" {
				i = 9
			}
			if i < len(m.screens) {
				m.active, m.focusMain = i, true
			}
			return m, nil
		}
	}
	if !m.focusMain {
		switch {
		case key.Matches(msg, keys.Up):
			m.active = (m.active - 1 + len(m.screens)) % len(m.screens)
		case key.Matches(msg, keys.Down):
			m.active = (m.active + 1) % len(m.screens)
		case key.Matches(msg, keys.Focus):
			m.focusMain = true
		}
		return m, nil
	}
	sub := false
	if v, ok := m.screens[m.active].(SubViewer); ok {
		sub = v.InSubView()
	}
	if !capturing && !sub && key.Matches(msg, keys.Back) {
		m.focusMain = false
		return m, nil
	}
	if ak, ok := m.actionKey(); ok && !capturing && key.Matches(msg, ak) {
		m.showHelp = false
		m.openMenu()
		return m, nil
	}
	return m.toScreen(msg)
}

func (m Model) View() string { return stripMarks(m.frame()) }

// frame is the view with the row marks of the tables (see mouse.go).
func (m Model) frame() string {
	if m.width == 0 {
		return "starting…"
	}
	if m.width < 60 || m.height < 16 {
		return fmt.Sprintf("Terminal too small (%dx%d). tuimgmt needs at least 60x16.", m.width, m.height)
	}

	header := m.headerView()
	status := m.statusView()
	bodyH := m.height - lipgloss.Height(header) - lipgloss.Height(status)

	if m.wizard != nil {
		w := m.width - 4
		body := panelStyle(true).Padding(0, 1).Render(fit(m.wizard.View(w, bodyH-2), w, bodyH-2))
		return lipgloss.JoinVertical(lipgloss.Left, header, body, status)
	}

	var main string
	mainW := m.width - sidebarWidth - 6 // borders of both panels + padding of the main one
	if m.showHelp {
		main = fit(m.helpView(mainW), mainW, bodyH-2)
	} else {
		main = fit(m.screens[m.active].View(mainW, bodyH-2), mainW, bodyH-2)
	}
	if m.menu != nil {
		box := m.menu.box(mainW, bodyH-2)
		bw, bh := lipgloss.Width(box), lipgloss.Height(box)
		main = overlay(main, box, max(0, (mainW-bw)/2), max(0, (bodyH-2-bh)/3))
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top,
		panelStyle(!m.focusMain).Render(fit(m.menuView(), sidebarWidth, bodyH-2)),
		panelStyle(m.focusMain).Padding(0, 1).Render(main),
	)
	return lipgloss.JoinVertical(lipgloss.Left, header, body, status)
}

func (m Model) headerView() string {
	host := m.deps.OS.PrettyName
	if host == "" {
		host = "unknown OS"
	}
	left := styleHeader.Render(" TuiMgmt ") + styleDim.Render(m.deps.Version+" · "+host)
	var badges []string
	if m.deps.DryRun {
		badges = append(badges, styleBadge.Render("DRY RUN"))
	}
	if !m.deps.Bootstrapped {
		badges = append(badges, styleBadge.Render("NOT SET UP"))
	}
	right := strings.Join(badges, " ")
	// The badges matter more than the OS name: cut the left part first.
	leftW := min(lipgloss.Width(left), m.width-lipgloss.Width(right)-1)
	left = lipgloss.NewStyle().MaxWidth(leftW).Render(left)
	gap := max(1, m.width-lipgloss.Width(left)-lipgloss.Width(right))
	return fit(left+strings.Repeat(" ", gap)+right, m.width, 1)
}

func (m Model) menuView() string {
	var b strings.Builder
	for i, s := range m.screens {
		n := fmt.Sprintf("%d", (i+1)%10)
		label := fmt.Sprintf("%s %s", styleDim.Render(n), s.Title())
		line := fmt.Sprintf("%-*s", sidebarWidth-2, n+" "+s.Title())
		switch {
		case i == m.active && !m.focusMain:
			b.WriteString(styleMenuActive.Render(line))
		case i == m.active:
			b.WriteString(styleMenuCurrent.Render(line))
		default:
			b.WriteString(styleMenuItem.Render(label))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (m Model) statusView() string {
	if m.wizard != nil {
		bs := m.wizard.Keys()
		if m.wizard.Running() {
			bs = append(bs, key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c ×2", "abort")))
		} else {
			bs = append(bs, keys.Quit)
		}
		return fit(" "+m.help.ShortHelpView(bs), m.width, 1)
	}
	if m.quitArmed && m.deps.running.Load() > 0 {
		return fit(" "+styleWarn.Render("A change is still running. Press q or ctrl+c again to quit anyway."), m.width, 1)
	}
	if m.menu != nil {
		return m.barView(nil, []key.Binding{kMove, kMenuRun, kMenuClose}, key.Binding{})
	}
	if m.showHelp {
		return m.barView(nil, []key.Binding{kHelpClose, keys.Quit}, key.Binding{})
	}
	if !m.focusMain {
		return m.barView(nil, []key.Binding{keys.Up, keys.Down, keys.Focus, kJump, keys.Help, keys.Quit}, key.Binding{})
	}
	s := m.screens[m.active]
	if c, ok := s.(InputCapturer); ok && c.CapturesInput() {
		// esc, tab and q belong to the form now
		return fit(" "+m.help.ShortHelpView(s.Keys()), m.width, 1)
	}
	var tail []key.Binding
	if ak, ok := m.actionKey(); ok {
		tail = append(tail, ak)
	}
	back := keys.Back
	if v, ok := s.(SubViewer); ok && v.InSubView() {
		back = kBack
	}
	tail = append(tail, back)
	return m.barView(s.Keys(), tail, kMoreKeys)
}

var (
	kMenuRun   = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter/letter", "run"))
	kMenuClose = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close"))
	kHelpClose = key.NewBinding(key.WithKeys("esc", "?"), key.WithHelp("esc/?", "close help"))
)
