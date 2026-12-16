package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"tuimgmt/internal/sys"
)

func testModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := New(Deps{
		Runner:  &sys.FakeRunner{},
		Files:   sys.NewRealFiles(t.TempDir(), ""),
		OS:      sys.OSRelease{ID: "debian", VersionID: "13", PrettyName: "Debian GNU/Linux 13 (trixie)"},
		Version: "test",
		DryRun:  true,
	})
	tm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	data := dashData{
		host: sys.HostInfo{Hostname: "web1", Kernel: "6.12.0", CPUs: 4, Uptime: 50 * time.Hour,
			MemTotal: 4 << 30, MemAvailable: 1 << 30, DiskTotal: 40 << 30, DiskAvail: 30 << 30},
		services: []sys.ServiceState{
			{Unit: "nginx.service", Label: "nginx", Installed: true, Active: "active", Sub: "running"},
			{Unit: "mariadb.service", Label: "MariaDB"},
		},
		firewall: "active",
		at:       time.Now(),
	}
	tm, _ = tm.Update(dashDataMsg{gen: 0, data: data})
	tm, _ = tm.Update(dashUpdatesMsg{n: 3})
	return tm.(Model)
}

func checkSize(t *testing.T, view string, w, h int) {
	t.Helper()
	lines := strings.Split(view, "\n")
	if len(lines) > h {
		t.Errorf("view has %d lines, terminal has %d", len(lines), h)
	}
	for i, l := range lines {
		if lipgloss.Width(l) > w {
			t.Errorf("line %d is %d wide, terminal is %d: %q", i, lipgloss.Width(l), w, l)
		}
	}
}

func TestSmallTerminalScrolls(t *testing.T) {
	m := testModel(t, 60, 16)
	v := m.View()
	checkSize(t, v, 60, 16)
	for _, want := range []string{"web1", "DRY RUN", "NOT SET UP", "of "} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
	tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // focus the dashboard
	for range 30 {
		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	v = tm.View()
	checkSize(t, v, 60, 16)
	if !strings.Contains(v, "3 packages") {
		t.Errorf("scrolled to the end, still no updates line:\n%s", v)
	}
}

func TestDashboardFits(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {120, 40}} {
		m := testModel(t, sz[0], sz[1])
		v := m.View()
		checkSize(t, v, sz[0], sz[1])
		for _, want := range []string{"web1", "nginx", "not installed", "3 packages", "DRY RUN", "NOT SET UP"} {
			if !strings.Contains(v, want) {
				t.Errorf("%dx%d: view lacks %q", sz[0], sz[1], want)
			}
		}
	}
}

func TestNavigation(t *testing.T) {
	m := testModel(t, 100, 30)
	press := func(k string) {
		var msg tea.KeyMsg
		switch k {
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		tm, _ := m.Update(msg)
		m = tm.(Model)
	}
	press("down")
	if m.active != 1 || m.focusMain {
		t.Fatalf("down: active %d focus %v", m.active, m.focusMain)
	}
	press("enter")
	if !m.focusMain || !strings.Contains(m.View(), "Sites") {
		t.Fatal("enter should open the Sites screen")
	}
	press("esc")
	if m.focusMain {
		t.Fatal("esc should go back to the menu")
	}
	press("7")
	if m.active != 6 || !strings.Contains(m.View(), "Firewall (ufw)") {
		t.Fatal("7 should open Firewall")
	}
	press("?")
	if !strings.Contains(m.View(), "jump to a screen") {
		t.Fatal("? should show help")
	}
}

func TestStaleTickIgnored(t *testing.T) {
	d := newDashboard(Deps{Runner: &sys.FakeRunner{}})
	d.gen = 2
	if _, cmd := d.Update(dashTickMsg{gen: 1}); cmd != nil {
		t.Fatal("old tick should not start a refresh")
	}
}

func TestDashboardOverview(t *testing.T) {
	d := newDashboard(Deps{Runner: &sys.FakeRunner{}, Bootstrapped: true})
	d.Update(dashDataMsg{data: dashData{host: sys.HostInfo{Hostname: "web1"}, at: time.Now()}})
	d.Update(dashOverviewMsg{sites: 2, apps: 2, running: 1, dbs: 1, banned: 4, expiring: []string{"shop.ch 5d"}})
	v := d.View(80, 40)
	for _, want := range []string{"2 sites", "1/2 apps running", "1 databases", "4 banned IPs", "shop.ch 5d"} {
		if !strings.Contains(v, want) {
			t.Errorf("view lacks %q:\n%s", want, v)
		}
	}
}

func TestDashboardServiceAction(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("nginx -t", sys.Result{ExitCode: 1, Stderr: "nginx: [emerg] unexpected }"})
	d := newDashboard(Deps{Runner: f, Bootstrapped: true})
	d.Update(dashDataMsg{data: dashData{at: time.Now(), services: []sys.ServiceState{
		{Unit: "nginx.service", Label: "nginx", Installed: true, Active: "active"},
		{Unit: "php8.6-fpm.service", Label: "php8.6-fpm", Installed: true, Active: "active"},
		{Unit: "certbot.timer", Label: "certbot", Installed: true}}}})
	d.Update(press("s"))
	if !d.CapturesInput() || !strings.Contains(d.View(80, 30), "Service") {
		t.Fatal("no service form")
	}
	if got := strings.Join(d.form.get("unit").options, ","); got != "nginx.service,php8.6-fpm.service" {
		t.Fatalf("units: %s", got)
	}
	d.form.cursor = len(d.form.fields)
	_, cmd := d.Update(tea.KeyMsg{Type: tea.KeyEnter})
	var s Screen = d
	s = runCmds(t, s, cmd)
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "nginx -t") || strings.Contains(calls, "systemctl reload-or-restart nginx.service") {
		t.Fatalf("a failed nginx -t must stop the reload:\n%s", calls)
	}
	if v := s.View(80, 30); !strings.Contains(v, "unexpected }") {
		t.Fatalf("error not shown:\n%s", v)
	}
	if strings.Join(serviceTest("php8.6-fpm.service"), " ") != "php-fpm8.6 -t" {
		t.Fatal("php test")
	}
}
