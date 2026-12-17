package ui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/sys"
)

func press(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case " ":
		return tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
}

// drain runs cmd and the commands it leads to, feeding the messages to m,
// until the installer's event channel is closed.
func drain(t *testing.T, m tea.Model, cmd tea.Cmd) tea.Model {
	t.Helper()
	for i := 0; cmd != nil && i < 10000; i++ {
		msg := cmd()
		if _, ok := msg.(wizClosedMsg); ok {
			return m
		}
		m, cmd = m.Update(msg)
	}
	t.Fatal("installer didn't finish")
	return m
}

func TestWizardFlow(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("systemctl is-active nginx supervisor fail2ban", sys.Result{Stdout: "active\nactive\nactive\n"})
	paths := sys.PathsUnder(filepath.Join(root, "tuimgmt"))
	var m tea.Model = New(Deps{
		Runner: f, Files: sys.NewRealFiles(root, filepath.Join(root, "backups")), Paths: paths,
		OS:      sys.OSRelease{ID: "debian", VersionID: "13", VersionCodename: "trixie", PrettyName: "Debian 13"},
		Version: "test", Wizard: true,
	})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	view := func() string {
		v := m.View()
		checkSize(t, v, 80, 24)
		return v
	}

	// Pre-checks: a failure blocks.
	m.(Model).wizard.env.SSHPorts = []int{22, 2222}
	m, _ = m.Update(wizChecksMsg{{Name: "Running as root"}, {Name: "Ports 80 and 443 free", Level: bootstrap.Fail, Detail: "apache2"}})
	m, _ = m.Update(press("enter"))
	if v := view(); !strings.Contains(v, "apache2") || !strings.Contains(v, "check again") {
		t.Fatalf("blocked checks:\n%s", v)
	}
	m, _ = m.Update(wizChecksMsg{{Name: "Running as root"}})
	m, _ = m.Update(press("enter"))

	// Options: MariaDB on, the rest of the databases and PHP off by
	// default; q in the email field is text, not quit.
	v := view()
	if !strings.Contains(v, "[x] MariaDB") || !strings.Contains(v, "[ ] PostgreSQL") || !strings.Contains(v, "[ ] Redis") {
		t.Fatalf("databases:\n%s", v)
	}
	m, _ = m.Update(press(" "))
	if v := view(); !strings.Contains(v, "[ ] MariaDB") || !strings.Contains(v, "No database") {
		t.Fatalf("space should turn MariaDB off:\n%s", v)
	}
	m, _ = m.Update(press("down"))
	m, _ = m.Update(press(" "))
	if !strings.Contains(view(), "[x] PostgreSQL") {
		t.Fatal("space should turn PostgreSQL on")
	}
	m, _ = m.Update(press("down"))
	m, _ = m.Update(press("down"))
	if !strings.Contains(v, "[ ] PHP") || !strings.Contains(v, "[x] Firewall") || !strings.Contains(v, "SSH (22, 2222)") {
		t.Fatalf("options:\n%s", v)
	}
	m, _ = m.Update(press(" "))
	if !strings.Contains(view(), "[x] PHP") {
		t.Fatal("space should turn PHP on")
	}
	m, _ = m.Update(press(" "))
	if v := view(); !strings.Contains(v, "[x] PHP") || !strings.Contains(v, "every version from 8.3") {
		t.Fatalf("second space should choose all versions:\n%s", v)
	}
	m, _ = m.Update(press(" "))
	if !strings.Contains(view(), "[ ] PHP") {
		t.Fatal("third space should turn PHP off")
	}
	for range 3 {
		m, _ = m.Update(press("down"))
	}
	for _, r := range "q@x.ch" {
		var cmd tea.Cmd
		m, cmd = m.Update(press(string(r)))
		if cmd != nil {
			if _, quit := cmd().(tea.QuitMsg); quit {
				t.Fatal("q in the email field must not quit")
			}
		}
	}
	m, _ = m.Update(press("down"))
	m, cmd := m.Update(press("enter"))
	if m.(Model).wizard.page != pgRunning {
		t.Fatal("enter on Install should start")
	}
	// ctrl+c while installing only warns.
	m2, c := m.Update(press("ctrl+c"))
	if c != nil || !strings.Contains(m2.View(), "ctrl+c again") {
		t.Fatal("first ctrl+c should warn")
	}

	m = drain(t, m2, cmd)
	v = view()
	if m.(Model).wizard.page != pgDone || !strings.Contains(v, "The server is set up") {
		t.Fatalf("done page:\n%s", v)
	}
	s, err := bootstrap.LoadState(sys.NewRealFiles(root, ""), paths.StateFile)
	if err != nil || s.Email != "q@x.ch" || s.PHPVersion != "" || !s.Firewall || !s.NoMariaDB {
		t.Fatalf("state %+v %v", s, err)
	}

	// enter: on to the dashboard.
	m, cmd = m.Update(press("enter"))
	m, _ = m.Update(cmd())
	if m.(Model).wizard != nil || !m.(Model).deps.Bootstrapped || strings.Contains(m.View(), "NOT SET UP") {
		t.Fatal("after the wizard the menu should show and the badge go away")
	}
}

func TestWizardFailureAndRetry(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("nginx -t", sys.Result{ExitCode: 1, Stderr: "duplicate directive"})
	var m tea.Model = New(Deps{
		Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root),
		OS: sys.OSRelease{ID: "debian", VersionID: "12"}, Wizard: true,
	})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m, _ = m.Update(wizChecksMsg{})
	m, _ = m.Update(press("enter"))
	m, _ = m.Update(press("up")) // wraps around to Install
	m, cmd := m.Update(press("enter"))
	m = drain(t, m, cmd)
	v := m.View()
	checkSize(t, v, 100, 30)
	if m.(Model).wizard.page != pgFailed || !strings.Contains(v, "duplicate directive") || !strings.Contains(v, "✗ Configure nginx") {
		t.Fatalf("failed page:\n%s", v)
	}
	m, cmd = m.Update(press("r"))
	if m.(Model).wizard.page != pgRunning {
		t.Fatal("r should run it again")
	}
	m = drain(t, m, cmd)
	if _, c := m.Update(press("q")); c == nil {
		t.Fatal("q should quit after a failure")
	}
}
