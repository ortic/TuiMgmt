package ui

import (
	"os"
	"path/filepath"
	"slices"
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
	f.On("supervisorctl -c /etc/supervisor/supervisord.conf status", sys.Result{ExitCode: 3, Stdout: "old FATAL Exited too quickly (process log may have details)\n"})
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
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "supervisorctl -c /etc/supervisor/supervisord.conf restart 'old:*'") {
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
	if v := s.View(90, 24); !strings.Contains(v, "Change shop.ch") || !strings.Contains(v, "Redirect to") || !strings.Contains(v, "Allowed IPs") {
		t.Fatalf("form:\n%s", v)
	}
	s.(*sitesScreen).form.get("allow").input.SetValue("1.2.3")
	s.(*sitesScreen).form.cursor = len(s.(*sitesScreen).form.fields)
	s, _ = s.Update(press("enter"))
	if v := s.View(90, 24); !strings.Contains(v, "isn't an address") {
		t.Fatalf("bad address accepted:\n%s", v)
	}
	s.(*sitesScreen).form.get("allow").input.SetValue("")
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

	// password protection with a generated password, shown once
	f.On("openssl passwd -6 -stdin", sys.Result{Stdout: "$6$s$h\n"})
	s, _ = s.Update(press("u"))
	ss = s.(*sitesScreen)
	if v := s.View(90, 24); !strings.Contains(v, "Password protection of shop.ch") || strings.Contains(v, "turn off") {
		t.Fatalf("auth form:\n%s", v)
	}
	ss.form.get("user").input.SetValue("anna")
	ss.form.cursor = len(ss.form.fields)
	s, cmd = s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	v := s.View(90, 24)
	if !strings.Contains(v, "Password of anna: ") || !strings.Contains(v, "HTTP basic auth") {
		t.Fatalf("after auth:\n%s", v)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "etc/nginx/tuimgmt/auth/shop.ch.htpasswd")); string(b) != "anna:$6$s$h\n" {
		t.Fatalf("htpasswd %q", b)
	}
}

func TestAppsQueuePresetAndEdit(t *testing.T) {
	defer func(d time.Duration) { appsInterval = d }(appsInterval)
	appsInterval = time.Millisecond
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	site := sites.Site{Domain: "blog.ch", User: "blog", Type: sites.PHP, PHPVersion: "8.6"}
	conf, _ := sites.RenderVhost(site, sites.VhostEnv{})
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/blog.ch.conf"), conf, 0o644)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{Stdout: "1001\n"})
	var s Screen = newAppsScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("n"))
	a := s.(*appsScreen)
	a.form.get("kind").sel = 1
	a.form.get("procs").input.SetValue("2")
	if v := s.View(90, 24); !strings.Contains(v, "blog.ch") || strings.Contains(v, "Run as user") {
		t.Fatalf("queue form:\n%s", v)
	}
	a.form.cursor = len(a.form.fields)
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	b, err := os.ReadFile(filepath.Join(root, "etc/supervisor/conf.d/blog-ch-queue.conf"))
	for _, want := range []string{"command=/usr/bin/php8.6 artisan queue:work --sleep=3 --tries=3 --max-time=3600",
		"directory=/home/blog/htdocs/blog.ch", "user=blog", "numprocs=2", "stopwaitsecs=3600", "autostart=false"} {
		if err != nil || !strings.Contains(string(b), want) {
			t.Fatalf("missing %q (%v):\n%s\n%s", want, err, b, s.View(90, 24))
		}
	}
	// edit: 3 processes, shorter stop wait
	a = s.(*appsScreen)
	a.mode = modeList
	s = runCmds(t, s, a.load())
	for i, p := range a.list {
		if p.Name == "blog-ch-queue" {
			a.cursor = i
		}
	}
	s, _ = s.Update(press("e"))
	a.form.get("procs").input.SetValue("3")
	a.form.get("stop").input.SetValue("600")
	a.form.cursor = len(a.form.fields)
	s, cmd = s.Update(press("enter"))
	runCmds(t, s, cmd)
	b, _ = os.ReadFile(filepath.Join(root, "etc/supervisor/conf.d/blog-ch-queue.conf"))
	if !strings.Contains(string(b), "numprocs=3") || !strings.Contains(string(b), "stopwaitsecs=600") || !strings.Contains(string(b), `"kind":"queue"`) {
		t.Fatalf("after edit:\n%s", b)
	}
}

func TestListFilter(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	for _, st := range []sites.Site{{Domain: "shop.ch", User: "shop", Type: sites.Static}, {Domain: "blog.ch", User: "blog", Type: sites.Static}, {Domain: "api.ch", User: "api", Type: sites.Static}} {
		conf, _ := sites.RenderVhost(st, sites.VhostEnv{})
		os.WriteFile(filepath.Join(root, "etc/nginx/sites-available", st.Domain+".conf"), conf, 0o644)
	}
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	ss := newSitesScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	var s Screen = ss
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("/"))
	if !ss.CapturesInput() {
		t.Fatal("typing the filter should capture keys")
	}
	s = typeText(t, s, "BLO")
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	if !strings.Contains(v, "blog.ch") || strings.Contains(v, "shop.ch") || strings.Contains(v, "api.ch") {
		t.Fatalf("filtered:\n%s", v)
	}
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if ss.CapturesInput() || !ss.InSubView() || !strings.Contains(s.View(90, 20), "filter “blo”: 1 of 3") {
		t.Fatalf("kept filter:\n%s", s.View(90, 20))
	}
	if site, _ := ss.selected(); site.Domain != "blog.ch" {
		t.Fatalf("selected %s", site.Domain)
	}
	s, _ = s.Update(press("/"))
	s = typeText(t, s, "x")
	if !strings.Contains(s.View(90, 20), "nothing matches") {
		t.Fatalf("no match:\n%s", s.View(90, 20))
	}
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if ss.InSubView() || len(ss.list) != 3 {
		t.Fatalf("esc should clear: %d", len(ss.list))
	}
}

func TestSiteBackupsView(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d", "var/backups/tuimgmt/sites/shop.ch/20261215-033000"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "var/backups/tuimgmt/sites/shop.ch/20261215-033000/files.tar.gz"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(root, "var/backups/tuimgmt/sites/shop.ch/20261215-033000/db.sql.gz"), []byte("y"), 0o600)
	os.MkdirAll(filepath.Join(root, "usr/sbin"), 0o755)
	os.WriteFile(filepath.Join(root, "usr/sbin/mariadbd"), nil, 0o755) // MariaDB is installed
	st := sites.Site{Domain: "shop.ch", User: "shop", Type: sites.Static, DB: "shop_ch"}
	conf, _ := sites.RenderVhost(st, sites.VhostEnv{})
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"), conf, 0o644)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	ss := newSitesScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	var s Screen = ss
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("b"))
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	if !strings.Contains(v, "Backups of shop.ch") || !strings.Contains(v, "2026-12-15 03:30:00") || !strings.Contains(v, "files + database") || !ss.InSubView() {
		t.Fatalf("backups view:\n%s", v)
	}
	// restore the database: needs the domain typed
	s, _ = s.Update(press("D"))
	ss.form.cursor = len(ss.form.fields)
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(90, 20), "type shop.ch to confirm") {
		t.Fatalf("no confirmation:\n%s", s.View(90, 20))
	}
	ss.form.get("confirm").input.SetValue("shop.ch")
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	if calls := strings.Join(f.Calls(), "\n"); !strings.Contains(calls, `mariadb --sandbox "$2"`) || !strings.Contains(calls, "db.sql.gz shop_ch") {
		t.Fatalf("restore not run:\n%s", calls)
	}
	_, _ = s.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if ss.bk != nil {
		t.Fatal("esc should close the backups view")
	}
}

func TestSiteBackupRestoreTo(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d", "var/backups/tuimgmt/sites/shop.ch/20261215-033000", "usr/sbin"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "var/backups/tuimgmt/sites/shop.ch/20261215-033000/files.tar.gz"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(root, "var/backups/tuimgmt/sites/shop.ch/20261215-033000/db.sql.gz"), []byte("y"), 0o600)
	os.WriteFile(filepath.Join(root, "usr/sbin/mariadbd"), nil, 0o755)
	for _, st := range []sites.Site{{Domain: "shop.ch", User: "shop", Type: sites.Static, DB: "shop_ch"}, {Domain: "stage.ch", User: "stage", Type: sites.Static, DB: "stage_ch"}} {
		conf, _ := sites.RenderVhost(st, sites.VhostEnv{})
		os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/"+st.Domain+".conf"), conf, 0o644)
	}
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	ss := newSitesScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	var s Screen = ss
	s = runCmds(t, s, s.Init())
	for i, x := range ss.list {
		if x.Domain == "shop.ch" {
			ss.cursor = i
		}
	}
	s, _ = s.Update(press("b"))
	s, _ = s.Update(press("t"))
	if ss.form == nil || !ss.form.has("to") || ss.form.val("to") != "stage.ch" {
		t.Fatalf("no restore-to form:\n%s", s.View(90, 30))
	}
	checkSize(t, fit(s.View(90, 30), 90, 30), 90, 30)
	ss.form.get("confirm").input.SetValue("shop.ch")
	ss.form.cursor = len(ss.form.fields)
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(90, 30), "type stage.ch to confirm") {
		t.Fatalf("confirmed with the source's domain:\n%s", s.View(90, 30))
	}
	ss.form.get("confirm").input.SetValue("stage.ch")
	s, cmd := s.Update(press("enter"))
	runCmds(t, s, cmd)
	calls := strings.Join(f.Calls(), "\n")
	for _, want := range []string{"restore stage /home/stage/htdocs/stage.ch.restored-20261215-033000 ", ".env.from-$2", "DEFINER=`stage_ch`@`localhost`", "db.sql.gz stage_ch"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
}

func TestSitesScreenRedirect(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	var s Screen = newSitesScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("n"))
	ss := s.(*sitesScreen)
	ss.form.get("domain").input.SetValue("old.example.com")
	typ := ss.form.get("type")
	typ.sel = slices.Index(typ.options, "redirect")
	v := s.View(80, 30)
	if !strings.Contains(v, "Redirect to") || strings.Contains(v, "Linux user") || strings.Contains(v, "Database") {
		t.Fatalf("redirect form:\n%s", v)
	}
	ss.form.get("target").input.SetValue("https://new.example.com/;evil")
	ss.form.cursor = len(ss.form.fields)
	s, _ = s.Update(press("enter"))
	if ss.form.err == "" {
		t.Fatal("bad target accepted")
	}
	ss.form.get("target").input.SetValue("HTTPS://new.example.com/")
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	v = s.View(100, 24)
	if !strings.Contains(v, "→ https://new.example.com") || !strings.Contains(v, "301 → https://new.example.com<path>") || strings.Contains(v, "/home/") {
		t.Fatalf("after create:\n%s", v)
	}
	if strings.Contains(strings.Join(f.Calls(), "\n"), "useradd") {
		t.Error("a redirect made a user")
	}
	s, _ = s.Update(press("b"))
	if v := s.View(100, 24); !strings.Contains(v, "is a redirect") {
		t.Fatalf("backups of a redirect:\n%s", v)
	}
}
