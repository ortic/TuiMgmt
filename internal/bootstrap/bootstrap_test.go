package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tuimgmt/internal/fail2ban"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

func TestLatestPHP(t *testing.T) {
	out := `php7.4-fpm - server-side, HTML-embedded scripting language (FPM-CGI binary)
php8.10-fpm - x
php8.4-fpm - x
php8.5-fpm - x
php-fpm - meta
`
	if v := LatestPHP(out); v != "8.10" {
		t.Fatalf("got %q", v)
	}
	if v := LatestPHP(""); v != "" {
		t.Fatalf("got %q", v)
	}
}

func TestTemplates(t *testing.T) {
	j := string(fail2ban.Render(fail2ban.DefaultConfig([]int{22, 2222})))
	if !strings.Contains(j, "port    = 22,2222") || !strings.HasPrefix(j, Header) {
		t.Fatalf("jail:\n%s", j)
	}
	if d := string(nginxDefault(false)); strings.Contains(d, "[::]") || !strings.Contains(d, "return 444") {
		t.Fatalf("default without ipv6:\n%s", d)
	}
	if d := string(nginxDefault(true)); !strings.Contains(d, "listen [::]:443 ssl default_server;") {
		t.Fatalf("default with ipv6:\n%s", d)
	}
}

func TestNginxConfSkipsDuplicates(t *testing.T) {
	c := string(nginxConf("http {\n\tserver_tokens off; # comment\n\t# gzip_vary on;\n}\n"))
	if !strings.Contains(c, "# server_tokens: set in nginx.conf") || strings.Contains(c, "\nserver_tokens off;") {
		t.Errorf("server_tokens should be left out:\n%s", c)
	}
	if !strings.Contains(c, "\ngzip_vary on;") {
		t.Errorf("commented gzip_vary should be set:\n%s", c)
	}
}

func TestSteps(t *testing.T) {
	names := func(o Options) string {
		var n []string
		for _, s := range Steps(o) {
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}
	all := names(Options{PHP: true, Firewall: true, AutoUpdates: true})
	none := names(Options{})
	for _, want := range []string{"Install PHP", "ufw", "automatic"} {
		if !strings.Contains(all, want) || strings.Contains(none, want) {
			t.Errorf("%q: all=%s none=%s", want, all, none)
		}
	}
}

// testEnv runs the steps against a temp folder with a fake runner.
func testEnv(t *testing.T, root string, f *sys.FakeRunner) *Env {
	t.Helper()
	f.Default(sys.Result{})
	f.On("systemctl is-active nginx supervisor mariadb fail2ban",
		sys.Result{Stdout: "active\nactive\nactive\nactive\n"})
	return &Env{
		Runner:   f,
		Files:    sys.NewRealFiles(root, filepath.Join(root, "backups")),
		Paths:    sys.PathsUnder(filepath.Join(root, "tuimgmt")),
		OS:       sys.OSRelease{ID: "debian", VersionID: "13", VersionCodename: "trixie"},
		Version:  "test",
		SSHPorts: []int{22},
	}
}

func runAll(t *testing.T, e *Env, o Options) []Event {
	t.Helper()
	ch := make(chan Event, 1000)
	err := Run(context.Background(), e, o, ch)
	var evs []Event
	for ev := range ch {
		evs = append(evs, ev)
	}
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return evs
}

func changedSteps(evs []Event, o Options) []string {
	steps := Steps(o)
	var out []string
	for _, ev := range evs {
		if ev.Kind == StepDone && ev.Changed {
			out = append(out, steps[ev.Step].Name)
		}
	}
	return out
}

func TestRunIsIdempotent(t *testing.T) {
	root := t.TempDir()
	o := Options{MariaDB: true, Firewall: true, AutoUpdates: true, Email: "a@b.c"}

	f := &sys.FakeRunner{}
	// dpkg says nothing is installed.
	evs := runAll(t, testEnv(t, root, f), o)
	first := changedSteps(evs, o)
	for _, want := range []string{"Install packages", "Configure nginx", "Secure MariaDB", "Configure fail2ban", "Save state"} {
		if !strings.Contains(strings.Join(first, ","), want) {
			t.Errorf("first run should change %q, changed: %v", want, first)
		}
	}
	calls := strings.Join(f.Calls(), "\n")
	for _, want := range []string{"apt-get install", "nginx -t", "systemctl reload-or-restart nginx",
		"fail2ban-client --test", "ufw --force enable", "DROP DATABASE IF EXISTS test"} {
		if !strings.Contains(calls, want) {
			t.Errorf("first run lacks %q", want)
		}
	}
	for _, p := range []string{nginxConfPath, nginxDefaultPath, mariadbConfPath, fail2banJailPath, "/etc/apt/apt.conf.d/20auto-upgrades"} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			t.Errorf("%s not written: %v", p, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(root, nginxDefaultLink)); err != nil || target != nginxDefaultPath {
		t.Errorf("default site link: %q %v", target, err)
	}

	// Second run: everything installed, ufw active, nothing changes.
	f2 := &sys.FakeRunner{}
	var dpkg []string
	for _, p := range BasePackages(o) {
		dpkg = append(dpkg, p+" installed")
	}
	f2.On(sys.CommandLine("dpkg-query", append([]string{"-W", "-f=${Package} ${db:Status-Status}\n"}, BasePackages(o)...)...),
		sys.Result{Stdout: strings.Join(dpkg, "\n") + "\n"})
	f2.On("ufw status", sys.Result{Stdout: "Status: active\n"})
	e2 := testEnv(t, root, f2)
	if s, err := LoadState(e2.Files, e2.Paths.StateFile); err != nil || s.Email != "a@b.c" || s.SetupAt.IsZero() {
		t.Fatalf("state %+v %v", s, err)
	}
	evs = runAll(t, e2, o)
	if ch := changedSteps(evs, o); len(ch) != 0 {
		t.Errorf("second run changed: %v", ch)
	}
	calls = strings.Join(f2.Calls(), "\n")
	if strings.Contains(calls, "apt-get install") || strings.Contains(calls, "nginx -t") {
		t.Errorf("second run should not install or reload:\n%s", calls)
	}
}

func TestNginxRollback(t *testing.T) {
	root := t.TempDir()
	debianDefault := filepath.Join(root, nginxDebianLink)
	if err := os.MkdirAll(filepath.Dir(debianDefault), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/nginx/sites-available/default", debianDefault); err != nil {
		t.Fatal(err)
	}
	f := &sys.FakeRunner{}
	f.On("nginx -t", sys.Result{ExitCode: 1, Stderr: "duplicate directive"})
	e := testEnv(t, root, f)
	if _, err := stepNginx(context.Background(), e, Options{}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want nginx -t error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, nginxConfPath)); !os.IsNotExist(err) {
		t.Error("tuimgmt.conf should be rolled back")
	}
	if target, _ := os.Readlink(debianDefault); target != "/etc/nginx/sites-available/default" {
		t.Errorf("Debian's default site should be back, got %q", target)
	}
	if strings.Contains(strings.Join(f.Calls(), "\n"), "reload") {
		t.Error("must not reload after a failed test")
	}
}

// dpkg --configure -a may skip a package that must be reinstalled and still
// exit 0.
func TestAptUpdateReinstallsCutOffPackages(t *testing.T) {
	for _, code := range []int{0, 1} {
		f := &sys.FakeRunner{}
		e := testEnv(t, t.TempDir(), f)
		f.On("dpkg --audit", sys.Result{Stdout: "in a mess: galera-4\n"})
		f.On("dpkg --configure -a --force-confdef --force-confold", sys.Result{ExitCode: code})
		f.On(sys.CommandLine("dpkg-query", "-W", "-f=${db:Status-Eflag} ${binary:Package}\n"),
			sys.Result{Stdout: "ok bash\nreinstreq galera-4\n"})
		if _, err := stepAptUpdate(context.Background(), e, Options{}); err != nil {
			t.Fatal(err)
		}
		calls := strings.Join(f.Calls(), "\n")
		if !strings.Contains(calls, "--reinstall") || !strings.Contains(calls, " galera-4") {
			t.Errorf("dpkg exit %d: not installed again:\n%s", code, calls)
		}
	}
}

func TestRunWithoutMariaDB(t *testing.T) {
	root := t.TempDir()
	o := Options{Firewall: true}
	f := &sys.FakeRunner{}
	e := testEnv(t, root, f)
	f.On("systemctl is-active nginx supervisor fail2ban", sys.Result{Stdout: "active\nactive\nactive\n"})
	runAll(t, e, o)
	calls := strings.Join(f.Calls(), "\n")
	if strings.Contains(calls, "mariadb") {
		t.Errorf("MariaDB touched without MariaDB:\n%s", calls)
	}
	if _, err := os.Stat(filepath.Join(root, mariadbConfPath)); err == nil {
		t.Error("MariaDB config written")
	}
	st, err := LoadState(e.Files, e.Paths.StateFile)
	if err != nil || !st.NoMariaDB {
		t.Fatalf("state should say no MariaDB: %+v %v", st, err)
	}
	// A later setup keeps it out, unless MariaDB is there.
	if Detected(f, e.Files, e.Paths.StateFile).MariaDB {
		t.Error("Detected: MariaDB on")
	}
	os.MkdirAll(filepath.Join(root, "usr/sbin"), 0o755)
	os.WriteFile(filepath.Join(root, "usr/sbin/mariadbd"), nil, 0o755)
	if !Detected(f, e.Files, e.Paths.StateFile).MariaDB {
		t.Error("Detected: installed MariaDB off")
	}
	// Installing it later (Settings) clears the flag.
	e.Log = nil // Run's channel is closed
	if err := InstallMariaDB(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if st, _ := LoadState(e.Files, e.Paths.StateFile); st.NoMariaDB {
		t.Error("no_mariadb still set after InstallMariaDB")
	}
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "DROP DATABASE IF EXISTS test") {
		t.Error("InstallMariaDB didn't secure MariaDB")
	}
}

func TestMySQLOptions(t *testing.T) {
	o := Options{MariaDB: true, MySQL: true}
	if p := strings.Join(BasePackages(o), " "); !strings.Contains(p, "mysql-server") || strings.Contains(p, "mariadb") {
		t.Fatal(p)
	}
	if s := strings.Join(Services(o), " "); !strings.Contains(s, "mysql") || strings.Contains(s, "mariadb") {
		t.Fatal(s)
	}
	if !slices.ContainsFunc(Steps(o), func(s Step) bool { return s.Name == "Secure MySQL" }) {
		t.Fatal("no Secure MySQL step")
	}
	root := t.TempDir()
	f := sys.NewRealFiles(root, "")
	ubuntu, debian := sys.OSRelease{ID: "ubuntu"}, sys.OSRelease{ID: "debian", PrettyName: "Debian 13"}
	if CheckDB(debian, f, mariadb.MySQL) == nil || CheckDB(ubuntu, f, mariadb.MySQL) != nil || CheckDB(debian, f, mariadb.MariaDB) != nil {
		t.Fatal("MySQL only on Ubuntu")
	}
	f.WriteFile(mariadb.MariaDB.Server, nil, 0o755)
	if err := CheckDB(ubuntu, f, mariadb.MySQL); err == nil || !strings.Contains(err.Error(), "MariaDB is installed") {
		t.Fatal("MySQL next to MariaDB:", err)
	}
	if d := Detected(&sys.FakeRunner{}, f, "/none"); !d.MariaDB || d.MySQL {
		t.Fatalf("%+v", d)
	}
}

// MySQL whose my.cnf leads to MariaDB's file gets its own back, but only when
// MySQL accepts it; a server that is fine isn't touched or restarted.
func TestMySQLOwnConf(t *testing.T) {
	validate := sys.CommandLine("runuser", "-u", "mysql", "--", mariadb.MySQL.Server, "--defaults-file="+mysqlCnf, "--validate-config")
	set := sys.CommandLine("update-alternatives", "--set", "my.cnf", mysqlCnf)
	run := func(target string, code int) (string, error) {
		f := sys.NewRealFiles(t.TempDir(), t.TempDir())
		f.WriteFile(mariadb.MySQL.Server, nil, 0o755)
		f.WriteFile(mysqlCnf, nil, 0o644)
		f.WriteFile(mariadb.MySQL.ConfPath, []byte(mariadb.MySQL.Conf(Header)), 0o644)
		if _, err := f.Symlink(target, myCnfLink); err != nil {
			t.Fatal(err)
		}
		r := &sys.FakeRunner{}
		r.Default(sys.Result{})
		r.On(validate, sys.Result{ExitCode: code})
		_, err := stepMariaDB(context.Background(), &Env{Runner: r, Files: f}, Options{MariaDB: true, MySQL: true})
		return strings.Join(r.Calls(), "\n"), err
	}
	calls, err := run(mariadbCnf, 0)
	v, s, re := strings.Index(calls, validate), strings.Index(calls, set), strings.Index(calls, "systemctl reset-failed mysql\nsystemctl restart mysql")
	if err != nil || v < 0 || s < v || re < s {
		t.Errorf("validate, set, restart: %v\n%s", err, calls)
	}
	if calls, err = run(mariadbCnf, 1); err == nil || strings.Contains(calls, set) || strings.Contains(calls, "systemctl") {
		t.Errorf("settings MySQL refuses: %v\n%s", err, calls)
	}
	if calls, err = run(mysqlCnf, 0); err != nil || strings.Contains(calls, set) || strings.Contains(calls, "restart") {
		t.Errorf("nothing to do: %v\n%s", err, calls)
	}
}

func TestAuditRotateConf(t *testing.T) {
	c := string(auditRotateConf("/var/log/tuimgmt.log"))
	for _, want := range []string{Header, "/var/log/tuimgmt.log {", "monthly", "rotate 12", "compress", "create 0600 root root"} {
		if !strings.Contains(c, want) {
			t.Errorf("%q missing in:\n%s", want, c)
		}
	}
	names := []string{}
	for _, s := range Steps(Options{}) {
		names = append(names, s.Name)
	}
	if !slices.Contains(names, "Rotate the audit log") {
		t.Errorf("no step for it: %v", names)
	}
}

// A package that came as a dependency must not go when apt cleans up.
func TestInstalledPackagesAreKept(t *testing.T) {
	f := &sys.FakeRunner{}
	f.On(sys.CommandLine("dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n", "nginx", "supervisor"),
		sys.Result{Stdout: "nginx installed\nsupervisor installed\n"})
	f.On("apt-mark showauto nginx supervisor", sys.Result{Stdout: "supervisor\n"})
	f.On("apt-mark manual supervisor", sys.Result{})
	changed, err := installMissing(context.Background(), &Env{Runner: f}, []string{"nginx", "supervisor"})
	if err != nil || !changed {
		t.Fatalf("changed %t, err %v, calls %v", changed, err, f.Calls())
	}
}
