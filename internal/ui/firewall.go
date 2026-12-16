package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/firewall"
	"tuimgmt/internal/sys"
)

type fwLoadedMsg struct {
	st      firewall.Status
	exposed []firewall.Exposed
	ports   []int
	client  string
	err     error
}

var (
	kAddRule  = key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "add rule"))
	kFWToggle = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "on/off"))
)

type firewallScreen struct {
	deps           Deps
	st             firewall.Status
	exposed        []firewall.Exposed
	sshPorts       []int
	client         string
	loadErr        error
	loaded         bool
	cursor, offset int

	mode     screenMode
	form     *form
	formKind string // add, delete, toggle
	target   firewall.Rule
	busy     string
	msg      string
	msgErr   bool
	logs     []string
}

func newFirewallScreen(deps Deps) *firewallScreen { return &firewallScreen{deps: deps} }

func (f *firewallScreen) Title() string       { return "Firewall" }
func (f *firewallScreen) Init() tea.Cmd       { return f.load() }
func (f *firewallScreen) CapturesInput() bool { return f.mode == modeForm }

func (f *firewallScreen) Keys() []key.Binding {
	switch f.mode {
	case modeForm:
		return formKeys
	case modeBusy:
		return nil
	}
	return []key.Binding{kMove, kAddRule, kDelete, kFWToggle, kRefresh}
}

func (f *firewallScreen) load() tea.Cmd {
	r := f.deps.Runner
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		m := firewall.NewManager(ctx, r)
		st, err := m.Status(ctx)
		ls, _ := sys.ListeningTCP(ctx, r)
		return fwLoadedMsg{st: st, exposed: firewall.Exposure(ls, st), ports: m.SSHPorts, client: sys.SSHClientIP(), err: err}
	}
}

func (f *firewallScreen) start(title string, fn func(context.Context, *firewall.Manager) error) tea.Cmd {
	f.mode, f.busy, f.msg = modeBusy, title, ""
	r := f.deps.Runner
	return runTask(f.deps, "firewall", title, func(ctx context.Context, log func(string)) error {
		m := firewall.NewManager(ctx, r)
		m.Log = log
		return fn(ctx, m)
	})
}

func (f *firewallScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case fwLoadedMsg:
		f.st, f.exposed, f.sshPorts, f.client, f.loadErr, f.loaded = msg.st, msg.exposed, msg.ports, msg.client, msg.err, true
		f.cursor = max(0, min(f.cursor, len(f.st.Rules)-1))
	case dataChangedMsg:
		return f, f.load()
	case opMsg:
		if msg.owner != "firewall" {
			return f, nil
		}
		f.mode, f.logs = modeList, msg.logs
		f.msg, f.msgErr = opResult(msg)
		return f, func() tea.Msg { return dataChangedMsg{} }
	case tea.KeyMsg:
		return f, f.key(msg)
	}
	return f, nil
}

func (f *firewallScreen) key(msg tea.KeyMsg) tea.Cmd {
	switch f.mode {
	case modeForm:
		act, cmd := f.form.Update(msg)
		switch act {
		case formCancel:
			f.mode = modeList
		case formSubmit:
			return f.submit()
		}
		return cmd
	case modeBusy:
		return nil
	}
	switch msg.String() {
	case "up", "k":
		f.cursor = max(0, f.cursor-1)
	case "down", "j":
		f.cursor = max(0, min(len(f.st.Rules)-1, f.cursor+1))
	case "r":
		return f.load()
	case "n":
		fm := newForm("Add firewall rule", "Add")
		fm.intro = "Incoming connections. limit allows, but blocks an IP that opens 6 or more connections in 30 seconds."
		fm.choice("action", "Action", []string{"allow", "deny", "limit", "reject"}, 0, "←→ to change")
		fm.text("port", "Port", "", "e.g. 8080, or a range like 8000:8100")
		fm.choice("proto", "Protocol", []string{"tcp", "udp", "any"}, 0, "")
		fm.text("from", "From", "", "IP or range like 10.0.0.0/8; empty: anywhere")
		fm.text("comment", "Comment", "", "optional")
		f.form, f.formKind, f.mode = fm, "add", modeForm
	case "d":
		if f.cursor < len(f.st.Rules) {
			r := f.st.Rules[f.cursor]
			fm := newForm(fmt.Sprintf("Delete rule %d", r.Num), "Delete")
			fm.intro = r.String() + ". Rules that keep your SSH session reachable can't be deleted."
			f.form, f.formKind, f.target, f.mode = fm, "delete", r, modeForm
		}
	case "e":
		fm := newForm("Turn the firewall off", "Turn off")
		fm.intro = "Every port a program opens can then be reached from the internet, MariaDB's excepted (it listens on 127.0.0.1)."
		if !f.st.Active {
			fm = newForm("Turn the firewall on", "Turn on")
			fm.intro = "SSH (port " + joinInts(f.sshPorts) + ") is allowed first, so this session stays open. Then everything incoming that no rule allows is blocked."
		}
		f.form, f.formKind, f.mode = fm, "toggle", modeForm
	}
	return nil
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

func (f *firewallScreen) submit() tea.Cmd {
	fm := f.form
	switch f.formKind {
	case "add":
		s := firewall.Spec{Action: fm.val("action"), Port: fm.val("port"), Proto: fm.val("proto"), From: fm.val("from"), Comment: fm.val("comment")}
		if err := s.Validate(); err != nil {
			fm.err = err.Error()
			return nil
		}
		return f.start("add rule "+s.Action+" "+s.Port, func(ctx context.Context, m *firewall.Manager) error { return m.Add(ctx, s) })
	case "delete":
		r := f.target
		return f.start(fmt.Sprintf("delete rule %d", r.Num), func(ctx context.Context, m *firewall.Manager) error { return m.Delete(ctx, r) })
	case "toggle":
		if f.st.Active {
			return f.start("firewall off", func(ctx context.Context, m *firewall.Manager) error { return m.Disable(ctx) })
		}
		return f.start("firewall on", func(ctx context.Context, m *firewall.Manager) error { return m.Enable(ctx) })
	}
	return nil
}

func (f *firewallScreen) View(width, height int) string {
	switch f.mode {
	case modeForm:
		return f.form.View(width)
	case modeBusy:
		return styleSection.Render("Firewall (ufw)") + "\n\n" + styleWarn.Render(f.busy+" …")
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Firewall (ufw)") + "\n")
	if !f.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	if f.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("ufw: "+firstLine(f.loadErr.Error()), width)) + "\n")
	}
	if f.st.Active {
		b.WriteString(styleOK.Render("● active") + styleDim.Render(" · "+f.st.Defaults) + "\n")
	} else if f.loadErr == nil {
		b.WriteString(styleErr.Render(wrap("● off: every port is reachable. e turns it on (SSH stays open).", width)) + "\n")
	}
	you := "SSH port " + joinInts(f.sshPorts) + " is protected"
	if f.client != "" {
		you += ", your address " + f.client
	}
	b.WriteString(styleDim.Render(wrap(you, width)) + "\n")

	ports := f.portsView(width)
	result := resultView(f.msg, f.msgErr, f.logs, width)
	if len(f.st.Rules) == 0 {
		if f.st.Active {
			b.WriteString("\nNo rules. Press " + styleBold.Render("n") + " to add one.\n")
		}
	} else {
		rows := make([][]string, len(f.st.Rules))
		for i, r := range f.st.Rules {
			to := r.To
			if r.V6 {
				to += " (v6)"
			}
			act := r.Action
			switch r.Action {
			case "ALLOW":
				act = styleOK.Render(act)
			case "LIMIT":
				act = styleWarn.Render(act)
			default:
				act = styleErr.Render(act)
			}
			if r.Dir != "IN" {
				act += " " + r.Dir
			}
			rows[i] = []string{strconv.Itoa(r.Num), to, act, r.From, r.Comment}
		}
		tableH := max(3, height-3-countLines(ports)-countLines(result)-1)
		b.WriteString(table([]column{{"#", 3}, {"TO", 18}, {"ACTION", 9}, {"FROM", 18}, {"COMMENT", 0}}, rows, f.cursor, &f.offset, width, min(tableH, len(rows)+1)))
	}
	b.WriteString("\n" + ports + result)
	return b.String()
}

func (f *firewallScreen) portsView(width int) string {
	if len(f.exposed) == 0 {
		return ""
	}
	var parts []string
	for _, e := range f.exposed {
		p := strconv.Itoa(e.Port)
		if e.Process != "" {
			p += " " + e.Process
		}
		switch e.State {
		case "open":
			p += " " + styleOK.Render("open")
		case "restricted":
			p += " " + styleWarn.Render("restricted")
		case "blocked":
			p += " " + styleErr.Render("blocked")
		default:
			p += " " + styleDim.Render("local")
		}
		parts = append(parts, p)
	}
	return styleSection.Render("Listening ports") + "\n" + wrap(strings.Join(parts, styleDim.Render(" · ")), width) + "\n"
}
