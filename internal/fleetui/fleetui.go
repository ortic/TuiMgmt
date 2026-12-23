// Package fleetui is the TUI of tuimgmt-fleet: the list of servers, each
// asked over SSH, and the way into the TUI of one of them.
package fleetui

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"tuimgmt/internal/fleet"
	"tuimgmt/internal/status"
	"tuimgmt/internal/uikit"
)

const (
	refreshEvery = 2 * time.Minute
	atOnce       = 8 // servers asked at the same time
)

// Deps is what the TUI needs; tests replace Check.
type Deps struct {
	Path    string // fleet.toml
	SSH     *fleet.SSH
	Check   func(ctx context.Context, host string) fleet.Result
	Hosts   []string // aliases to choose from when adding
	Version string
}

type (
	resultMsg struct {
		host string
		res  fleet.Result
	}
	tickMsg     struct{}
	returnedMsg struct { // from a server's TUI or shell
		host string
		err  error
	}
)

// confirm is a question before something changes.
type confirm struct {
	text string
	yes  func() tea.Cmd
}

// Model is the bubbletea model.
type Model struct {
	d       Deps
	servers []fleet.Server
	results map[string]fleet.Result // by SSH target, the last answer
	last    map[string]fleet.Result // the last good one
	asking  map[string]bool
	sem     chan struct{}

	cursor, offset int
	w, h           int
	filter         textinput.Model
	typing, help   bool
	ask            *confirm
	add            *addForm
	msg            string
	msgErr         bool
}

// New reads the list.
func New(d Deps) (*Model, error) {
	if d.Check == nil {
		d.Check = d.SSH.Check
	}
	m := &Model{d: d, results: map[string]fleet.Result{}, last: map[string]fleet.Result{}, asking: map[string]bool{}, sem: make(chan struct{}, atOnce), w: 80, h: 24}
	m.filter = textinput.New()
	m.filter.Prompt = "find: "
	m.filter.CharLimit = 100
	return m, m.load()
}

// load reads the list, servers of a group next to each other.
func (m *Model) load() error {
	ss, err := fleet.Load(m.d.Path)
	if err != nil {
		return err
	}
	var groups []string
	for _, s := range ss {
		if !slices.Contains(groups, s.Group) {
			groups = append(groups, s.Group)
		}
	}
	slices.SortStableFunc(ss, func(a, b fleet.Server) int {
		return slices.Index(groups, a.Group) - slices.Index(groups, b.Group)
	})
	m.servers = ss
	m.move(0)
	return nil
}

// Init asks every server.
func (m *Model) Init() tea.Cmd { return tea.Batch(m.refresh(true), tick()) }

func tick() tea.Cmd { return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return tickMsg{} }) }

func (m *Model) check(host string) tea.Cmd {
	if m.asking[host] {
		return nil
	}
	m.asking[host] = true
	return func() tea.Msg {
		m.sem <- struct{}{}
		defer func() { <-m.sem }()
		return resultMsg{host, m.d.Check(context.Background(), host)}
	}
}

// refresh asks the servers again; byHand also those that refused.
func (m *Model) refresh(byHand bool) tea.Cmd {
	var cmds []tea.Cmd
	for _, s := range m.servers {
		if byHand || m.results[s.SSH].Retry() {
			cmds = append(cmds, m.check(s.SSH))
		}
	}
	return tea.Batch(cmds...)
}

// shown are the servers the search leaves: by name, group or one of their
// sites. sites are the matching ones.
func (m *Model) shown() (out []fleet.Server, sites [][]string) {
	q := strings.ToLower(strings.TrimSpace(m.filter.Value()))
	for _, s := range m.servers {
		var hits []string
		if q == "" {
			out, sites = append(out, s), append(sites, nil)
			continue
		}
		if st := m.last[s.SSH].Status; st != nil {
			for _, x := range st.Sites {
				for _, d := range append([]string{x.Domain}, x.Aliases...) {
					if strings.Contains(strings.ToLower(d), q) {
						hits = append(hits, d)
					}
				}
			}
		}
		if len(hits) > 0 || strings.Contains(strings.ToLower(s.Name+"\n"+s.SSH+"\n"+s.Group), q) {
			out, sites = append(out, s), append(sites, hits)
		}
	}
	return out, sites
}

func (m *Model) selected() (fleet.Server, bool) {
	ss, _ := m.shown()
	if m.cursor < len(ss) {
		return ss[m.cursor], true
	}
	return fleet.Server{}, false
}

func (m *Model) move(d int) {
	ss, _ := m.shown()
	m.cursor = max(0, min(m.cursor+d, len(ss)-1))
}

// session is a program that gets the terminal. When it fails, what it said
// stays on the screen until enter is pressed.
type session struct {
	*exec.Cmd
	in  io.Reader
	out io.Writer
}

func (s *session) SetStdin(r io.Reader)  { s.in = r; s.Stdin = r }
func (s *session) SetStdout(w io.Writer) { s.out = w; s.Stdout = w }
func (s *session) SetStderr(w io.Writer) { s.Stderr = w }
func (s *session) Run() error {
	err := s.Cmd.Run()
	if err != nil {
		fmt.Fprintf(s.out, "\n[%v] enter: back to the list ", err)
		b := make([]byte, 1)
		for {
			if n, rerr := s.in.Read(b); rerr != nil || n > 0 && (b[0] == '\n' || b[0] == '\r') {
				break
			}
		}
	}
	return err
}

func (m *Model) run(host string, c *exec.Cmd) tea.Cmd {
	return tea.Exec(&session{Cmd: c}, func(err error) tea.Msg { return returnedMsg{host, err} })
}

func (m *Model) say(err error, ok string) {
	m.msg, m.msgErr = ok, false
	if err != nil {
		m.msg, m.msgErr = err.Error(), true
	}
}

// Update handles a message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tickMsg:
		return m, tea.Batch(m.refresh(false), tick())
	case resultMsg:
		delete(m.asking, msg.host)
		m.results[msg.host] = msg.res
		if msg.res.State == fleet.OK {
			m.last[msg.host] = msg.res
		}
		m.move(0)
	case returnedMsg:
		return m, m.check(msg.host)
	case addedMsg:
		return m, m.added(msg)
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		return m, m.key(msg)
	}
	return m, nil
}

func (m *Model) key(msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	switch {
	case m.add != nil:
		return m.addKey(msg)
	case m.ask != nil:
		yes := m.ask.yes
		m.ask = nil
		if k == "y" {
			return yes()
		}
		return nil
	case m.help:
		m.help = false
		return nil
	case m.typing:
		switch k {
		case "esc":
			m.filter.SetValue("")
			m.typing = false
		case "enter":
			m.typing = false
		case "up", "down":
			m.move(map[string]int{"up": -1, "down": 1}[k])
			return nil
		default:
			var cmd tea.Cmd
			m.filter, cmd = m.filter.Update(msg)
			m.cursor = 0
			return cmd
		}
		m.filter.Blur()
		m.move(0)
		return nil
	}
	m.msg = ""
	switch k {
	case "q":
		return tea.Quit
	case "?":
		m.help = true
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.move(len(m.servers))
	case "/":
		m.typing = true
		return m.filter.Focus()
	case "esc":
		m.filter.SetValue("")
	case "a":
		m.add = newAddForm(m.d.Hosts, m.servers)
		return textinput.Blink
	case "r":
		if err := m.load(); err != nil { // it may have been edited
			m.say(err, "")
			return nil
		}
		return m.refresh(true)
	}
	s, ok := m.selected()
	if !ok {
		return nil
	}
	r := m.results[s.SSH]
	switch k {
	case "enter":
		if r.State == fleet.NoTuimgmt {
			return m.install(s)
		}
		return m.run(s.SSH, m.d.SSH.Open(s.SSH))
	case "s":
		return m.run(s.SSH, m.d.SSH.Shell(s.SSH))
	case "i":
		if r.State == fleet.NoTuimgmt {
			return m.install(s)
		}
	case "p":
		if r.State == fleet.NoSudo && r.User != "" {
			m.ask = &confirm{"Write this rule to /etc/sudoers.d/tuimgmt-fleet on " + s.Name + "?\n\n" + r.Sudoers() + "\n\nIt lets this user read the status without a password, nothing else. sudo asks for the password once now.",
				func() tea.Cmd { return m.run(s.SSH, m.d.SSH.AllowStatus(s.SSH)) }}
		}
	case "d":
		m.ask = &confirm{"Take " + s.Name + " off the list? Nothing changes on the server.", func() tea.Cmd {
			err := fleet.Remove(m.d.Path, s.Name)
			if err == nil {
				err = m.load()
			}
			m.say(err, s.Name+" is off the list")
			return nil
		}}
	}
	return nil
}

func (m *Model) install(s fleet.Server) tea.Cmd {
	m.ask = &confirm{"Install the newest tuimgmt release on " + s.Name + " (" + s.SSH + ") and start its setup? The setup installs nginx and the rest only after you confirm it there.",
		func() tea.Cmd { return m.run(s.SSH, m.d.SSH.Install(s.SSH)) }}
	return nil
}

// View draws the screen.
func (m *Model) View() string {
	var body, keys string
	switch {
	case m.add != nil:
		body, keys = m.add.view(m.w-4), m.add.keys()
	case m.ask != nil:
		body, keys = uikit.Wrap(m.ask.text, m.w-4), "y yes · any other key: no"
	case m.help:
		body, keys = helpText+"\n\ntuimgmt-fleet "+m.d.Version, "any key: back"
	default:
		body, keys = m.list(m.w-4, m.h-5), "enter open · / find · a add · r refresh · ? help · q quit"
	}
	title := uikit.Header.Render("tuimgmt fleet")
	right := uikit.Dim.Render(m.summary())
	title += strings.Repeat(" ", max(1, m.w-4-ansi.StringWidth(title)-ansi.StringWidth(right))) + right
	rule := uikit.Dim.Render(strings.Repeat("─", max(0, m.w-2)))
	return uikit.Fit(" "+title+"\n "+rule+"\n"+indent(uikit.Fit(body, m.w-4, max(1, m.h-4)))+"\n "+rule+"\n  "+uikit.Dim.Render(keys), m.w, m.h)
}

func indent(s string) string { return "  " + strings.ReplaceAll(s, "\n", "\n  ") }

func (m *Model) summary() string {
	bad := 0
	for _, s := range m.servers {
		if lv, _ := level(m.results[s.SSH]); lv > 0 {
			bad++
		}
	}
	t := fmt.Sprintf("%d servers", len(m.servers))
	if len(m.servers) == 1 {
		t = "1 server"
	}
	switch {
	case bad == 1:
		t += " · 1 needs attention"
	case bad > 1:
		t += fmt.Sprintf(" · %d need attention", bad)
	}
	if len(m.asking) > 0 {
		t += " · asking…"
	}
	return t
}

// level: 0 fine, 1 needs attention, 2 can't be reached.
func level(r fleet.Result) (int, string) {
	switch {
	case r.State == fleet.Pending:
		return 0, uikit.Dim.Render("…")
	case r.State == fleet.Unreachable || r.State == fleet.KeyChanged:
		return 2, uikit.Err.Render("○")
	case r.State != fleet.OK || len(r.Status.Problems) > 0 || !r.Status.Setup:
		return 1, uikit.Warn.Render("▲")
	}
	return 0, uikit.OK.Render("●")
}

type col struct {
	title string
	w     int
	cell  func(*status.Status) string
}

func percent(n int) string {
	t := fmt.Sprintf("%d%%", n)
	switch {
	case n >= 90:
		return uikit.Err.Render(t)
	case n >= 75:
		return uikit.Warn.Render(t)
	}
	return t
}

func columns(width int) []col {
	os := col{"OS", 14, func(s *status.Status) string {
		// "Debian GNU/Linux 13 (trixie)", "Ubuntu 24.04.3 LTS"
		o, _, _ := strings.Cut(strings.Replace(s.OS, " GNU/Linux", "", 1), " (")
		return strings.TrimSuffix(o, " LTS")
	}}
	cs := []col{
		{"LOAD", 6, func(s *status.Status) string {
			t := fmt.Sprintf("%.2f", s.Load[0])
			if s.CPUs > 0 && s.Load[0] > float64(s.CPUs) {
				return uikit.Warn.Render(t)
			}
			return t
		}},
		{"MEM", 5, func(s *status.Status) string { return percent(status.Percent(s.MemTotal, s.MemAvailable)) }},
		{"DISK", 5, func(s *status.Status) string { return percent(status.Percent(s.DiskTotal, s.DiskAvail)) }},
		{"SITES", 5, func(s *status.Status) string { return fmt.Sprint(len(s.Sites)) }},
		{"APPS", 6, func(s *status.Status) string {
			t := fmt.Sprintf("%d/%d", s.Running(), len(s.Apps))
			if s.Running() < len(s.Apps) {
				return uikit.Warn.Render(t)
			}
			return t
		}},
		{"CERTS", 6, func(s *status.Status) string {
			n, ok := s.NextExpiry()
			if !ok {
				return uikit.Dim.Render("–")
			}
			t := fmt.Sprintf("%dd", n)
			if n < 10 {
				return uikit.Err.Render(t)
			}
			return t
		}},
		{"UPDATES", 11, func(s *status.Status) string {
			t := "?"
			if s.Updates != nil {
				t = fmt.Sprint(*s.Updates)
			}
			if s.RebootRequired {
				return uikit.Warn.Render(t + ", reboot")
			}
			return t
		}},
	}
	if width >= 89 {
		cs = append([]col{os}, cs...)
	}
	return cs
}

func pad(s string, w int) string {
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

func (m *Model) list(width, height int) string {
	if len(m.servers) == 0 {
		return uikit.Wrap("No servers yet. Press a to add one: an alias from your ~/.ssh/config, or user@host.\n\nThe list is in "+m.d.Path+".", width)
	}
	ss, sites := m.shown()
	cs := columns(width)
	nameW := width - 3
	for _, c := range cs {
		nameW -= c.w + 1
	}
	nameW = max(8, min(nameW, 24))

	head := "  " + pad("SERVER", nameW)
	for _, c := range cs {
		head += " " + pad(c.title, c.w)
	}
	grouped := slices.ContainsFunc(ss, func(s fleet.Server) bool { return s.Group != "" })
	var lines []string
	at := 0
	for i, s := range ss {
		if grouped && (i == 0 || ss[i-1].Group != s.Group) {
			g := s.Group
			if g == "" {
				g = "other"
			}
			lines = append(lines, uikit.Section.Render(g))
		}
		r := m.results[s.SSH]
		_, dot := level(r)
		row := dot + " " + pad(s.Name, nameW)
		switch {
		case r.State == fleet.OK:
			for _, c := range cs {
				row += " " + pad(c.cell(r.Status), c.w)
			}
		case r.State == fleet.Pending:
			row += " " + uikit.Dim.Render("asking…")
		default:
			row += " " + uikit.Err.Render(r.Text())
		}
		if i == m.cursor {
			at = len(lines)
			row = uikit.MenuActive.UnsetPadding().Render(pad(ansi.Strip(row), width))
		}
		lines = append(lines, row)
	}

	detail := strings.TrimRight(m.detail(sites, width), "\n")
	extra := ""
	switch {
	case m.typing:
		extra = m.filter.View()
	case m.filter.Value() != "":
		extra = uikit.Warn.Render(fmt.Sprintf("find “%s”: %d of %d", m.filter.Value(), len(ss), len(m.servers))) + uikit.Dim.Render(" · esc clear")
	}
	if m.msg != "" {
		st := uikit.OK
		if m.msgErr {
			st = uikit.Err
		}
		extra = strings.TrimLeft(extra+"\n"+st.Render(uikit.Wrap(m.msg, width)), "\n")
	}
	if extra != "" {
		detail = extra + "\n" + detail
	}
	// the list gets the lines it needs, but leaves half to the details
	dl := strings.Count(detail, "\n") + 1
	room := max(1, height-2-min(dl, height/2))
	switch {
	case at < m.offset:
		m.offset = at
	case at >= m.offset+room:
		m.offset = at - room + 1
	}
	m.offset = max(0, min(m.offset, len(lines)-room))
	if at == 1 && room > 1 { // show the first group's heading too
		m.offset = 0
	}
	end := min(len(lines), m.offset+room)
	return uikit.Dim.Render(head) + "\n" + strings.Join(lines[m.offset:end], "\n") + "\n\n" + detail
}

// detail is what there is to say about the selected server.
func (m *Model) detail(sites [][]string, width int) string {
	s, ok := m.selected()
	if !ok {
		return uikit.Dim.Render("nothing found")
	}
	r := m.results[s.SSH]
	var b strings.Builder
	line := func(style func(...string) string, t string) { b.WriteString(style(uikit.Wrap(t, width)) + "\n") }
	b.WriteString(uikit.Bold.Render(s.Name))
	if s.Name != s.SSH {
		b.WriteString(uikit.Dim.Render(" (ssh " + s.SSH + ")"))
	}
	b.WriteString("\n")
	if hits := sites[m.cursor]; len(hits) > 0 {
		line(uikit.OK.Render, "sites: "+strings.Join(hits, ", "))
	}
	if r.State != fleet.OK {
		if t := r.Text(); t != "" {
			line(uikit.Err.Render, t)
		}
		if h := r.Hint(); h != "" {
			b.WriteString(uikit.Wrap(h, width) + "\n")
		}
		if l, ok := m.last[s.SSH]; ok {
			line(uikit.Dim.Render, "last answer at "+l.At.Format("15:04:05"))
		}
		return b.String()
	}
	st := r.Status
	line(uikit.Dim.Render, fmt.Sprintf("%s · %s · up %s · %d CPUs · tuimgmt %s · asked at %s", st.Host, st.OS,
		uikit.HumanDuration(time.Duration(st.UptimeSeconds)*time.Second), st.CPUs, st.Version, r.At.Format("15:04:05")))
	if !st.Setup {
		line(uikit.Warn.Render, "⚠ not set up yet: enter opens the setup")
	}
	for _, p := range st.Problems {
		line(uikit.Warn.Render, "⚠ "+p.Text)
	}
	if st.Setup && len(st.Problems) == 0 {
		line(uikit.OK.Render, "no problems")
	}
	return b.String()
}

const helpText = `enter   open tuimgmt on the server; quitting it brings you back here
s       a shell on the server
/       find a server by name, group or one of its sites
a       add a server
d       take a server off the list (nothing changes on it)
i       install tuimgmt on a server that doesn't have it
p       allow asking for the status without sudo's password
r       read the list again and ask all servers now

●  fine    ▲  needs attention    ○  can't be reached

CERTS is the days left of the certificate that expires first. The
servers are asked every 2 minutes while this is open. Alerts work
without it: each server sends its own (tuimgmt alerts).`
