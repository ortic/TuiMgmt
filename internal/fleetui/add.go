package fleetui

import (
	"context"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/fleet"
	"tuimgmt/internal/uikit"
)

// addForm registers a server: what to connect to, then a first try.
type addForm struct {
	in     [3]textinput.Model // host, name, group
	at     int
	hosts  []string // not in the list yet
	pick   int      // -1: none
	busy   bool
	err    string
	server fleet.Server
	res    *fleet.Result // the try failed: save anyway?
}

type addedMsg struct {
	server fleet.Server
	res    fleet.Result
}

func newAddForm(hosts []string, have []fleet.Server) *addForm {
	f := &addForm{pick: -1}
	for i := range f.in {
		f.in[i] = textinput.New()
		f.in[i].Prompt = ""
		f.in[i].CharLimit = 200
		f.in[i].Width = 40
	}
	f.in[0].Focus()
	for _, h := range hosts {
		if !slices.ContainsFunc(have, func(s fleet.Server) bool { return s.SSH == h }) {
			f.hosts = append(f.hosts, h)
		}
	}
	return f
}

const maxHosts = 8

func (f *addForm) matches() []string {
	q := strings.ToLower(f.in[0].Value())
	var out []string
	for _, h := range f.hosts {
		if strings.Contains(strings.ToLower(h), q) && len(out) < maxHosts {
			out = append(out, h)
		}
	}
	return out
}

func (f *addForm) focus(i int) {
	f.in[f.at].Blur()
	f.at = (i + len(f.in)) % len(f.in)
	f.in[f.at].Focus()
	f.pick = -1
}

func (m *Model) addKey(msg tea.KeyMsg) tea.Cmd {
	f, k := m.add, msg.String()
	if f.busy {
		if k == "esc" {
			m.add = nil // its answer is ignored
		}
		return nil
	}
	if f.res != nil {
		switch k {
		case "enter":
			return m.save(f.server, *f.res)
		case "esc":
			f.res = nil
		}
		return nil
	}
	ms := f.matches()
	switch k {
	case "esc":
		m.add = nil
		return nil
	case "tab":
		f.focus(f.at + 1)
		return nil
	case "shift+tab":
		f.focus(f.at - 1)
		return nil
	case "up", "down":
		d := map[string]int{"up": -1, "down": 1}[k]
		if f.at > 0 {
			f.focus(f.at + d)
		} else if len(ms) > 0 {
			f.pick = max(-1, min(f.pick+d, len(ms)-1))
		} else if d > 0 {
			f.focus(1)
		}
		return nil
	case "enter":
		if f.at == 0 && f.pick >= 0 {
			f.in[0].SetValue(ms[f.pick])
			f.focus(1)
			return nil
		}
		val := func(i int) string { return strings.TrimSpace(f.in[i].Value()) }
		s := fleet.Server{SSH: val(0), Name: val(1), Group: val(2)}
		if s.Name == "" {
			s.Name = s.SSH
		}
		f.err = ""
		if err := s.Validate(); err != nil {
			f.err = err.Error()
		} else if slices.ContainsFunc(m.servers, func(o fleet.Server) bool { return o.Name == s.Name }) {
			f.err = "there is already a server called " + s.Name
		}
		if f.err != "" {
			return nil
		}
		f.server, f.busy = s, true
		check := m.d.Check
		return func() tea.Msg { return addedMsg{s, check(context.Background(), s.SSH)} }
	}
	var cmd tea.Cmd
	f.in[f.at], cmd = f.in[f.at].Update(msg)
	f.pick, f.err = -1, ""
	return cmd
}

// added gets the first try: a server that answers is saved right away.
func (m *Model) added(msg addedMsg) tea.Cmd {
	if m.add == nil || !m.add.busy || m.add.server != msg.server {
		return nil
	}
	m.add.busy = false
	if msg.res.State == fleet.OK {
		return m.save(msg.server, msg.res)
	}
	m.add.res = &msg.res
	return nil
}

func (m *Model) save(s fleet.Server, r fleet.Result) tea.Cmd {
	err := fleet.Add(m.d.Path, s)
	if err == nil {
		err = m.load()
	}
	if err != nil {
		m.add.err, m.add.res = err.Error(), nil
		return nil
	}
	m.add = nil
	m.results[s.SSH] = r
	if r.State == fleet.OK {
		m.last[s.SSH] = r
	}
	m.filter.SetValue("")
	m.cursor = slices.Index(m.servers, s)
	m.say(nil, s.Name+" added")
	return nil
}

func (f *addForm) keys() string {
	switch {
	case f.busy:
		return "esc cancel"
	case f.res != nil:
		return "enter save anyway · esc back"
	}
	return "↑↓ choose · tab next field · enter check and save · esc cancel"
}

func (f *addForm) view(width int) string {
	var b strings.Builder
	b.WriteString(uikit.Section.Render("Add a server") + "\n\n")
	for i, l := range []string{"SSH host", "Name", "Group"} {
		mark, l := "  ", pad(l, 10)
		if i == f.at {
			mark, l = uikit.Header.Render("› "), uikit.Bold.Render(l)
		}
		b.WriteString(mark + l + f.in[i].View() + "\n")
	}
	b.WriteString("\n")
	switch {
	case f.busy:
		b.WriteString(uikit.Warn.Render("connecting to "+f.server.SSH+" …") + "\n")
	case f.res != nil:
		r := f.res
		if r.State == fleet.NoTuimgmt || r.State == fleet.NoSudo || r.State == fleet.Outdated || r.State == fleet.TooNew {
			b.WriteString(uikit.OK.Render("✓ SSH login works") + "\n")
		}
		b.WriteString(uikit.Err.Render(uikit.Wrap("✗ "+r.Text(), width)) + "\n")
		if h := r.Hint(); h != "" {
			b.WriteString("\n" + uikit.Wrap("Once it is saved: "+h, width) + "\n")
		}
	case f.err != "":
		b.WriteString(uikit.Err.Render(uikit.Wrap(f.err, width)) + "\n")
	case f.at == 0:
		b.WriteString(uikit.Dim.Render("an alias from ~/.ssh/config, or user@host") + "\n")
		for i, h := range f.matches() {
			if i == f.pick {
				b.WriteString("  " + uikit.MenuActive.Render(h) + "\n")
			} else {
				b.WriteString("  " + uikit.MenuItem.Render(h) + "\n")
			}
		}
	case f.at == 1:
		b.WriteString(uikit.Dim.Render("how it is called in the list; empty: like the SSH host") + "\n")
	default:
		b.WriteString(uikit.Dim.Render("optional heading in the list, e.g. production") + "\n")
	}
	return b.String()
}
