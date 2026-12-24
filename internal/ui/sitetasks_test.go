package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
)

// A task's output is written by the site user: escape sequences in it must
// not reach the admin's terminal.
func TestTaskLogIsCleaned(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, tasks.Dir), 0o755)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{Stdout: "2026-12-16T13:00:00 web1 sh[1]: hello \x1b]0;pwned\x07 \x1b[2J\x9b31m done\n"})
	s := newSitesScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	site := sites.Site{Domain: "shop.ch", User: "shop", Managed: true}
	s.tk = &siteTasks{site: site, list: []tasks.Task{{Site: "shop.ch", Name: "x", Schedule: "hourly", Command: "true"}}}
	s.tasksKey("l")
	if s.tk.log == "" || strings.ContainsAny(s.tk.log, "\x1b\x07\u009b") || strings.Contains(s.tk.log, "\x9b") {
		t.Fatalf("log %q", s.tk.log)
	}
	if v := s.View(100, 30); strings.Contains(v, "\x1b]0;") || strings.Contains(v, "\x1b[2J") {
		t.Errorf("view carries the escapes:\n%q", v)
	}
}

func TestCronJobsInTheTaskList(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "/etc/cron.d"), 0o755)
	os.WriteFile(filepath.Join(root, "/etc/cron.d/shop"), []byte("* * * * * shop cd /home/shop/htdocs/shop.ch && php artisan schedule:run\n@reboot shop evil \x1b]0;pwned\x07\n"), 0o644)
	s := newSitesScreen(Deps{Runner: &sys.FakeRunner{}, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s.tk = &siteTasks{site: sites.Site{Domain: "shop.ch", User: "shop", Type: sites.PHP, Managed: true}}
	s.reloadTasks()
	v := s.View(100, 30)
	for _, want := range []string{"* * * * *", "php artisan sched", "/etc/cron.d/shop:1", "c makes it a task"} {
		if !strings.Contains(v, want) {
			t.Errorf("no %q in\n%s", want, v)
		}
	}
	if strings.Contains(v, "\x1b]0;") {
		t.Errorf("view carries the escapes:\n%q", v)
	}
	for _, k := range []string{"s", "e", "d", "l"} { // only for tasks
		if s.tasksKey(k) != nil || s.mode != modeList {
			t.Errorf("%s did something", k)
		}
	}
	s.tasksKey("down")
	if s.tasksKey("c"); s.mode != modeList || !s.msgErr {
		t.Error("@reboot can't be moved")
	}
	s.tasksKey("up")
	if s.tasksKey("c"); s.mode != modeForm || s.form.val("name") != "scheduler" || s.form.val("schedule") != "minutely" {
		t.Fatalf("no form:\n%s", s.View(100, 30))
	}
	if s.submitAdopt() == nil || s.mode != modeBusy {
		t.Error("not started")
	}
}
