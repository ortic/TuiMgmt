package tasks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

func TestRenderEscapes(t *testing.T) {
	tk := Task{Site: "shop.ch", User: "shop", Name: "report", Schedule: "daily", Dir: "/home/shop/htdocs/shop.ch",
		Command: `echo "50% of $HOME" \ done`}
	svc := renderService(tk, "/usr/local/bin/tuimgmt")
	want := `ExecStart="/usr/local/bin/tuimgmt" env-run "/home/shop/htdocs/shop.ch" "echo \"50%% of $$HOME\" \\ done"`
	if !strings.Contains(svc, want) {
		t.Errorf("service:\n%s\nwant line\n%s", svc, want)
	}
	if !strings.Contains(svc, "User=shop\nGroup=shop\n") || !strings.HasPrefix(svc, marker+"{") {
		t.Errorf("service:\n%s", svc)
	}
	if tk.Unit() != "tuimgmt-task-shop.ch--report" {
		t.Error(tk.Unit())
	}
	for _, bad := range []Task{{Name: "a b", Schedule: "daily", Command: "x"}, {Name: "a--b", Schedule: "daily", Command: "x"},
		{Name: "a", Schedule: "daily", Command: "x\ny"}, {Name: "a", Schedule: "daily; rm", Command: "x"}, {Name: "a", Schedule: "daily", Command: " "}} {
		if bad.Validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestAddListRemove(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, Dir), 0o755)
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(root, ""))
	s := sites.Site{Domain: "blog.ch", User: "blog", Type: sites.PHP, PHPVersion: "8.6", Managed: true}
	if err := m.Add(context.Background(), s, Laravel(s)); err != nil {
		t.Fatal(err)
	}
	r.On(sys.CommandLine("systemctl", "show", "--property=Id,UnitFileState,LastTriggerUSec,NextElapseUSecRealtime,Result,ActiveState,ExecMainStartTimestamp",
		"tuimgmt-task-blog.ch--scheduler.timer", "tuimgmt-task-blog.ch--scheduler.service"),
		sys.Result{Stdout: "Id=x.timer\nUnitFileState=enabled\nLastTriggerUSec=Wed 2026-12-16 13:00:00 UTC\nNextElapseUSecRealtime=Wed 2026-12-16 13:01:00 UTC\n\nId=x.service\nResult=exit-code\nActiveState=failed\nExecMainStartTimestamp=Wed 2026-12-16 13:00:00 UTC\n"})
	ts, err := m.List(context.Background(), "blog.ch")
	if err != nil || len(ts) != 1 {
		t.Fatalf("%+v %v", ts, err)
	}
	if tk := ts[0]; tk.Command != "/usr/bin/php8.6 artisan schedule:run" || tk.Schedule != "minutely" || !tk.Enabled || !tk.Failed() || tk.Dir != "/home/blog/htdocs/blog.ch" {
		t.Errorf("%+v", tk)
	}
	// another PHP version: the command follows, and an off task stays off
	if us, _ := m.PHPUsers(context.Background(), "8.6"); len(us) != 1 {
		t.Errorf("php users %v", us)
	}
	if err := m.ChangePHP(context.Background(), "blog.ch", "8.6", "8.7"); err != nil {
		t.Fatal(err)
	}
	if ts, _ := m.List(context.Background(), "blog.ch"); ts[0].Command != "/usr/bin/php8.7 artisan schedule:run" {
		t.Errorf("%+v", ts)
	}
	r.On("systemctl is-enabled tuimgmt-task-blog.ch--scheduler.timer", sys.Result{Stdout: "disabled\n", ExitCode: 1})
	n := len(r.Calls())
	if err := m.Add(context.Background(), s, Laravel(s)); err != nil || strings.Contains(strings.Join(r.Calls()[n:], "\n"), "enable --now") {
		t.Errorf("an off task was turned on: %v %v", err, r.Calls()[n:])
	}
	if ts, _ := m.List(context.Background(), "other.ch"); len(ts) != 0 {
		t.Error("other site's tasks")
	}
	if err := m.RemoveSite(context.Background(), "blog.ch"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, Dir, "tuimgmt-task-blog.ch--scheduler.timer")); err == nil {
		t.Error("timer left")
	}
	if err := m.Add(context.Background(), sites.Site{Domain: "x.ch", User: "x"}, Task{Name: "a", Schedule: "daily", Command: "x"}); err == nil {
		t.Error("unmanaged site")
	}
}

func TestUnitsOfSimilarDomains(t *testing.T) {
	a, b := Task{Site: "my-shop.ch", Name: "x"}, Task{Site: "my.shop.ch", Name: "x"}
	if a.Unit() == b.Unit() {
		t.Error("two sites share", a.Unit())
	}
}
