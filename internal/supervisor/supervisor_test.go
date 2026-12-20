package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/sys"
)

func TestRenderAndParse(t *testing.T) {
	p := Program{Name: "shop", Command: "/home/shop/app/server --x=50%", Directory: "/home/shop/app", User: "shop", Port: 8001, Managed: true}
	b, err := Render(p, [][2]string{{"PORT", "8001"}, {"DB", `pa"ss%`}}, true)
	if err != nil {
		t.Fatal(err)
	}
	c := string(b)
	for _, want := range []string{"[program:shop]", "command=/home/shop/app/server --x=50%%", `environment=PORT="8001",DB='pa"ss%%'`, "autostart=true", "stderr_logfile=/var/log/supervisor/shop.err.log"} {
		if !strings.Contains(c, want) {
			t.Errorf("lacks %q:\n%s", want, c)
		}
	}
	got := ParseConf("/x.conf", c)
	if len(got) != 1 || !got[0].Managed || got[0].Port != 8001 {
		t.Fatalf("%+v", got)
	}
	un := ParseConf("/y.conf", "[program:a]\ncommand=/bin/a\nuser=bob\n[program:b]\ncommand=/bin/b\n[group:g]\nprograms=a,b\n")
	if len(un) != 2 || un[0].Command != "/bin/a" || un[0].User != "bob" || un[1].Name != "b" || un[0].Managed {
		t.Fatalf("%+v", un)
	}
	if _, err := Render(Program{Name: "x;y", Command: "a", User: "shop"}, nil, true); err == nil {
		t.Fatal("bad name must fail")
	}
	if _, err := Render(p, [][2]string{{"A", "x\ny"}}, true); err == nil {
		t.Fatal("newline in env must fail")
	}
}

func TestParseEnvFile(t *testing.T) {
	env, err := ParseEnvFile("# c\nexport A=1\nB=\"x y\"\nC='z'\n\nD=\n")
	if err != nil || len(env) != 4 || env[1][1] != "x y" || env[2][1] != "z" || env[3][1] != "" {
		t.Fatalf("%v %v", env, err)
	}
	if _, err := ParseEnvFile("no equals\n"); err == nil {
		t.Fatal("want error")
	}
}

func TestParseStatus(t *testing.T) {
	st := ParseStatus(`shop                             RUNNING   pid 1234, uptime 0:01:02
worker:worker_00                 RUNNING   pid 1240, uptime 1 day, 2:00:00
worker:worker_01                 FATAL     Exited too quickly (process log may have details)
blog                             STOPPED   Dec 16 01:00 AM
`)
	if len(st) != 4 || st[0].PID != 1234 || st[0].Uptime != "0:01:02" || st[1].Group != "worker" || st[2].State != "FATAL" || !strings.Contains(st[2].Detail, "too quickly") {
		t.Fatalf("%+v", st)
	}
}

func deployEnv(t *testing.T, healthy bool) (*Manager, *sys.FakeRunner, Program, string) {
	t.Helper()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc/supervisor/conf.d"), 0o755)
	os.MkdirAll(filepath.Join(root, "home/shop/app"), 0o755)
	os.WriteFile(filepath.Join(root, "home/shop/app/server"), []byte("old"), 0o755)
	os.WriteFile(filepath.Join(root, "tmp-server"), []byte("new"), 0o755)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("supervisorctl -c /etc/supervisor/supervisord.conf status", sys.Result{Stdout: "shop RUNNING pid 1, uptime 0:00:03\n"})
	m := &Manager{R: f, F: sys.NewRealFiles(root, ""), Dir: "/etc/supervisor/conf.d", Wait: time.Second,
		HTTPGet: func(context.Context, string) (int, error) {
			if healthy {
				return 200, nil
			}
			return 502, nil
		}}
	p := Program{Name: "shop", Command: "/home/shop/app/server", User: "shop", Port: 8001, Health: "/health", Binary: "/home/shop/app/server", Managed: true}
	if _, err := m.Apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return m, f, p, root
}

func TestDeploy(t *testing.T) {
	m, f, p, _ := deployEnv(t, true)
	if err := m.Deploy(context.Background(), p, "/tmp-server"); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	for _, want := range []string{"runuser -u shop -- sh -c",
		"sh /home/shop/app/server.new /home/shop/app/server /home/shop/app/server.prev stdin",
		"supervisorctl -c /etc/supervisor/supervisord.conf restart 'shop:*'"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q:\n%s", want, calls)
		}
	}
	if got := f.Stdins(); len(got) == 0 || got[len(got)-1] == "" {
		t.Error("the new binary should go to the user over stdin")
	}
	if err := m.Deploy(context.Background(), p, "/nope"); err == nil {
		t.Fatal("missing file must fail")
	}
}

func TestDeployRollsBack(t *testing.T) {
	m, f, p, _ := deployEnv(t, false)
	err := m.Deploy(context.Background(), p, "/tmp-server")
	if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("want rollback, got %v", err)
	}
	if !strings.Contains(strings.Join(f.Calls(), "\n"), `runuser -u shop -- sh -c 'mv -f -- "$1" "$2"' sh /home/shop/app/server.prev /home/shop/app/server`) {
		t.Fatal("previous binary not restored")
	}
}

func TestStatusExitCode3(t *testing.T) {
	f := &sys.FakeRunner{}
	f.On("supervisorctl -c /etc/supervisor/supervisord.conf status", sys.Result{ExitCode: 3, Stdout: "a STOPPED Dec 16\n"})
	m := &Manager{R: f}
	st, err := m.Status(context.Background())
	if err != nil || st["a"][0].State != "STOPPED" {
		t.Fatalf("%v %v", st, err)
	}
	f2 := &sys.FakeRunner{}
	f2.On("supervisorctl -c /etc/supervisor/supervisord.conf status", sys.Result{ExitCode: 4, Stdout: "unix:///var/run/supervisor.sock no such file"})
	var ee *sys.ExitError
	if _, err := (&Manager{R: f2}).Status(context.Background()); !errors.As(err, &ee) {
		t.Fatalf("want exit error, got %v", err)
	}
}

func TestRequiresAndStopWait(t *testing.T) {
	p := Program{Name: "a", Command: "/usr/bin/node /x/server.js", User: "u", Requires: "/x/server.js", StopWait: 90}
	b, err := Render(p, nil, false)
	if err != nil || !strings.Contains(string(b), "stopwaitsecs=90\n") || p.Needs() != "/x/server.js" {
		t.Fatalf("%v\n%s", err, b)
	}
	if b, _ := Render(Program{Name: "a", Command: "/a", User: "u"}, nil, true); !strings.Contains(string(b), "stopwaitsecs=15\n") {
		t.Errorf("default stop wait:\n%s", b)
	}
	if err := (Program{Name: "a", Command: "/a", User: "u", Port: 8000, Numprocs: 2}).Validate(); err == nil {
		t.Error("port with 2 processes accepted")
	}
}

func TestDeployDataAndRollback(t *testing.T) {
	m, f, p, root := deployEnv(t, true)
	if err := m.DeployData(context.Background(), p, nil); err == nil {
		t.Fatal("empty binary accepted")
	}
	if err := m.DeployData(context.Background(), p, []byte("\x7fELF new")); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "/home/shop/app/server.prev stdin") {
		t.Errorf("calls:\n%s", calls)
	}
	if got := f.Stdins(); len(got) == 0 || got[len(got)-1] != "\x7fELF new" {
		t.Errorf("stdin %q", got)
	}
	if err := m.Rollback(context.Background(), p); err == nil {
		t.Error("rollback without .prev should fail")
	}
	os.WriteFile(filepath.Join(root, p.Binary+".prev"), []byte("old"), 0o755)
	if err := m.Rollback(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if calls := strings.Join(f.Calls(), "\n"); !strings.Contains(calls, `mv -f -- "$2" "$1"`) || !strings.Contains(calls, "supervisorctl -c /etc/supervisor/supervisord.conf restart") {
		t.Errorf("calls:\n%s", calls)
	}
}

func TestEnvValue(t *testing.T) {
	for in, want := range map[string]string{
		"a #b":   `"a %(program_name).0s#b"`,
		"a;b":    `"a;b"`,
		`a"b`:    `'a"b'`,
		`c:\d\n`: `"c:\d\n"`,
		"50%":    `"50%%"`,
	} {
		if got, err := envValue(in); err != nil || got != want {
			t.Errorf("%q: %s %v", in, got, err)
		}
	}
	for _, in := range []string{`"a"`, `a'`, `a'b"c`} {
		if got, err := envValue(in); err == nil {
			t.Errorf("%q can't be written, got %s", in, got)
		}
	}
}
