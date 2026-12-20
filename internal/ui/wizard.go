package ui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/bootstrap"
)

// BootstrapDoneMsg tells every screen that the server is set up now.
type BootstrapDoneMsg struct{}

type (
	wizChecksMsg []bootstrap.Check
	wizEventMsg  bootstrap.Event
	wizClosedMsg struct{}
)

type wizPage int

const (
	pgChecks wizPage = iota
	pgOptions
	pgRunning
	pgDone
	pgFailed
)

type stepStatus int

const (
	stPending stepStatus = iota
	stRunning
	stOK
	stChanged
	stFailed
)

// Fields of the options page, in order.
const (
	fieldMariaDB = iota
	fieldPostgres
	fieldRedis
	fieldPHP
	fieldFirewall
	fieldUpdates
	fieldEmail
	fieldInstall
	fieldCount
)

const maxLogLines = 500

var (
	wizContinue = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "continue"))
	wizRecheck  = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "check again"))
	wizToggle   = key.NewBinding(key.WithKeys(" "), key.WithHelp("space", "toggle"))
	wizMove     = key.NewBinding(key.WithKeys("up", "down", "tab"), key.WithHelp("↑↓", "move"))
	wizBack     = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back"))
	wizRetry    = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "retry"))
	wizOpen     = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open dashboard"))
)

// wizard is the first-start setup: pre-checks, options, install, summary.
type wizard struct {
	env     *bootstrap.Env
	lenient bool
	dryRun  bool

	page     wizPage
	checks   []bootstrap.Check
	checking bool

	opts   bootstrap.Options
	cursor int
	email  textinput.Model

	steps  []bootstrap.Step
	status []stepStatus
	logs   []string
	err    error
	events chan bootstrap.Event

	quitArmed bool // ctrl+c pressed once while installing
}

func newWizard(env *bootstrap.Env, lenient bool) *wizard {
	ti := textinput.New()
	ti.Placeholder = "you@example.com (optional)"
	ti.CharLimit = 254
	ti.Width = 32
	ti.Prompt = ""
	opts := bootstrap.DefaultOptions()
	if env.Runner != nil && env.Files != nil {
		// Run again on a server that has things already: keep them as they are.
		opts = bootstrap.Detected(env.Runner, env.Files, env.Paths.StateFile)
		ti.SetValue(opts.Email)
	}
	return &wizard{env: env, lenient: lenient, dryRun: env.DryRun, opts: opts, email: ti}
}

func (w *wizard) Init() tea.Cmd { return w.runChecks() }

func (w *wizard) runChecks() tea.Cmd {
	w.checking = true
	e, lenient := w.env, w.lenient
	return func() tea.Msg { return wizChecksMsg(bootstrap.PreChecks(context.Background(), e, lenient)) }
}

func waitEvent(ch <-chan bootstrap.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return wizClosedMsg{}
		}
		return wizEventMsg(ev)
	}
}

func (w *wizard) start() tea.Cmd {
	w.opts.Email = strings.TrimSpace(w.email.Value())
	w.steps = bootstrap.Steps(w.opts)
	w.status = make([]stepStatus, len(w.steps))
	w.logs, w.err, w.page = nil, nil, pgRunning
	w.email.Blur()
	ch := make(chan bootstrap.Event, 256)
	w.events = ch
	e, o := w.env, w.opts
	go func() { _ = bootstrap.Run(context.Background(), e, o, ch) }()
	return waitEvent(ch)
}

// Running tells whether the installer is busy (quitting would interrupt apt).
func (w *wizard) Running() bool { return w.page == pgRunning }

// CapturesInput is true while the email field takes the keys.
func (w *wizard) CapturesInput() bool { return w.page == pgOptions && w.cursor == fieldEmail }

func (w *wizard) Keys() []key.Binding {
	switch w.page {
	case pgChecks:
		return []key.Binding{wizContinue, wizRecheck}
	case pgOptions:
		return []key.Binding{wizMove, wizToggle, wizContinue, wizBack}
	case pgDone:
		return []key.Binding{wizOpen}
	case pgFailed:
		return []key.Binding{wizRetry, wizBack}
	}
	return nil
}

func (w *wizard) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case wizChecksMsg:
		w.checks, w.checking = msg, false
	case wizEventMsg:
		w.apply(bootstrap.Event(msg))
		return waitEvent(w.events)
	case tea.KeyMsg:
		return w.handleKey(msg)
	}
	return nil
}

func (w *wizard) apply(ev bootstrap.Event) {
	switch ev.Kind {
	case bootstrap.StepStarted:
		w.status[ev.Step] = stRunning
	case bootstrap.StepDone:
		switch {
		case ev.Err != nil:
			w.status[ev.Step] = stFailed
		case ev.Changed:
			w.status[ev.Step] = stChanged
		default:
			w.status[ev.Step] = stOK
		}
	case bootstrap.LogLine:
		w.logs = append(w.logs, ev.Line)
		if len(w.logs) > maxLogLines {
			w.logs = w.logs[len(w.logs)-maxLogLines:]
		}
	case bootstrap.Finished:
		w.err = ev.Err
		w.quitArmed = false
		if ev.Err != nil {
			w.page = pgFailed
		} else {
			w.page = pgDone
		}
	}
}

func (w *wizard) handleKey(msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	switch w.page {
	case pgChecks:
		switch k {
		case "r":
			if !w.checking {
				return w.runChecks()
			}
		case "enter":
			if !w.checking && !bootstrap.Blocked(w.checks) {
				w.page = pgOptions
			}
		}
	case pgOptions:
		return w.optionsKey(msg)
	case pgDone:
		if k == "enter" {
			return func() tea.Msg { return BootstrapDoneMsg{} }
		}
	case pgFailed:
		switch k {
		case "r":
			return w.start()
		case "esc":
			w.page = pgOptions
		}
	}
	return nil
}

func (w *wizard) optionsKey(msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	move := func(d int) {
		w.cursor = (w.cursor + d + fieldCount) % fieldCount
		if w.cursor == fieldEmail {
			w.email.Focus()
		} else {
			w.email.Blur()
		}
	}
	switch k {
	case "up", "shift+tab":
		move(-1)
		return nil
	case "down", "tab":
		move(1)
		return nil
	case "esc":
		w.email.Blur()
		w.page = pgChecks
		return nil
	}
	if w.cursor == fieldEmail {
		if k == "enter" {
			move(1)
			return nil
		}
		var cmd tea.Cmd
		w.email, cmd = w.email.Update(msg)
		return cmd
	}
	switch k {
	case "k":
		move(-1)
	case "j":
		move(1)
	case " ", "enter", "x":
		switch w.cursor {
		case fieldMariaDB:
			// MariaDB → MySQL (Ubuntu) → none → MariaDB
			switch {
			case !w.opts.MariaDB:
				w.opts.MariaDB, w.opts.MySQL = true, false
			case !w.opts.MySQL && w.env.OS.ID == "ubuntu":
				w.opts.MySQL = true
			default:
				w.opts.MariaDB, w.opts.MySQL = false, false
			}
		case fieldPostgres:
			w.opts.Postgres = !w.opts.Postgres
		case fieldRedis:
			w.opts.Redis = !w.opts.Redis
		case fieldPHP:
			// off → the latest → every version from MinPHP on → off
			switch {
			case !w.opts.PHP:
				w.opts.PHP = true
			case !w.opts.PHPAll:
				w.opts.PHPAll = true
			default:
				w.opts.PHP, w.opts.PHPAll = false, false
			}
		case fieldFirewall:
			w.opts.Firewall = !w.opts.Firewall
		case fieldUpdates:
			w.opts.AutoUpdates = !w.opts.AutoUpdates
		case fieldInstall:
			if k == "enter" {
				return w.start()
			}
		}
	}
	return nil
}

func (w *wizard) View(width, height int) string {
	var b strings.Builder
	b.WriteString(styleSection.Render("Set up this server") + "\n\n")
	switch w.page {
	case pgChecks:
		b.WriteString(wrap("tuimgmt hasn't set up this server yet. It will install and configure nginx, Supervisor, certbot, ufw and fail2ban, and the databases and PHP you choose. First it checks the server:", width) + "\n\n")
		b.WriteString(w.checksView())
	case pgOptions:
		b.WriteString(w.optionsView(width))
	default:
		b.WriteString(w.progressView(width, height-2))
	}
	return b.String()
}

func (w *wizard) checksView() string {
	if w.checking {
		return styleDim.Render("  checking…")
	}
	var b strings.Builder
	for _, c := range w.checks {
		icon := styleOK.Render("✓")
		switch c.Level {
		case bootstrap.Warn:
			icon = styleWarn.Render("!")
		case bootstrap.Fail:
			icon = styleErr.Render("✗")
		}
		fmt.Fprintf(&b, "  %s %-26s %s\n", icon, c.Name, styleDim.Render(c.Detail))
	}
	b.WriteString("\n")
	if bootstrap.Blocked(w.checks) {
		b.WriteString(styleErr.Render("Fix the problems marked ✗, then press r to check again."))
	} else {
		b.WriteString("Press " + styleBold.Render("enter") + " to choose what to install.")
	}
	return b.String()
}

func (w *wizard) optionsView(width int) string {
	var b strings.Builder
	b.WriteString(wrap("Always installed: nginx, Supervisor, certbot, ufw, fail2ban.", width) + "\n\n")
	ports := make([]string, len(w.env.SSHPorts))
	for i, p := range w.env.SSHPorts {
		ports[i] = fmt.Sprint(p)
	}
	box := func(on bool) string {
		if on {
			return "[x]"
		}
		return "[ ]"
	}
	phpHint := "not installed (space: the latest, again: all from " + bootstrap.MinPHP + ")"
	if w.opts.PHP {
		phpHint = "the latest version from packages.sury.org, with composer"
		if w.opts.PHPAll {
			phpHint = "every version from " + bootstrap.MinPHP + " on, side by side; the newest is the default"
		}
	}
	sqlHint := "MySQL-compatible database, localhost only"
	switch {
	case w.opts.MySQL:
		sqlHint = "Ubuntu's MySQL instead of MariaDB, localhost only"
	case w.env.OS.ID == "ubuntu" && w.opts.MariaDB:
		sqlHint += " (space: MySQL instead)"
	}
	rows := []struct{ label, hint string }{
		{box(w.opts.MariaDB) + " " + w.opts.DBFlavor().Name, sqlHint},
		{box(w.opts.Postgres) + " PostgreSQL", "database, localhost only"},
		{box(w.opts.Redis) + " Redis", "cache, sessions, queues; a user per site"},
		{box(w.opts.PHP) + " PHP", phpHint},
		{box(w.opts.Firewall) + " Firewall", "allow SSH (" + strings.Join(ports, ", ") + "), HTTP, HTTPS; block the rest"},
		{box(w.opts.AutoUpdates) + " Auto updates", "install security updates automatically"},
		{"Let's Encrypt email", ""},
		{"[ Install ]", ""},
	}
	for i, r := range rows {
		marker := "  "
		label := fmt.Sprintf("%-21s", r.label)
		if i == w.cursor {
			marker = styleHeader.Render("› ")
			label = styleBold.Render(label)
		}
		switch i {
		case fieldEmail:
			b.WriteString(marker + label + " " + w.email.View() + "\n")
		case fieldInstall:
			b.WriteString("\n" + marker + label + "\n")
		default:
			b.WriteString(marker + label + " " + styleDim.Render(r.hint) + "\n")
		}
	}
	if !w.opts.MariaDB && !w.opts.Postgres {
		b.WriteString("\n" + styleDim.Render(wrap("No database: sites get none. One can be installed later in Settings.", width)))
	}
	if !w.opts.Firewall {
		b.WriteString("\n" + styleWarn.Render(wrap("Without the firewall every port that a program opens can be reached from the internet.", width)))
	}
	if w.dryRun {
		b.WriteString("\n" + styleWarn.Render(wrap("Dry run: commands are only listed, nothing is changed.", width)))
	}
	return b.String()
}

func (w *wizard) progressView(width, height int) string {
	var b strings.Builder
	lines := 0
	for i, s := range w.steps {
		var icon, note string
		switch w.status[i] {
		case stPending:
			icon = styleDim.Render("·")
		case stRunning:
			icon, note = styleWarn.Render("▸"), styleWarn.Render("running…")
		case stOK:
			icon, note = styleOK.Render("✓"), styleDim.Render("ok")
		case stChanged:
			icon, note = styleOK.Render("✓"), styleOK.Render("done")
		case stFailed:
			icon, note = styleErr.Render("✗"), styleErr.Render("failed")
		}
		fmt.Fprintf(&b, "  %s %-36s %s\n", icon, s.Name, note)
		lines++
	}
	b.WriteString("\n")
	lines++
	switch w.page {
	case pgDone:
		msg := "The server is set up."
		if w.dryRun {
			msg = "Dry run finished; nothing was changed."
		}
		b.WriteString(styleOK.Render(msg) + " ")
		if len(w.env.PHPVersions) > 0 {
			b.WriteString("PHP " + strings.Join(w.env.PHPVersions, ", ") + ". ")
		}
		b.WriteString("Press " + styleBold.Render("enter") + " for the dashboard.\n")
		lines++
	case pgFailed:
		e := wrap(w.err.Error(), width)
		b.WriteString(styleErr.Render(e) + "\n")
		b.WriteString(styleDim.Render("r runs it again (done steps are skipped) · esc back to the options · q quit") + "\n")
		lines += strings.Count(e, "\n") + 2
	}
	if w.quitArmed {
		b.WriteString(styleWarn.Render("The installer is running. Press ctrl+c again to quit anyway.") + "\n")
		lines++
	}
	// The rest of the height shows the newest output.
	room := height - lines - 1
	if room >= 2 && len(w.logs) > 0 {
		b.WriteString(styleSection.Render("Output") + "\n")
		start := max(0, len(w.logs)-(room-1))
		for _, l := range w.logs[start:] {
			b.WriteString(styleDim.Render(strings.ReplaceAll(l, "\t", "  ")) + "\n")
		}
	}
	return b.String()
}
