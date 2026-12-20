package backup

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

func resticLine(args ...string) string {
	return sys.CommandLine("sh", append([]string{"-c", resticScript, "restic"}, args...)...)
}

func TestParseRestic(t *testing.T) {
	good := []struct{ repo, id, key string }{
		{"/srv/restic", "", ""},
		{"sftp:bkp@backup.example.com:/srv/restic", "", ""},
		{"s3:https://s3.eu-central-1.amazonaws.com/my-bucket/web1", "AKIAXX", "se/cr+et"},
		{"s3:s3.example.com/bucket", "id", "key"},
		{"rest:https://user:pw@backup.example.com:8000/web1", "", ""},
	}
	for _, g := range good {
		if _, err := ParseRestic(g.repo, 0, g.id, g.key); err != nil {
			t.Errorf("%q: %v", g.repo, err)
		}
	}
	for _, bad := range []string{"", "relative", "/", "/var/backups/tuimgmt/sites/x", "/srv/../etc", "/srv/a b", "/srv/x;id", "/srv/x|y", "/srv/'x", "sftp:-oProxyCommand=id@h:/x", "sftp:host:/x",
		"rest:ftp://h/x", "rest:https://-h/x", "local:/x", "/srv/$(id)"} {
		if _, err := ParseRestic(bad, 0, "id", "key"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := ParseRestic("s3:https://h/b", 0, "", ""); err == nil {
		t.Error("s3 without keys accepted")
	}
	r, _ := ParseRestic("rest:https://user:pw@backup.example.com/web1", 0, "", "")
	if d := r.Display(); strings.Contains(d, "pw") || !strings.Contains(d, "user@backup.example.com") {
		t.Errorf("display %q", d)
	}
}

func TestResticSet(t *testing.T) {
	m, r, root := fixture(t)
	rp, err := ParseRestic("s3:https://s3.example.com/bucket/web1", 0, "AKIA", "it's+secret")
	if err != nil {
		t.Fatal(err)
	}
	r.On(resticLine("cat", "config"), sys.Result{ExitCode: 1})
	if err := m.ResticSet(context.Background(), rp); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	if !strings.Contains(calls, "restic init") || strings.Contains(calls, "secret") || strings.Contains(calls, "AKIA") {
		t.Errorf("calls:\n%s", calls)
	}
	env, _ := os.ReadFile(filepath.Join(root, ResticEnv))
	for _, want := range []string{"RESTIC_REPOSITORY='s3:https://s3.example.com/bucket/web1'", "AWS_SECRET_ACCESS_KEY='it'\\''s+secret'", "RESTIC_PASSWORD_FILE=" + ResticPass} {
		if !strings.Contains(string(env), want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	for _, f := range []string{ResticEnv, ResticPass} {
		if st, err := os.Stat(filepath.Join(root, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, st.Mode(), err)
		}
	}
	pw, _ := m.ResticPassword()
	if len(pw) < 40 {
		t.Errorf("password %q", pw)
	}
	// set again: the password stays, the repository isn't made again
	r2 := &sys.FakeRunner{}
	r2.Default(sys.Result{})
	m.R = r2
	if err := m.ResticSet(context.Background(), rp); err != nil {
		t.Fatal(err)
	}
	if p2, _ := m.ResticPassword(); p2 != pw {
		t.Error("password changed")
	}
	if strings.Contains(strings.Join(r2.Calls(), "\n"), "restic init") {
		t.Error("init although the repository is there")
	}
}

func TestResticSetFailKeepsOld(t *testing.T) {
	m, r, root := fixture(t)
	old := "RESTIC_REPOSITORY='/srv/old'\n"
	os.MkdirAll(filepath.Join(root, "/etc/tuimgmt"), 0o700)
	os.WriteFile(filepath.Join(root, ResticEnv), []byte(old), 0o600)
	r.On(resticLine("cat", "config"), sys.Result{ExitCode: 1})
	r.On(resticLine("init"), sys.Result{ExitCode: 1, Stderr: "config file already exists"})
	rp, _ := ParseRestic("/srv/new", 0, "", "")
	if err := m.ResticSet(context.Background(), rp); err == nil {
		t.Fatal("no error")
	}
	if b, _ := os.ReadFile(filepath.Join(root, ResticEnv)); string(b) != old {
		t.Errorf("env now %q", b)
	}
}

func streamLine(args ...string) string {
	return sys.CommandLine("bash", append([]string{"-c", resticStreamScript, "restic"}, args...)...)
}

func TestResticSync(t *testing.T) {
	m, r, _ := fixture(t)
	m.Now = func() time.Time { return time.Date(2026, 12, 17, 3, 30, 5, 0, time.Local) }
	shop := sites.Site{Domain: "shop.ch", User: "shop", Type: sites.Proxy, DB: "shop_ch", Managed: true}
	blog := sites.Site{Domain: "blog.ch", User: "blog", Type: sites.Static, PG: "blog_ch", Managed: true}
	r.On(streamLine("files", "blog", "/home/blog/htdocs", "blog.ch", "blog.ch.files.tar", "2026-12-17 03:30:05"), sys.Result{ExitCode: 1, Stderr: "tar failed"})
	err := m.ResticSync(context.Background(), []sites.Site{shop, blog}, 3)
	if err == nil || !strings.Contains(err.Error(), "blog.ch: files") {
		t.Fatalf("error: %v", err)
	}
	calls := r.Calls()
	for _, want := range []string{
		streamLine("files", "shop", "/home/shop/htdocs", "shop.ch", "shop.ch.files.tar", "2026-12-17 03:30:05"),
		streamLine("mariadb", "shop_ch", "mariadb-dump", "", "shop.ch.mariadb.sql", "2026-12-17 03:30:05"),
		resticLine("forget", "--tag", "tuimgmt-site", "--tag", "tuimgmt", "--host", "tuimgmt", "--group-by", "host,paths", "--prune", "--quiet", "--keep-last", "3", "--keep-daily", "7", "--keep-weekly", "8", "--keep-monthly", "12"),
	} {
		if !slices.Contains(calls, want) {
			t.Errorf("missing %s in\n%s", want, strings.Join(calls, "\n"))
		}
	}
	// a failed site stops its own streams, not the others' nor the forget
	if slices.Contains(calls, streamLine("pg", "blog_ch", "", "", "blog.ch.pg.sql", "2026-12-17 03:30:05")) {
		t.Error("dumped the database of a site whose files failed")
	}
}

func TestResticBackupsFetchSite(t *testing.T) {
	m, r, root := fixture(t)
	t1 := time.Date(2026, 12, 16, 3, 30, 0, 0, time.Local)
	t2 := time.Date(2026, 12, 17, 3, 30, 0, 0, time.Local)
	snaps := []Snapshot{
		{ID: "aaaa0001", Time: t1, Paths: []string{"/shop.ch.files.tar"}, Tags: []string{"tuimgmt-site"}},
		{ID: "aaaa0002", Time: t1, Paths: []string{"/shop.ch.mariadb.sql"}, Tags: []string{"tuimgmt-site"}},
		{ID: "aaaa0003", Time: t2, Paths: []string{"/shop.ch.files.tar"}, Tags: []string{"tuimgmt-site"}},
		{ID: "aaaa0004", Time: t2, Paths: []string{"/blog.ch.files.tar"}, Tags: []string{"tuimgmt-site"}},
		{ID: "aaaa0005", Time: t2, Paths: []string{"/../x.files.tar"}, Tags: []string{"tuimgmt-site"}},
		{ID: "aaaa0006", Time: t2, Paths: []string{"/var/backups/tuimgmt/sites"}, Tags: []string{"tuimgmt"}},
	}
	js, _ := json.Marshal(snaps)
	r.On(resticLine("snapshots", "--json", "--tag", "tuimgmt-site"), sys.Result{Stdout: string(js)})
	list, err := m.ResticBackups(context.Background(), "")
	if err != nil || len(list) != 3 {
		t.Fatalf("%+v %v", list, err)
	}
	if list[0].Site != "blog.ch" || list[1].Stamp != "20261217-033000" || list[2].Parts[DBName] != "aaaa0002" || list[2].Parts[FilesName] != "aaaa0001" {
		t.Errorf("%+v", list)
	}
	for _, bad := range [][2]string{{"../etc", "20261216-033000"}, {"shop.ch", "x"}, {"shop.ch", "20261215-033000"}} {
		if _, err := m.ResticFetchSite(context.Background(), bad[0], bad[1]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	// the fake dump writes nothing: make the files the real one would
	tmp := filepath.Join(root, Root, "shop.ch", "20261216-033000"+partial)
	r.On(sys.CommandLine("mv", "-T", "--", path.Join(Root, "shop.ch", "20261216-033000.partial"), path.Join(Root, "shop.ch", "20261216-033000")), sys.Result{})
	os.MkdirAll(tmp, 0o700)
	mkBackup(root, "shop.ch", "20261216-033000", true) // what mv would leave
	b, err := m.ResticFetchSite(context.Background(), "shop.ch", "20261216-033000")
	if err != nil || b.Files == "" || b.DB == "" {
		t.Fatalf("%+v %v", b, err)
	}
	// it was there already, so nothing was dumped; take it away and fetch
	os.RemoveAll(filepath.Join(root, Root, "shop.ch", "20261216-033000"))
	r2 := &sys.FakeRunner{}
	r2.Default(sys.Result{})
	r2.On(resticLine("snapshots", "--json", "--tag", "tuimgmt-site"), sys.Result{Stdout: string(js)})
	m.R = r2
	_, err = m.ResticFetchSite(context.Background(), "shop.ch", "20261216-033000")
	calls := r2.Calls()
	dump := func(id, name, file string) string {
		return sys.CommandLine("bash", "-c", resticDumpScript, "restic", id, name, path.Join(tmp[len(root):], file))
	}
	for _, want := range []string{dump("aaaa0001", "/shop.ch.files.tar", FilesName), dump("aaaa0002", "/shop.ch.mariadb.sql", DBName)} {
		if !slices.Contains(calls, want) {
			t.Errorf("missing %s in\n%s", want, strings.Join(calls, "\n"))
		}
	}
	if err == nil { // the fake mv moved nothing, so Get can't find it
		t.Error("no error although the backup isn't there")
	}
}

func TestResticFetchOld(t *testing.T) {
	m, r, root := fixture(t)
	mkBackup(root, "shop.ch", "20261216-033000", false)
	r.On(resticLine("ls", "--json", "abcd1234"), sys.Result{Stdout: `{"struct_type":"snapshot"}
{"path":"/var/backups/tuimgmt/sites/shop.ch","type":"dir"}
{"path":"/var/backups/tuimgmt/sites/shop.ch/20261215-033000","type":"dir"}
{"path":"/var/backups/tuimgmt/sites/shop.ch/20261215-033000/files.tar.gz","type":"file"}
{"path":"/var/backups/tuimgmt/sites/blog.ch/20261214-033000","type":"dir"}
`})
	list, err := m.ResticFiles(context.Background(), "abcd1234")
	if err != nil || strings.Join(list, ",") != "blog.ch/20261214-033000,shop.ch/20261215-033000" {
		t.Errorf("%v %v", list, err)
	}
	for _, bad := range [][3]string{{"-x", "shop.ch", "20261215-033000"}, {"abcd1234", "../etc", "20261215-033000"}, {"abcd1234", "shop.ch", "x"}} {
		if _, err := m.ResticFetch(context.Background(), bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	// one that is here already isn't fetched
	if b, err := m.ResticFetch(context.Background(), "abcd1234", "shop.ch", "20261216-033000"); err != nil || b.Stamp != "20261216-033000" {
		t.Errorf("%+v %v", b, err)
	}
	if strings.Contains(strings.Join(r.Calls(), "\n"), "restore") {
		t.Error("restored one that was there")
	}
}
