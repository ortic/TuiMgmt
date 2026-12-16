package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sys"
)

func init() { logsInterval = time.Millisecond }

func logsFixture(t *testing.T) (string, *logsScreen) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "var/log/nginx")
	os.MkdirAll(dir, 0o755)
	var b strings.Builder
	for i := 1; i <= 50; i++ {
		status := 200
		if i%10 == 0 {
			status = 502
		}
		fmt.Fprintf(&b, "1.2.3.%d - - [16/Dec/2026:10:00:%02d +0100] \"GET /p%d HTTP/1.1\" %d 5 \"-\" \"curl\"\n", i%3, i, i, status)
	}
	os.WriteFile(filepath.Join(dir, "shop.ch.access.log"), []byte(b.String()), 0o644)
	os.WriteFile(filepath.Join(dir, "shop.ch.access.log.1"), []byte("older line\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "shop.ch.error.log"), []byte("[error] boom\n"), 0o644)
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	return root, newLogsScreen(Deps{Runner: r, LogRoot: root})
}

func TestLogsScreen(t *testing.T) {
	root, ls := logsFixture(t)
	var s Screen = ls
	s = runCmds(t, s, s.Init())
	v := s.View(100, 30)
	checkSize(t, v, 100, 30)
	if !strings.Contains(v, "shop.ch access") || !strings.Contains(v, "SSH logins") {
		t.Fatalf("list:\n%s", v)
	}
	// Open the site's access log through the message Sites sends.
	s, cmd := s.Update(openLogMsg{path: "/var/log/nginx/shop.ch.access.log", title: "shop.ch access"})
	s = runCmds(t, s, cmd)
	v = s.View(100, 30)
	checkSize(t, v, 100, 30)
	if !strings.Contains(v, "/p50 ") || !strings.Contains(v, "following") || strings.Contains(v, "/p1 ") {
		t.Fatalf("view should end at the last line:\n%s", v)
	}
	// Follow: an appended line shows up on the next poll.
	fh, _ := os.OpenFile(filepath.Join(root, "var/log/nginx/shop.ch.access.log"), os.O_APPEND|os.O_WRONLY, 0)
	fh.WriteString("9.9.9.9 - - [16/Dec/2026:10:01:00 +0100] \"GET /new HTTP/1.1\" 404 5 \"-\" \"-\"\n")
	fh.Close()
	s, cmd = s.Update(logsTickMsg{gen: ls.v.gen})
	s = runCmds(t, s, cmd)
	if v = s.View(100, 30); !strings.Contains(v, "/new") {
		t.Fatalf("followed line missing:\n%s", v)
	}
	// Filter, search, errors only.
	s, _ = s.Update(press("f"))
	if !ls.CapturesInput() {
		t.Fatal("filter input should capture keys")
	}
	s = typeText(t, s, "/p2")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	v = s.View(100, 30)
	if !strings.Contains(v, "/p20") || strings.Contains(v, "/p19 ") || !strings.Contains(v, "filter “/p2”") {
		t.Fatalf("filter:\n%s", v)
	}
	s, _ = s.Update(press("f"))
	ls.v.input.SetValue("")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s, _ = s.Update(press("e"))
	v = s.View(100, 30)
	if !strings.Contains(v, "/p40") || strings.Contains(v, "/p41 ") {
		t.Fatalf("errors only:\n%s", v)
	}
	s, _ = s.Update(press("e"))
	s, _ = s.Update(press("/"))
	s = typeText(t, s, "/p3 ")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if ls.v.follow || !strings.Contains(ls.v.lines[ls.v.bottom], "/p3 ") {
		t.Fatalf("search should jump to /p3, at %q", ls.v.lines[ls.v.bottom])
	}
	if v = s.View(100, 30); !strings.Contains(v, "paused") {
		t.Fatalf("search should pause:\n%s", v)
	}
	s, _ = s.Update(press("G"))
	if !ls.v.follow {
		t.Fatal("G should follow again")
	}
	// Statistics of the access log.
	s, _ = s.Update(press("s"))
	if v = s.View(100, 30); !strings.Contains(v, "Top IPs") || !strings.Contains(v, "Status codes") {
		t.Fatalf("stats:\n%s", v)
	}
	s, _ = s.Update(press("s"))
	// Older file.
	s, cmd = s.Update(press("["))
	s = runCmds(t, s, cmd)
	if v = s.View(100, 30); !strings.Contains(v, "older line") || !strings.Contains(v, "older file 1 of 1") {
		t.Fatalf("rotated:\n%s", v)
	}
	// Small terminal, wrap on.
	s, _ = s.Update(press("]"))
	s, _ = s.Update(press("w"))
	checkSize(t, s.View(60, 12), 60, 12)
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if ls.InSubView() {
		t.Fatal("esc should close the viewer")
	}
}

func TestOpenLogSwitchesScreen(t *testing.T) {
	m := testModel(t, 100, 30)
	tm, _ := m.Update(openLogMsg{path: "/nonexistent.log", title: "x"})
	mm := tm.(Model)
	if mm.screens[mm.active].Title() != "Logs" || !mm.focusMain {
		t.Fatalf("active %q", mm.screens[mm.active].Title())
	}
}

func TestLogsUnitJournal(t *testing.T) {
	_, ls := logsFixture(t)
	var s Screen = ls
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("u"))
	if !ls.CapturesInput() {
		t.Fatal("unit input should capture keys")
	}
	s = typeText(t, s, "php8.6-fpm")
	s, cmd := s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_ = runCmds(t, s, cmd)
	if ls.v == nil || strings.Join(ls.v.src.Journal, " ") != "-u php8.6-fpm" {
		t.Fatalf("journal source: %+v", ls.v)
	}
	ls.v = nil
	s, _ = s.Update(press("u"))
	s = typeText(t, s, "x;rm -rf")
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if ls.v != nil {
		t.Fatal("opened an invalid unit name")
	}
}

func TestLogsTimeRange(t *testing.T) {
	_, ls := logsFixture(t)
	var s Screen = ls
	s = runCmds(t, s, s.Init())
	s, cmd := s.Update(openLogMsg{path: "/var/log/nginx/shop.ch.access.log", title: "shop.ch access"})
	s = runCmds(t, s, cmd)
	// lines are 10:00:01..10:00:50 +0100; keep 10:00:10..10:00:20 (as an absolute range)
	from := time.Date(2026, 12, 16, 10, 0, 10, 0, time.FixedZone("", 3600)).Local()
	to := from.Add(10 * time.Second)
	s, _ = s.Update(press("t"))
	s = typeText(t, s, from.Format("2006-01-02 15:04:05")+".."+to.Format("2006-01-02 15:04:05"))
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	v := s.View(100, 30)
	checkSize(t, v, 100, 30)
	if !strings.Contains(v, "/p19 ") || strings.Contains(v, "/p20 ") || strings.Contains(v, "/p9 ") || !strings.Contains(v, "time “") {
		t.Fatalf("time range:\n%s", v)
	}
	// a range before the loaded lines says where older ones are
	s, _ = s.Update(press("t"))
	ls.v.input.SetValue("2026-01-01")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(s.View(100, 30), "older files") {
		t.Fatalf("no note:\n%s", s.View(100, 30))
	}
	// a bad range keeps the old one and says why
	s, _ = s.Update(press("t"))
	ls.v.input.SetValue("soon")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(s.View(100, 30), "can't read") || ls.v.rng.Text != "2026-01-01" {
		t.Fatalf("bad range:\n%s", s.View(100, 30))
	}
	// the journal is asked with --since
	ls.v = nil
	s, _ = s.Update(press("u"))
	s = typeText(t, s, "nginx")
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	s, _ = s.Update(press("t"))
	ls.v.input.SetValue("1h")
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	runCmds(t, s, cmd)
	calls := strings.Join(ls.deps.Runner.(*sys.FakeRunner).Calls(), "\n")
	if !strings.Contains(calls, "-u nginx '--since=") {
		t.Fatalf("journal calls:\n%s", calls)
	}
}
