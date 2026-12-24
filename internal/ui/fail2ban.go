package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/fail2ban"
	"tuimgmt/internal/sys"
)

type f2bLoadedMsg struct {
	jails []fail2ban.Jail
	cfg   fail2ban.Config
	err   error
}

var (
	kOpen     = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "banned IPs"))
	kBan      = key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "ban"))
	kUnban    = key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "unban"))
	kSettings = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "settings"))
)

type fail2banScreen struct {
	deps           Deps
	jails          []fail2ban.Jail
	cfg            fail2ban.Config
	loadErr        error
	loaded         bool
	cursor, offset int

	inJail             bool
	ipCursor, ipOffset int

	mode     screenMode
	form     *form
	formKind string // ban, unban, settings
	busy     string
	msg      string
	msgErr   bool
	logs     []string
}

func newFail2banScreen(deps Deps) *fail2banScreen { return &fail2banScreen{deps: deps} }

func (s *fail2banScreen) Title() string       { return "Fail2ban" }
func (s *fail2banScreen) Init() tea.Cmd       { return s.load() }
func (s *fail2banScreen) CapturesInput() bool { return s.mode == modeForm }
func (s *fail2banScreen) InSubView() bool     { return s.inJail && s.mode == modeList }

func (s *fail2banScreen) Keys() []key.Binding {
	switch {
	case s.mode == modeForm:
		return formKeys
	case s.mode == modeBusy:
		return nil
	case s.inJail:
		return []key.Binding{kMove, kUnban, kBan, kRefresh, kBack}
	}
	return []key.Binding{kMove, kOpen, kBan, kUnban, kSettings, kRefresh}
}

func (s *fail2banScreen) manager(log func(string)) *fail2ban.Manager {
	return &fail2ban.Manager{R: s.deps.Runner, F: s.deps.Files, Log: log}
}

func (s *fail2banScreen) load() tea.Cmd {
	m := s.manager(nil)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		jails, err := m.Jails(ctx)
		return f2bLoadedMsg{jails: jails, cfg: m.Config(ctx), err: err}
	}
}

func (s *fail2banScreen) start(title string, fn func(context.Context, *fail2ban.Manager) error) tea.Cmd {
	s.mode, s.busy, s.msg = modeBusy, title, ""
	return runTask(s.deps, "fail2ban", title, func(ctx context.Context, log func(string)) error {
		return fn(ctx, s.manager(log))
	})
}

func (s *fail2banScreen) jail() (fail2ban.Jail, bool) {
	if s.cursor < 0 || s.cursor >= len(s.jails) {
		return fail2ban.Jail{}, false
	}
	return s.jails[s.cursor], true
}

func (s *fail2banScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case f2bLoadedMsg:
		s.jails, s.cfg, s.loadErr, s.loaded = msg.jails, msg.cfg, msg.err, true
		s.cursor = max(0, min(s.cursor, len(s.jails)-1))
		if j, ok := s.jail(); ok {
			s.ipCursor = max(0, min(s.ipCursor, len(j.Banned)-1))
		}
	case dataChangedMsg:
		return s, s.load()
	case opMsg:
		if msg.owner != "fail2ban" {
			return s, nil
		}
		s.mode, s.logs = modeList, msg.logs
		s.msg, s.msgErr = opResult(msg)
		return s, func() tea.Msg { return dataChangedMsg{} }
	case tea.KeyMsg:
		return s, s.key(msg)
	}
	return s, nil
}

func (s *fail2banScreen) key(msg tea.KeyMsg) tea.Cmd {
	switch s.mode {
	case modeForm:
		act, cmd := s.form.Update(msg)
		switch act {
		case formCancel:
			s.mode = modeList
		case formSubmit:
			return s.submit()
		}
		return cmd
	case modeBusy:
		return nil
	}
	k := msg.String()
	if s.inJail {
		j, _ := s.jail()
		switch k {
		case "esc", "left":
			s.inJail = false
		case "up", "k":
			s.ipCursor = max(0, s.ipCursor-1)
		case "down", "j":
			s.ipCursor = max(0, min(len(j.Banned)-1, s.ipCursor+1))
		case "u":
			if s.ipCursor < len(j.Banned) {
				ip := j.Banned[s.ipCursor]
				return s.start("unban "+ip+" in "+j.Name, func(ctx context.Context, m *fail2ban.Manager) error { return m.Unban(ctx, ip, j.Name) })
			}
		case "b":
			s.openBan(j.Name)
		case "r":
			return s.load()
		}
		return nil
	}
	switch k {
	case "up", "k":
		s.cursor = max(0, s.cursor-1)
	case "down", "j":
		s.cursor = max(0, min(len(s.jails)-1, s.cursor+1))
	case "enter":
		if _, ok := s.jail(); ok {
			s.inJail, s.ipCursor, s.ipOffset = true, 0, 0
		}
	case "r":
		return s.load()
	case "b":
		j, _ := s.jail()
		s.openBan(j.Name)
	case "u":
		f := newForm("Unban an IP", "Unban")
		f.intro = "Lifts the ban in every jail."
		ip := ""
		if c := sys.SSHClientIP(); c != "" && s.bannedJail(c) != "" {
			ip = c
		}
		f.text("ip", "IP address", ip, "")
		s.form, s.formKind, s.mode = f, "unban", modeForm
	case "s":
		s.openSettings()
	}
	return nil
}

func (s *fail2banScreen) openBan(jail string) {
	if len(s.jails) == 0 {
		s.msg, s.msgErr, s.logs = "no jail is running", true, nil
		return
	}
	names := make([]string, len(s.jails))
	sel := 0
	for i, j := range s.jails {
		names[i] = j.Name
		if j.Name == jail {
			sel = i
		}
	}
	f := newForm("Ban an IP", "Ban")
	f.intro = "The IP is blocked for the ban time of the jail (" + s.cfg.BanTime + " by default)."
	f.choice("jail", "Jail", names, sel, "")
	f.text("ip", "IP address", "", "")
	s.form, s.formKind, s.mode = f, "ban", modeForm
}

func (s *fail2banScreen) openSettings() {
	c := s.cfg
	f := newForm("Fail2ban settings", "Save")
	f.intro = "An IP that fails max retries times within the find time is banned for the ban time. Times like 600, 10m, 1h, 1d, 1w."
	f.text("bantime", "Ban time", c.BanTime, "-1 bans for ever")
	f.text("findtime", "Find time", c.FindTime, "")
	f.text("maxretry", "Max retries", strconv.Itoa(c.MaxRetry), "")
	hint := "IPs and ranges that are never banned, separated by spaces"
	if ip := sys.SSHClientIP(); ip != "" {
		hint += "; yours is " + ip
	}
	f.text("ignore", "Never ban", strings.Join(c.IgnoreIP, " "), hint)
	for _, j := range fail2ban.KnownJails {
		f.check("jail:"+j, j, c.Enabled[j], fail2ban.JailInfo[j])
	}
	s.form, s.formKind, s.mode = f, "settings", modeForm
}

func (s *fail2banScreen) submit() tea.Cmd {
	f := s.form
	switch s.formKind {
	case "ban":
		jail, ip := f.val("jail"), f.val("ip")
		return s.start("ban "+ip+" in "+jail, func(ctx context.Context, m *fail2ban.Manager) error { return m.Ban(ctx, jail, ip) })
	case "unban":
		ip := f.val("ip")
		return s.start("unban "+ip, func(ctx context.Context, m *fail2ban.Manager) error { return m.Unban(ctx, ip, "") })
	case "settings":
		n, err := strconv.Atoi(f.val("maxretry"))
		if err != nil {
			f.err = "max retries must be a number"
			return nil
		}
		c := fail2ban.Config{BanTime: f.val("bantime"), FindTime: f.val("findtime"), MaxRetry: n,
			IgnoreIP: strings.Fields(f.val("ignore")), Enabled: map[string]bool{}, SSHPorts: s.cfg.SSHPorts}
		for _, j := range fail2ban.KnownJails {
			c.Enabled[j] = f.on("jail:" + j)
		}
		if err := c.Validate(); err != nil {
			f.err = err.Error()
			return nil
		}
		return s.start("fail2ban settings", func(ctx context.Context, m *fail2ban.Manager) error { return m.Apply(ctx, c) })
	}
	return nil
}

// bannedJail is the first jail that bans ip, or "".
func (s *fail2banScreen) bannedJail(ip string) string {
	for _, j := range s.jails {
		for _, b := range j.Banned {
			if b == ip {
				return j.Name
			}
		}
	}
	return ""
}

func (s *fail2banScreen) View(width, height int) string {
	switch s.mode {
	case modeForm:
		return s.form.View(width)
	case modeBusy:
		return styleSection.Render("Fail2ban") + "\n\n" + styleWarn.Render(s.busy+" …")
	}
	var b strings.Builder
	if !s.loaded {
		return styleSection.Render("Fail2ban") + "\n" + styleDim.Render("Loading…")
	}
	result := resultView(s.msg, s.msgErr, s.logs, width)
	if s.inJail {
		j, _ := s.jail()
		b.WriteString(styleSection.Render("Jail "+j.Name) + styleDim.Render(fmt.Sprintf(" · %d banned now, %d in total", j.CurBanned, j.TotalBanned)) + "\n")
		note := ""
		if n := fail2ban.JailNotes[j.Name]; n != "" {
			note = styleDim.Render(wrap(n, width)) + "\n"
			b.WriteString(note)
		}
		if len(j.Banned) == 0 {
			b.WriteString("\nNo banned IPs.\n" + result)
			return b.String()
		}
		rows := make([][]string, len(j.Banned))
		for i, ip := range j.Banned {
			rows[i] = []string{ip}
		}
		tableH := max(3, height-2-countLines(note)-countLines(result))
		b.WriteString(table([]column{{"BANNED IP", 0}}, rows, s.ipCursor, &s.ipOffset, width, min(tableH, len(rows)+1)))
		b.WriteString("\n" + result)
		return b.String()
	}
	b.WriteString(styleSection.Render("Fail2ban") + "\n")
	if s.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("fail2ban-client: "+firstLine(s.loadErr.Error()), width)) + "\n")
	}
	if ip := sys.SSHClientIP(); ip != "" {
		if j := s.bannedJail(ip); j != "" {
			b.WriteString(styleErr.Render(wrap("Your address "+ip+" is banned in "+j+"! Press u to unban it.", width)) + "\n")
		} else if !s.cfg.Ignored(ip) {
			b.WriteString(styleWarn.Render(wrap("Your address "+ip+" isn't in the never-ban list (s to add it).", width)) + "\n")
		}
	}
	c := s.cfg
	b.WriteString(styleDim.Render(wrap(fmt.Sprintf("Bans for %s after %d failures within %s · never banned: %s",
		c.BanTime, c.MaxRetry, c.FindTime, strings.Join(c.IgnoreIP, " ")), width)) + "\n")
	if len(s.jails) == 0 {
		b.WriteString("\nNo jail is running.\n" + result)
		return b.String()
	}
	rows := make([][]string, len(s.jails))
	for i, j := range s.jails {
		banned := strconv.Itoa(j.CurBanned)
		if j.CurBanned > 0 {
			banned = styleWarn.Render(banned)
		}
		rows[i] = []string{j.Name, banned, strconv.Itoa(j.TotalBanned), strconv.Itoa(j.CurFailed), fail2ban.JailInfo[j.Name]}
	}
	tableH := max(3, height-3-countLines(result))
	b.WriteString(table([]column{{"JAIL", 16}, {"BANNED", 6}, {"TOTAL", 6}, {"FAILS", 6}, {"", 0}}, rows, s.cursor, &s.offset, width, min(tableH, len(rows)+1)))
	b.WriteString("\n" + result)
	return b.String()
}
