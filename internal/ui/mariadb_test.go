package ui

import (
	"os"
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
	root := mariadbRoot(t)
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

func TestMariaDBConsole(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On(sys.CommandLine("mariadb", "--batch", "--skip-column-names", "-e", mariadb.QueryDatabases), sys.Result{Stdout: "shop\t1048576\t12\n"})
	table := "+----+" + strings.Repeat("-", 200) + "+\n| id | " + strings.Repeat("x", 199) + "END|\n+----+\n"
	f.On(sys.CommandLine("mariadb", "--sandbox", "--table", "--show-warnings", "--database=shop"), sys.Result{Stdout: table})
	root := mariadbRoot(t)
	ms := newMariaDBScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	var s Screen = ms
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("c"))
	if !ms.CapturesInput() || !ms.InSubView() {
		t.Fatal("console should capture input")
	}
	s = typeText(t, s, "select * from orders")
	s, cmd := s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	if !strings.Contains(v, "| id |") || !strings.Contains(v, "read-only") || !strings.Contains(v, "database shop") {
		t.Fatalf("result:\n%s", v)
	}
	if in := f.Stdins(); len(in) == 0 || !strings.Contains(in[len(in)-1], "START TRANSACTION READ ONLY;\nselect * from orders;") {
		t.Fatalf("stdin: %q", in)
	}
	for range 10 {
		s, _ = s.Update(tea.KeyMsg{Type: tea.KeyShiftRight})
	}
	if v = s.View(90, 20); !strings.Contains(v, "END|") {
		t.Fatalf("horizontal scroll:\n%s", v)
	}
	// refused in read-only, allowed in write mode
	s = typeText(t, s, "drop table orders")
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	if v = s.View(90, 20); !strings.Contains(v, "only SELECT") {
		t.Fatalf("drop in read-only:\n%s", v)
	}
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyUp})
	if ms.console.input.Value() != "drop table orders" {
		t.Fatalf("history: %q", ms.console.input.Value())
	}
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	if !strings.Contains(s.View(90, 20), "WRITE") {
		t.Fatal("write mode not shown")
	}
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	if in := f.Stdins(); in[len(in)-1] != "drop table orders;\n" {
		t.Fatalf("write stdin: %q", in[len(in)-1])
	}
	if b, _ := os.ReadFile(sys.PathsUnder(root).AuditLog); !strings.Contains(string(b), "drop table orders") {
		t.Fatalf("not audited: %s", b)
	}
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if ms.console != nil {
		t.Fatal("esc should close the console")
	}
	_ = s
}

// mariadbRoot is a test root where MariaDB is installed.
func mariadbRoot(t *testing.T) string {
	root := t.TempDir()
	if _, err := sys.NewRealFiles(root, "").WriteFile(mariadb.Binary, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestMariaDBScreenNotInstalled(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	root := t.TempDir()
	var s Screen = newMariaDBScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s, _ = s.Update(s.Init()())
	v := s.View(80, 20)
	if !strings.Contains(v, "isn't installed") || !strings.Contains(v, "settings mariadb on") {
		t.Fatalf("view:\n%s", v)
	}
	if _, cmd := s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")}); cmd != nil {
		t.Fatal("n did something without MariaDB")
	}
	if len(f.Calls()) != 0 {
		t.Fatalf("ran commands: %v", f.Calls())
	}
}
