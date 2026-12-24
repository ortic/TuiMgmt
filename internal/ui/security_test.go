package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sys"
)

func TestFirewallScreen(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("ufw status numbered", sys.Result{Stdout: "Status: active\n\n     To                         Action      From\n" +
		"[ 1] 22/tcp                     ALLOW IN    Anywhere                   # SSH\n" +
		"[ 2] 8080/tcp                   ALLOW IN    10.0.0.0/8\n"})
	f.On("ufw status verbose", sys.Result{Stdout: "Default: deny (incoming), allow (outgoing), deny (routed)\n"})
	f.On("ss -Hltnp", sys.Result{Stdout: "LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:((\"sshd\",pid=1,fd=3))\nLISTEN 0 80 127.0.0.1:3306 0.0.0.0:*\n"})
	var s Screen = newFirewallScreen(Deps{Runner: f, Paths: sys.PathsUnder(t.TempDir())})
	s = runCmds(t, s, s.Init())
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	for _, want := range []string{"● active", "deny (incoming)", "22/tcp", "10.0.0.0/8", "22 sshd open", "3306", "local"} {
		if !strings.Contains(v, want) {
			t.Fatalf("lacks %q:\n%s", want, v)
		}
	}
	// Deleting the SSH rule is refused.
	s, _ = s.Update(press("d"))
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	if v := s.View(90, 20); !strings.Contains(v, "lock yourself out") {
		t.Fatalf("delete SSH rule:\n%s", v)
	}
	// Add a rule; a bad port is caught in the form.
	s, _ = s.Update(press("n"))
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s = typeText(t, s, "abc")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(90, 20), "port: a number") {
		t.Fatalf("bad port:\n%s", s.View(90, 20))
	}
	s, _ = s.Update(press("esc"))
	s, _ = s.Update(press("e"))
	if !strings.Contains(s.View(90, 20), "Turn the firewall off") {
		t.Fatal("e should offer to turn it off")
	}
}

func TestFail2banScreen(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "192.0.2.7 5000 10.0.0.1 22")
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("fail2ban-client status", sys.Result{Stdout: "Status\n|- Number of jail:\t1\n`- Jail list:\tsshd\n"})
	f.On("fail2ban-client status sshd", sys.Result{Stdout: "|- Currently failed:\t1\n|- Total failed:\t9\n|- Currently banned:\t2\n|- Total banned:\t3\n`- Banned IP list:\t192.0.2.7 198.51.100.4\n"})
	var m tea.Model = New(Deps{Runner: f, Files: sys.NewRealFiles(t.TempDir(), ""), Paths: sys.PathsUnder(t.TempDir())})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 26})
	sc := m.(Model).screens[7]
	sc = runCmds(t, sc, sc.Init())
	m.(Model).screens[7] = sc
	m, _ = m.Update(press("8"))
	v := m.View()
	checkSize(t, v, 100, 26)
	for _, want := range []string{"Your address 192.0.2.7 is banned in sshd", "sshd", "failed SSH logins", "Bans for 1h after 5"} {
		if !strings.Contains(v, want) {
			t.Fatalf("lacks %q:\n%s", want, v)
		}
	}
	m, _ = m.Update(press("enter"))
	if v := m.View(); !strings.Contains(v, "Jail sshd") || !strings.Contains(v, "198.51.100.4") {
		t.Fatalf("jail view:\n%s", v)
	}
	m, _ = m.Update(press("down"))
	_, cmd := m.Update(press("u"))
	runCmds(t, m.(Model).screens[7], cmd)
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "fail2ban-client set sshd unbanip 198.51.100.4") {
		t.Fatal("unban not run")
	}
	// esc closes the jail view, it doesn't go to the menu.
	m, _ = m.Update(press("esc"))
	if !m.(Model).focusMain || m.(Model).screens[7].(*fail2banScreen).inJail {
		t.Fatal("esc should close the jail view only")
	}
	m, _ = m.Update(press("s"))
	if v := m.View(); !strings.Contains(v, "Never ban") || !strings.Contains(v, "recidive") {
		t.Fatalf("settings:\n%s", v)
	}
}

func TestProbesJailNote(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("fail2ban-client status", sys.Result{Stdout: "`- Jail list:\ttuimgmt-probes\n"})
	f.On("fail2ban-client status tuimgmt-probes", sys.Result{Stdout: "|- Currently banned:\t30\n`- Banned IP list:\t" + strings.Repeat("198.51.100.4 ", 30) + "\n"})
	var m tea.Model = New(Deps{Runner: f, Files: sys.NewRealFiles(t.TempDir(), ""), Paths: sys.PathsUnder(t.TempDir())})
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	sc := m.(Model).screens[7]
	m.(Model).screens[7] = runCmds(t, sc, sc.Init())
	m, _ = m.Update(press("8"))
	checkSize(t, m.View(), 80, 24)
	m, _ = m.Update(press("enter"))
	v := m.View()
	checkSize(t, v, 80, 24)
	if !strings.Contains(v, "CDN") || !strings.Contains(v, "BANNED IP") || !strings.Contains(v, "198.51.100.4") {
		t.Fatalf("jail view:\n%s", v)
	}
}
