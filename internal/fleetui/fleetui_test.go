package fleetui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"tuimgmt/internal/fleet"
	"tuimgmt/internal/status"
)

func okResult(problems ...string) fleet.Result {
	n := 14
	st := &status.Status{Schema: 1, Host: "h", OS: "Debian GNU/Linux 13 (trixie)", Setup: true, Updates: &n, RebootRequired: true, DiskTotal: 100, DiskAvail: 9, MemTotal: 100, MemAvailable: 60,
		Sites: []status.Site{{Domain: "shop.example.com", Aliases: []string{"www.shop.example.com"}}}, Apps: []status.App{{Name: "shop", State: "FATAL"}}, Certs: []status.Cert{{Name: "x", DaysLeft: 9}}}
	for _, p := range problems {
		st.Problems = append(st.Problems, status.Problem{Key: p, Text: p})
	}
	return fleet.Result{State: fleet.OK, Status: st, At: time.Now()}
}

func newTest(t *testing.T, answers map[string]fleet.Result) *Model {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fleet.toml")
	for _, h := range []string{"web1", "web2", "old"} {
		if _, ok := answers[h]; ok {
			g := "production"
			if h == "old" {
				g = ""
			}
			if err := fleet.Add(p, fleet.Server{SSH: h, Group: g}); err != nil {
				t.Fatal(err)
			}
		}
	}
	m, err := New(Deps{Path: p, SSH: fleet.NewSSH(), Hosts: []string{"web1", "nas", "web9"}, Check: func(_ context.Context, h string) fleet.Result {
		return answers[h]
	}})
	if err != nil {
		t.Fatal(err)
	}
	drain(m, m.refresh(true))
	return m
}

// drain runs commands and feeds their messages back.
func drain(m *Model, c tea.Cmd) {
	if c == nil {
		return
	}
	switch msg := c().(type) {
	case tea.BatchMsg:
		for _, x := range msg {
			drain(m, x)
		}
	case resultMsg, addedMsg:
		_, n := m.Update(msg)
		drain(m, n)
	}
}

func press(m *Model, ks ...string) {
	for _, k := range ks {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		}
		_, c := m.Update(msg)
		if k == "enter" {
			drain(m, c)
		}
	}
}

func has(t *testing.T, m *Model, want ...string) {
	t.Helper()
	v := ansi.Strip(m.View())
	for _, w := range want {
		if !strings.Contains(v, w) {
			t.Errorf("no %q in\n%s", w, v)
		}
	}
}

func TestListAndDetails(t *testing.T) {
	m := newTest(t, map[string]fleet.Result{"web1": okResult(), "web2": okResult("disk / is 91% full"), "old": {State: fleet.Unreachable, Err: "Connection refused"}})
	m.w, m.h = 100, 30
	has(t, m, "3 servers · 2 need attention", "production", "other", "● web1", "▲ web2", "○ old", "Debian 13", "91%", "0/1", "9d", "14, reboot", "unreachable: Connection refused", "no problems")
	press(m, "down")
	has(t, m, "⚠ disk / is 91% full")
}

func TestFindBySite(t *testing.T) {
	m := newTest(t, map[string]fleet.Result{"web1": okResult(), "old": {State: fleet.Auth}})
	m.w, m.h = 80, 24
	press(m, "/", "www.shop", "enter")
	has(t, m, "1 of 2", "sites: www.shop.example.com", "web1")
	if strings.Contains(m.View(), "SSH login refused") {
		t.Error("shows the other server")
	}
	press(m, "/", "zzz")
	has(t, m, "nothing found")
	press(m, "enter", "enter", "d", "s") // nothing selected: nothing happens
	if m.ask != nil {
		t.Error("acts on nothing")
	}
	press(m, "esc")
	has(t, m, "SSH login refused")
}

func TestRefusedLoginIsNotRetriedByItself(t *testing.T) {
	m := newTest(t, map[string]fleet.Result{"web1": okResult(), "old": {State: fleet.Auth}})
	m.refresh(false)
	if m.asking["old"] || !m.asking["web1"] {
		t.Errorf("asking %v", m.asking)
	}
	m.refresh(true)
	if !m.asking["old"] {
		t.Error("r must ask it")
	}
}

func TestAdd(t *testing.T) {
	m := newTest(t, map[string]fleet.Result{"web1": okResult(), "web9": okResult()})
	m.w, m.h = 80, 24
	press(m, "a")
	has(t, m, "nas", "web9")
	if strings.Contains(ansi.Strip(m.View()), " web1") {
		t.Error("offers a server that is in the list")
	}
	press(m, "down", "down", "enter")
	press(m, "shop", "tab", "prod", "enter")
	has(t, m, "shop added", "2 servers", "prod")
	if s, _ := m.selected(); s != (fleet.Server{Name: "shop", SSH: "web9", Group: "prod"}) {
		t.Errorf("selected %+v", s)
	}
	press(m, "a", "web9", "tab", "shop", "enter")
	has(t, m, "already a server called shop")
	press(m, "esc")

	// one that doesn't answer is saved only when wanted
	press(m, "a", "anna@new", "enter")
	m.add.res = &fleet.Result{State: fleet.NoTuimgmt, OS: "Debian 13"}
	has(t, m, "✓ SSH login works", "✗ tuimgmt isn't installed", "Press i", "save anyway")
	press(m, "enter")
	has(t, m, "3 servers", "anna@new", "tuimgmt isn't installed")
	press(m, "i")
	has(t, m, "Install the newest tuimgmt release on anna@new")
	press(m, "n")
	press(m, "d")
	has(t, m, "Take anna@new off the list?")
	press(m, "y")
	has(t, m, "2 servers", "off the list")
}

func TestViewFitsTheTerminal(t *testing.T) {
	ans := map[string]fleet.Result{"web1": okResult(strings.Repeat("long problem ", 30), "b", "c", "d", "e", "f", "g", "h"),
		"web2": {State: fleet.NoSudo, User: "anna", Path: "/usr/local/bin/tuimgmt"}, "old": {State: fleet.KeyChanged}}
	m := newTest(t, ans)
	for i := range 40 {
		if err := fleet.Add(m.d.Path, fleet.Server{SSH: fmt.Sprintf("many%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.load(); err != nil {
		t.Fatal(err)
	}
	for _, size := range [][2]int{{40, 10}, {80, 24}, {92, 30}, {200, 60}} {
		m.w, m.h = size[0], size[1]
		for _, k := range []string{"", "down", "down", "down", "G", "g", "?", "?", "a", "esc", "d"} {
			if k != "" {
				press(m, k)
			}
			ls := strings.Split(m.View(), "\n")
			if len(ls) != m.h {
				t.Fatalf("%v %q: %d lines", size, k, len(ls))
			}
			for _, l := range ls {
				if w := ansi.StringWidth(l); w > m.w {
					t.Fatalf("%v %q: line of %d: %q", size, k, w, l)
				}
			}
			if s, ok := m.selected(); ok && m.add == nil && m.ask == nil && !m.help && size[1] >= 24 && !strings.Contains(ansi.Strip(m.View()), s.Name) {
				t.Errorf("%v %q: %s is selected but not shown", size, k, s.Name)
			}
		}
		press(m, "n")
	}
}
