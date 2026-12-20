package postgres

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

// asPostgres is the command line of a query as the postgres user.
func asPostgres(sql string) string {
	return sys.CommandLine("runuser", psql("-At", "-F", "\t", "-c", sql)...)
}

func fake(t *testing.T) (*Manager, *sys.FakeRunner, string) {
	t.Helper()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	root := t.TempDir()
	return NewManager(r, sys.NewRealFiles(root, "")), r, root
}

func TestValidName(t *testing.T) {
	for _, s := range []string{"a", "shop_ch", "_x", "a1", strings.Repeat("a", 63)} {
		if err := ValidName(s); err != nil {
			t.Errorf("%q refused: %v", s, err)
		}
	}
	for _, s := range []string{"", "postgres", "pg_catalog", "pg_", "1a", "A", "a-b", "a.b", "a b", `a"b`, "a'b", "a;b", "a\nb", "a\n", strings.Repeat("a", 64), "ä"} {
		if ValidName(s) == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestQuoting(t *testing.T) {
	if got := ident(`a"b`); got != `"a""b"` {
		t.Error(got)
	}
	if got := lit(`a'b''`); got != `'a''b'''''` {
		t.Error(got)
	}
}

func TestInstalledAndInstall(t *testing.T) {
	m, r, root := fake(t)
	if m.Installed() {
		t.Error("installed on an empty system")
	}
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(Marker)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, Marker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !m.Installed() {
		t.Error("not installed with " + Marker)
	}
	var log []string
	m.Log = func(s string) { log = append(log, s) }
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{sys.CommandLine("apt-get", "install", "-y", "-q", "postgresql"), sys.CommandLine("systemctl", "enable", "--now", "postgresql")}
	if got := r.Calls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls: %q", got)
	}
	if len(log) != 2 {
		t.Errorf("log: %q", log)
	}
}

func TestInstallStopsWhenAptFails(t *testing.T) {
	r := &sys.FakeRunner{}
	r.On(sys.CommandLine("apt-get", "install", "-y", "-q", "postgresql"), sys.Result{ExitCode: 100, Stderr: "E: broken"})
	m := NewManager(r, sys.NewRealFiles(t.TempDir(), ""))
	if err := m.Install(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if len(r.Calls()) != 1 {
		t.Errorf("went on after apt failed: %q", r.Calls())
	}
}

func TestVersion(t *testing.T) {
	r := &sys.FakeRunner{}
	m := NewManager(r, sys.NewRealFiles(t.TempDir(), ""))
	if v := m.Version(context.Background()); v != "" { // psql fails: no version, no panic
		t.Errorf("version %q", v)
	}
	r.On(asPostgres("SHOW server_version"), sys.Result{Stdout: "17.6 (Debian 17.6-0+deb13u1)\n"})
	if v := m.Version(context.Background()); v != "17.6" {
		t.Errorf("version %q", v)
	}
	r.On(asPostgres("SHOW server_version"), sys.Result{Stdout: "\n"})
	if v := m.Version(context.Background()); v != "" {
		t.Errorf("version %q", v)
	}
}

func TestDatabases(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{Stdout: "shop\tshop\t8123456\nblog\tblog\tx\nbroken line\n\n"})
	m := NewManager(r, sys.NewRealFiles(t.TempDir(), ""))
	dbs, err := m.Databases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(dbs) != 2 || dbs[0] != (DB{Name: "shop", Owner: "shop", Size: 8123456}) || dbs[1] != (DB{Name: "blog", Owner: "blog"}) {
		t.Errorf("%+v", dbs)
	}
	// as postgres, from /, without ~/.psqlrc, and only reading
	c := r.Calls()[0]
	for _, want := range []string{"runuser -u postgres -- env -C / psql -X", "ON_ERROR_STOP=1", "NOT datistemplate"} {
		if !strings.Contains(c, want) {
			t.Errorf("missing %q in %s", want, c)
		}
	}

	r2 := &sys.FakeRunner{} // psql fails
	if _, err := NewManager(r2, sys.NewRealFiles(t.TempDir(), "")).Databases(context.Background()); err == nil {
		t.Error("no error when psql fails")
	}
}

func TestSetupForSiteErrors(t *testing.T) {
	// the check for an existing role fails: nothing is made
	r := &sys.FakeRunner{}
	m := NewManager(r, sys.NewRealFiles(t.TempDir(), ""))
	if _, err := m.SetupForSite(context.Background(), "shop"); err == nil {
		t.Error("no error")
	}
	if len(r.Stdins()) != 0 {
		t.Errorf("SQL run: %q", r.Stdins())
	}
	// a refused name never reaches psql
	for _, bad := range []string{`x"; DROP DATABASE other; --`, "postgres", "x\ny"} {
		m, r, _ := fake(t)
		if _, err := m.SetupForSite(context.Background(), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
		if err := m.DropForSite(context.Background(), bad); err == nil {
			t.Errorf("drop %q accepted", bad)
		}
		if err := m.Restore(context.Background(), bad, "/x.sql"); err == nil {
			t.Errorf("restore into %q accepted", bad)
		}
		if len(r.Calls()) != 0 {
			t.Errorf("%q: commands run: %q", bad, r.Calls())
		}
	}
}

func TestSetupLogHasNoPassword(t *testing.T) {
	m, _, _ := fake(t)
	var log []string
	m.Log = func(s string) { log = append(log, s) }
	pw, err := m.SetupForSite(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	l := strings.Join(log, "\n")
	if pw == "" || strings.Contains(l, pw) {
		t.Errorf("password in the log: %s", l)
	}
	if !strings.Contains(l, "CREATE ROLE shop LOGIN PASSWORD '…'") {
		t.Errorf("log: %s", l)
	}
}

func TestDropForSite(t *testing.T) {
	m, r, _ := fake(t)
	if err := m.DropForSite(context.Background(), "shop_ch"); err != nil {
		t.Fatal(err)
	}
	in := r.Stdins()
	if len(in) != 1 || in[0] != "DROP DATABASE IF EXISTS \"shop_ch\" WITH (FORCE);\nDROP ROLE IF EXISTS \"shop_ch\";\n" {
		t.Errorf("%q", in)
	}
	if c := r.Calls(); len(c) != 1 || strings.Contains(c[0], "shop_ch") || !strings.HasPrefix(c[0], "runuser -u postgres") {
		t.Errorf("calls: %q", c)
	}
}

func TestDatabaseURLEscapes(t *testing.T) {
	if u := DatabaseURL("shop", "p@ss:w/rd?#", "shop"); u != "postgres://shop:p%40ss%3Aw%2Frd%3F%23@127.0.0.1:5432/shop" {
		t.Error(u)
	}
}

func TestDumpScript(t *testing.T) {
	// the database name and the target are arguments, never part of the script
	for _, want := range []string{"set -o pipefail", "umask 077", "runuser -u postgres", "--no-owner", "--no-privileges", `-- "$1"`, `gzip > "$2"`} {
		if !strings.Contains(DumpScript, want) {
			t.Errorf("DumpScript lacks %q", want)
		}
	}
}

// dump makes a file below the manager's root and returns its path as the manager sees it.
func dump(t *testing.T, root, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return "/" + name
}

func TestRestore(t *testing.T) {
	for _, tc := range []struct{ file, cat string }{{"d.sql.gz", "gunzip -c -- "}, {"d.sql", "cat -- "}} {
		m, r, root := fake(t)
		var log []string
		m.Log = func(s string) { log = append(log, s) }
		file := dump(t, root, tc.file)
		if err := m.Restore(context.Background(), "shop", file); err != nil {
			t.Fatal(err)
		}
		calls, in := r.Calls(), r.Stdins()
		if len(calls) != 3 || len(in) != 3 {
			t.Fatalf("calls %q", calls)
		}
		// 1. a temporary login that is only a member of the site's role
		mm := regexp.MustCompile(`^CREATE ROLE "(tuimgmt_restore_[a-z0-9]+)" LOGIN NOSUPERUSER PASSWORD '([^']+)' VALID UNTIL '[0-9: +-]+' IN ROLE "shop";\n$`).FindStringSubmatch(in[0])
		if mm == nil {
			t.Fatalf("create: %q", in[0])
		}
		tmp, pw := mm[1], mm[2]
		// 2. the dump is loaded by that login over TCP, as nobody, not as postgres
		load := calls[1]
		for _, want := range []string{"bash -c", tc.cat, `SET ROLE "%s"`, "runuser -u nobody", "-h 127.0.0.1", `-U "$3"`, `-d "$2"`, "ON_ERROR_STOP=1", " restore " + file + " shop " + tmp} {
			if !strings.Contains(load, want) {
				t.Errorf("load lacks %q: %s", want, load)
			}
		}
		if strings.Contains(load, "runuser -u postgres") {
			t.Errorf("the dump is loaded as postgres: %s", load)
		}
		if in[1] != pw+"\n" {
			t.Errorf("the password isn't what the load reads from stdin: %q", in[1])
		}
		// 3. the login goes, what it made belongs to the site
		if want := "\\connect \"shop\"\nREASSIGN OWNED BY \"" + tmp + "\" TO \"shop\"; DROP OWNED BY \"" + tmp + "\"; DROP ROLE \"" + tmp + "\";\n"; in[2] != want {
			t.Errorf("drop: %q", in[2])
		}
		// the password is on no command line and in no log
		if all := strings.Join(calls, "\n") + strings.Join(log, "\n"); strings.Contains(all, pw) {
			t.Errorf("password on a command line or in the log: %s", all)
		}
	}
}

func TestRestoreDropsTheRoleWhenTheLoadFails(t *testing.T) {
	r := &failLoad{}
	r.Default(sys.Result{})
	root := t.TempDir()
	m := NewManager(r, sys.NewRealFiles(root, ""))
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel // the user gives up during the load
	err := m.Restore(ctx, "shop", dump(t, root, "d.sql"))
	if err == nil || !strings.Contains(err.Error(), "load failed") {
		t.Fatalf("err = %v", err)
	}
	in := r.Stdins()
	if len(in) != 3 || !strings.Contains(in[2], "DROP ROLE \"tuimgmt_restore_") {
		t.Fatalf("the temporary role stays: %q", in)
	}
	if r.dropCtxErr != nil {
		t.Errorf("the role is dropped with the cancelled context: %v", r.dropCtxErr)
	}
}

// failLoad fails the bash command (the load) and cancels the context then.
type failLoad struct {
	sys.FakeRunner
	cancel     func()
	n          int
	dropCtxErr error
}

func (f *failLoad) ExecStdin(ctx context.Context, stdin, name string, args ...string) (sys.Result, error) {
	f.n++
	res, err := f.FakeRunner.ExecStdin(ctx, stdin, name, args...)
	if name == "bash" {
		f.cancel()
		return res, &sys.ExitError{Cmd: "bash", Result: sys.Result{ExitCode: 3, Stderr: "load failed"}}
	}
	if f.n == 3 {
		f.dropCtxErr = ctx.Err()
	}
	return res, err
}

func TestRestoreStopsWhenTheRoleCantBeMade(t *testing.T) {
	r := &sys.FakeRunner{} // every command fails
	root := t.TempDir()
	m := NewManager(r, sys.NewRealFiles(root, ""))
	if err := m.Restore(context.Background(), "shop", dump(t, root, "d.sql")); err == nil {
		t.Fatal("no error")
	}
	if c := r.Calls(); len(c) != 1 {
		t.Errorf("went on without the role: %q", c)
	}
}

func TestRestoreRefusesFiles(t *testing.T) {
	m, r, root := fake(t)
	dump(t, root, "d.txt")
	dump(t, root, "d.sql.bz2")
	for _, f := range []string{"", "d.sql", "./d.sql", "../d.sql", "/missing.sql", "/d.txt", "/d.sql.bz2", "/d.sql\n", "/d\x00.sql", "-f/x.sql"} {
		if err := m.Restore(context.Background(), "shop", f); err == nil {
			t.Errorf("%q accepted", f)
		}
	}
	if len(r.Calls()) != 0 {
		t.Errorf("commands run: %q", r.Calls())
	}
}
