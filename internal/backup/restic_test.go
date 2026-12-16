package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestResticSyncFilesFetch(t *testing.T) {
	m, r, root := fixture(t)
	mkBackup(root, "shop.ch", "20261216-033000", false)
	if err := m.ResticSync(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	if !strings.Contains(calls, "backup --tag tuimgmt --host tuimgmt --quiet /var/backups/tuimgmt/sites") || !strings.Contains(calls, "--keep-daily 7 --keep-weekly 8") {
		t.Errorf("calls:\n%s", calls)
	}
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
