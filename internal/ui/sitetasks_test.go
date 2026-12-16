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
