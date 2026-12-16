package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// run executes cmd and the commands that follow (batches included),
// feeding all messages to the screen, but no ticks.
func runCmds(t *testing.T, s Screen, cmd tea.Cmd) Screen {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for n := 0; len(queue) > 0 && n < 100; n++ {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		switch m := msg.(type) {
		case tea.BatchMsg:
			queue = append(queue, m...)
			continue
		case appsTickMsg, dashTickMsg, logsTickMsg:
			continue
		}
		var next tea.Cmd
		s, next = s.Update(msg)
		queue = append(queue, next)
	}
	return s
}

func typeText(t *testing.T, s Screen, text string) Screen {
	for _, r := range text {
		s, _ = s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	return s
}

func TestSitesScreenCreateDelete(t *testing.T) {
	defer func(d time.Duration) { appsInterval = d }(appsInterval)
	appsInterval = time.Millisecond
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("id -u shop", sys.Result{ExitCode: 1})
	f.On("getent group shop", sys.Result{ExitCode: 2})
	deps := Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root), DryRun: true}
	var s Screen = newSitesScreen(deps)
	s = runCmds(t, s, s.Init())
	if v := s.View(80, 20); !strings.Contains(v, "No sites yet") {
		t.Fatalf("empty:\n%s", v)
	}

	s, _ = s.Update(press("n"))
	if !s.(*sitesScreen).CapturesInput() {
		t.Fatal("form should take the keys")
	}
	s = typeText(t, s, "shop.example.com")
	v := s.View(80, 20)
	if !strings.Contains(v, "New site") || !strings.Contains(v, "App port") || !strings.Contains(v, "8000") {
		t.Fatalf("form:\n%s", v)
	}
	checkSize(t, fit(v, 80, 20), 80, 20)
	// To the submit button: up from the first field wraps to it.
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	s, cmd := s.Update(press("enter"))
	if s.(*sitesScreen).mode != modeBusy {
		t.Fatalf("should run, form error: %q", s.(*sitesScreen).form.err)
	}
	s = runCmds(t, s, cmd)
	v = s.View(80, 20)
	if !strings.Contains(v, "create shop.example.com: done") || !strings.Contains(v, "shop.example.com") ||
		!strings.Contains(v, "/home/shop/htdocs/shop.example.com") || !strings.Contains(v, ":8000") {
		t.Fatalf("after create:\n%s", v)
	}
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "useradd") {
		t.Fatal("useradd not run")
	}

	// A taken name is refused in the form.
	s, _ = s.Update(press("n"))
	s = typeText(t, s, "shop.example.com")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(80, 20), "already used") {
		t.Fatalf("duplicate:\n%s", s.View(80, 20))
	}
	s, _ = s.Update(press("esc"))

	// Delete needs the domain typed.
	s, _ = s.Update(press("d"))
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(80, 20), "type shop.example.com to confirm") {
		t.Fatalf("confirm:\n%s", s.View(80, 20))
	}
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp}) // confirm field
	s = typeText(t, s, "shop.example.com")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, cmd = s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	if v := s.View(80, 20); !strings.Contains(v, "delete shop.example.com: done") || !strings.Contains(v, "No sites yet") {
		t.Fatalf("after delete:\n%s", v)
	}
}

func TestAppsScreen(t *testing.T) {
	defer func(d time.Duration) { appsInterval = d }(appsInterval)
	appsInterval = time.Millisecond
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc/supervisor/conf.d"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/supervisor/conf.d/old.conf"), []byte("[program:old]\ncommand=/bin/old\nuser=bob\n"), 0o644)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("supervisorctl status", sys.Result{ExitCode: 3, Stdout: "old FATAL Exited too quickly (process log may have details)\n"})
	var s Screen = newAppsScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s = runCmds(t, s, s.Init())
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	if !strings.Contains(v, "old") || !strings.Contains(v, "FATAL") || !strings.Contains(v, "unmanaged") || !strings.Contains(v, "press l") {
		t.Fatalf("list:\n%s", v)
	}
	s, _ = s.Update(press("d"))
	if !strings.Contains(s.View(90, 20), "remove /etc/supervisor/conf.d/old.conf by hand") {
		t.Fatal("unmanaged program must not be deleted")
	}
	s, cmd := s.Update(press("l"))
	if m, ok := cmd().(openLogMsg); !ok || m.path != "/var/log/supervisor/old.err.log" {
		t.Fatalf("l opens %#v", m)
	}
	s, cmd = s.Update(press("t"))
	_ = runCmds(t, s, cmd)
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "supervisorctl restart 'old:*'") {
		t.Fatal("restart not run")
	}
}

func TestSitesScreenEdit(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	site := sites.Site{Domain: "shop.ch", Aliases: []string{"www.shop.ch"}, User: "shop", Type: sites.Static}
	conf, _ := sites.RenderVhost(site, sites.VhostEnv{})
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"), conf, 0o644)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	var s Screen = newSitesScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("c"))
	if v := s.View(90, 24); !strings.Contains(v, "Change shop.ch") || !strings.Contains(v, "Redirect to") {
		t.Fatalf("form:\n%s", v)
	}
	ss := s.(*sitesScreen)
	ss.form.get("redirect").sel = 2 // www.shop.ch
	ss.form.cursor = len(ss.form.fields)
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	b, _ := os.ReadFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"))
	if !strings.Contains(string(b), `"canonical":"www.shop.ch"`) || !strings.Contains(string(b), "return 301 http://www.shop.ch$request_uri;") {
		t.Fatalf("conf:\n%s\nview:\n%s", b, s.View(90, 24))
	}
	if v := s.View(90, 24); !strings.Contains(v, "other names → www.shop.ch") {
		t.Fatalf("detail:\n%s", v)
	}
}
