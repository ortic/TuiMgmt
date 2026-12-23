package fleet

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAddAndRemoveKeepTheRestOfTheFile(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles.toml")
	link := filepath.Join(dir, "conf", "fleet.toml")
	const text = "# mine\n[[server]]\nname = \"web1\"  # main\nssh = \"web1\"\n\n# the second\n[[server]]\nssh = \"anna@10.0.0.2\"\n"
	if err := os.WriteFile(real, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Mkdir(filepath.Dir(link), 0o755)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := Add(link, Server{SSH: "web3", Name: `the "third" ü`, Group: "prod"}); err != nil {
		t.Fatal(err)
	}
	ss, err := Load(link)
	want := []Server{{Name: "web1", SSH: "web1"}, {Name: "anna@10.0.0.2", SSH: "anna@10.0.0.2"}, {Name: `the "third" ü`, SSH: "web3", Group: "prod"}}
	if err != nil || !slices.Equal(ss, want) {
		t.Fatalf("%v %v", ss, err)
	}
	if err := Add(link, Server{SSH: "x", Name: "web1"}); err == nil {
		t.Error("the same name twice")
	}
	if err := Remove(link, "web1"); err != nil {
		t.Fatal(err)
	}
	if err := Remove(link, `the "third" ü`); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(real)
	if got := strings.TrimSpace(string(b)); got != "# mine\n\n# the second\n[[server]]\nssh = \"anna@10.0.0.2\"" {
		t.Errorf("file:\n%s", got)
	}
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced")
	}
	if st, _ := os.Stat(real); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if err := Remove(link, "nope"); err == nil {
		t.Error("removed an unknown server")
	}
}

func TestAddMakesTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "fleet.toml")
	if ss, err := Load(p); err != nil || len(ss) != 0 {
		t.Fatal(ss, err)
	}
	if err := Add(p, Server{SSH: "web1"}); err != nil {
		t.Fatal(err)
	}
	if ss, err := Load(p); err != nil || len(ss) != 1 || ss[0].Name != "web1" {
		t.Fatal(ss, err)
	}
}

func TestParseRefuses(t *testing.T) {
	for _, s := range []string{
		"[[server]]\nssh = \"-oProxyCommand=x\"", "[[server]]\nssh = \"a b\"", "[[server]]\nssh = \"anna@-x\"", "[[server]]\nname = \"x\"",
		"[[server]]\nssh = \"a\"\nname = \"\\u001b[31m\"", "[[server]]\nssh = \"a\"\n[[server]]\nssh = \"a\"", "[[server]]\nshs = \"a\"", "nonsense",
	} {
		if ss, err := Parse(s); err == nil {
			t.Errorf("accepted %q: %v", s, ss)
		}
	}
}

func TestSSHHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	_ = os.MkdirAll(filepath.Join(dir, "conf.d"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "config"), []byte("Include conf.d/*\nInclude config\nHost web1 web2 *.ch !x # note\n  HostName 1.2.3.4\nhost=nas\nHost *\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "conf.d", "a"), []byte("Host \"inc\"\n"), 0o600)
	if got := strings.Join(SSHHosts(), " "); got != "inc web1 web2 nas" {
		t.Errorf("hosts %q", got)
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name, out, err string
		code           int
		want           State
		text           string
	}{
		{"ok, with noise", "welcome\n{\"schema\":1,\"host\":\"web\\u001b[31m1\"}\n", "", 0, OK, ""},
		{"newer format", `{"schema":2,"load":"x"}`, "", 0, TooNew, "update tuimgmt-fleet"},
		{"broken", `{"schema":1,`, "", 0, Failed, "can't read"},
		{"missing", missing + "Debian 13\n", "", 0, NoTuimgmt, "installed"},
		{"old", "", "usage…\ntuimgmt: unknown command \"status\"\n", 1, Outdated, "old"},
		{"sudo", account + "anna /usr/bin/tuimgmt\n", "sudo: a password is required\n", 1, NoSudo, "password"},
		{"sudo-rs", account + "anna /usr/bin/tuimgmt\n", "sudo: interactive authentication is required\n", 1, NoSudo, "password"},
		{"auth", "", "anna@web1: Permission denied (publickey).\n", 255, Auth, "refused"},
		{"host key", "", "No ED25519 host key is known for x\nHost key verification failed.\n", 255, HostKey, "unknown"},
		{"changed key", "", "@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @\nHost key verification failed.\n", 255, KeyChanged, "CHANGED"},
		{"down", "", "ssh: connect to host web1 port 22: Connection timed out\n", 255, Unreachable, "unreachable: Connection timed out"},
		{"empty", "", "", 0, Failed, "no status"},
	} {
		r := classify(c.out, c.err, c.code)
		if r.State != c.want || !strings.Contains(r.Text(), c.text) {
			t.Errorf("%s: %+v (%s)", c.name, r, r.Text())
		}
		if r.State == OK && r.Status.Host != "web·[31m1" {
			t.Errorf("escape sequence kept: %q", r.Status.Host)
		}
	}
	r := classify(account+"anna /usr/bin/tuimgmt\n", "sudo: a password is required", 1)
	if r.Sudoers() != "anna ALL=(root) NOPASSWD: /usr/bin/tuimgmt status --json" {
		t.Error(r.Sudoers())
	}
	if r := classify(account+"anna /usr/bin/x;reboot\n", "sudo: a password is required", 1); r.User != "" {
		t.Error("shows a rule with a strange path")
	}
}

func TestCheckRunsSSH(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ssh")
	// prints its arguments and fails like a refused login
	_ = os.WriteFile(p, []byte("#!/bin/sh\necho \"$*\" > \"$0.args\"\necho 'Permission denied (publickey).' >&2\nexit 255\n"), 0o755)
	r := (&SSH{Program: p}).Check(context.Background(), "web1")
	if r.State != Auth || r.Retry() || r.At.IsZero() {
		t.Errorf("%+v", r)
	}
	b, _ := os.ReadFile(p + ".args")
	for _, w := range []string{"BatchMode=yes", "RemoteCommand=none", "-- web1 sh -c '"} {
		if !strings.Contains(string(b), w) {
			t.Errorf("no %q in %s", w, b)
		}
	}
}

func TestScriptsHaveNoSingleQuotes(t *testing.T) {
	for _, s := range []string{statusScript, openScript, installScript, sudoersScript} {
		if strings.Contains(s, "'") {
			t.Errorf("single quote in %s", s)
		}
	}
}
