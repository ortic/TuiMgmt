package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

func TestMariaDBScreen(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	q := func(sql, out string) {
		f.On(sys.CommandLine("mariadb", "--batch", "--skip-column-names", "-e", sql), sys.Result{Stdout: out})
	}
	q(mariadb.QueryDatabases, "shop\t1048576\t12\n")
	q(mariadb.QueryUsers, "shop\tlocalhost\nreport\t%\n")
	q(mariadb.QueryGrants, "shop\tlocalhost\tshop\tall\nreport\t%\tshop\tread\n")
	root := t.TempDir()
	var s Screen = newMariaDBScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s = runCmds(t, s, s.Init())
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	for _, want := range []string{"shop", "1.0 MiB", "12", "shop@localhost report@% (read)"} {
		if !strings.Contains(v, want) {
			t.Fatalf("lacks %q:\n%s", want, v)
		}
	}
	s, _ = s.Update(press("v"))
	if v := s.View(90, 20); !strings.Contains(v, "report") || !strings.Contains(v, "shop (read)") {
		t.Fatalf("users:\n%s", v)
	}
	s, _ = s.Update(press("v"))

	// New database with user: the password is shown once, and only in stdin.
	s, _ = s.Update(press("n"))
	s = typeText(t, s, "blog")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	v = s.View(90, 20)
	if !strings.Contains(v, "create database blog: done") || !strings.Contains(v, "Password of blog@localhost:") || !strings.Contains(v, "DATABASE_URL=mysql://blog:") {
		t.Fatalf("after create:\n%s", v)
	}
	in := strings.Join(f.Stdins(), "")
	if !strings.Contains(in, "CREATE DATABASE `blog`") || !strings.Contains(in, "GRANT ALL PRIVILEGES ON `blog`.* TO 'blog'@'localhost'") {
		t.Fatal(in)
	}

	// Drop needs the name.
	s, _ = s.Update(press("d"))
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(90, 20), "type shop to confirm") {
		t.Fatalf("drop:\n%s", s.View(90, 20))
	}
}
