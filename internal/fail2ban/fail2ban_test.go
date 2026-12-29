package fail2ban

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestParse(t *testing.T) {
	if l := ParseJailList("Status\n|- Number of jail:\t3\n`- Jail list:\ttuimgmt-probes, nginx-http-auth, sshd\n"); strings.Join(l, ",") != "tuimgmt-probes,nginx-http-auth,sshd" {
		t.Fatal(l)
	}
	j := ParseJail("sshd", `Status for the jail: sshd
|- Filter
|  |- Currently failed:	2
|  |- Total failed:	17
|  `+"`"+`- Journal matches:	_SYSTEMD_UNIT=sshd.service + _COMM=sshd
`+"`"+`- Actions
   |- Currently banned:	2
   |- Total banned:	4
   `+"`"+`- Banned IP list:	192.0.2.7 2001:db8::9
`)
	if j.CurFailed != 2 || j.TotalFailed != 17 || j.CurBanned != 2 || j.TotalBanned != 4 || len(j.Banned) != 2 || j.Banned[1] != "2001:db8::9" {
		t.Fatalf("%+v", j)
	}
}

func TestConfigRoundTrip(t *testing.T) {
	c := DefaultConfig([]int{22, 2222})
	c.Enabled["recidive"] = true
	b := Render(c)
	if !strings.Contains(string(b), "port    = 22,2222") || !strings.Contains(string(b), "[recidive]\nenabled = true") {
		t.Fatalf("%s", b)
	}
	back, ok := ParseConfig(string(b))
	if !ok || string(Render(back)) != string(b) {
		t.Fatalf("round trip:\n%s\n---\n%s", b, Render(back))
	}
	if !c.Ignored("127.0.0.5") || c.Ignored("192.0.2.1") {
		t.Fatal("ignored")
	}
	for _, bad := range []Config{{BanTime: "1x", FindTime: "1m", MaxRetry: 1}, {BanTime: "1h", FindTime: "1m", MaxRetry: 0},
		{BanTime: "1h", FindTime: "1m", MaxRetry: 3, IgnoreIP: []string{"host"}}} {
		if bad.Validate() == nil {
			t.Errorf("should fail: %+v", bad)
		}
	}
}

func TestApplyRollback(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := &Manager{R: f, F: sys.NewRealFiles(root, "")}
	ctx := context.Background()
	c := DefaultConfig([]int{22})
	if err := m.Apply(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.MaxRetry = 3
	f.On("fail2ban-client --test", sys.Result{ExitCode: 1, Stderr: "bad"})
	if err := m.Apply(ctx, c); err == nil {
		t.Fatal("want error")
	}
	b, _ := os.ReadFile(filepath.Join(root, ConfPath))
	if !strings.Contains(string(b), "maxretry = 5") {
		t.Fatalf("not rolled back:\n%s", b)
	}
	if got := m.Config(ctx); got.MaxRetry != 5 || got.SSHPorts[0] != 22 {
		t.Fatalf("%+v", got)
	}
	t.Setenv("SSH_CONNECTION", "192.0.2.8 5000 10.0.0.1 22")
	if err := m.Ban(ctx, "sshd", "192.0.2.8"); err == nil {
		t.Fatal("own IP")
	}
	if err := m.Ban(ctx, "sshd", "127.0.0.1"); err == nil {
		t.Fatal("loopback")
	}
	if err := m.Ban(ctx, "sshd", "192.0.2.9"); err != nil {
		t.Fatal(err)
	}
	if err := m.Unban(ctx, "192.0.2.9", ""); err != nil {
		t.Fatal(err)
	}
	if calls := strings.Join(f.Calls(), "\n"); !strings.Contains(calls, "fail2ban-client set sshd banip 192.0.2.9\nfail2ban-client unban 192.0.2.9") {
		t.Fatal(calls)
	}
}

func TestNginxJailsReadFiles(t *testing.T) {
	out := string(Render(DefaultConfig([]int{22})))
	_, sec, _ := strings.Cut(out, "[nginx-http-auth]")
	sec, _, _ = strings.Cut(sec, "\n[")
	if !strings.Contains(sec, "backend = auto") {
		t.Errorf("nginx-http-auth would follow a [DEFAULT] backend = systemd:\n%s", out)
	}
	if c, ok := ParseConfig(out); !ok || !c.Enabled["nginx-http-auth"] {
		t.Errorf("not read back: %+v", c)
	}
}

func TestProbesJailReplacesBotsearch(t *testing.T) {
	for _, on := range []string{"true", "false"} {
		c, ok := ParseConfig("[DEFAULT]\nbantime = 1h\nfindtime = 10m\nmaxretry = 5\n[nginx-botsearch]\nenabled = " + on + "\n")
		if !ok || c.Enabled[ProbesJail] != (on == "true") {
			t.Errorf("botsearch %s: %+v", on, c)
		}
		if out := string(Render(c)); strings.Contains(out, "botsearch") || !strings.Contains(out, "[tuimgmt-probes]\nenabled = "+on) {
			t.Errorf("botsearch %s:\n%s", on, out)
		}
	}
	// The jail's own times aren't taken for the general ones.
	if c, _ := ParseConfig(string(Render(DefaultConfig(nil)))); c.BanTime != "1h" || c.MaxRetry != 5 {
		t.Errorf("%+v", c)
	}
}

func TestApplyWritesFilter(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("fail2ban-client --test", sys.Result{ExitCode: 1, Stderr: "bad"})
	m := &Manager{R: f, F: sys.NewRealFiles(root, "")}
	if err := m.Apply(context.Background(), DefaultConfig(nil)); err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(filepath.Join(root, ProbesPath)); !os.IsNotExist(err) {
		t.Fatal("filter not rolled back", err)
	}
	f.On("fail2ban-client --test", sys.Result{})
	if err := m.Apply(context.Background(), DefaultConfig(nil)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ProbesPath)); !strings.Contains(string(b), "failregex") {
		t.Fatalf("filter: %s", b)
	}
}

func TestAgentsJail(t *testing.T) {
	c := DefaultConfig(nil)
	if !strings.Contains(string(Render(c)), "[tuimgmt-agents]\nenabled = false\n") {
		t.Fatalf("must be off unless chosen:\n%s", Render(c))
	}
	c.Enabled[AgentsJail] = true
	back, ok := ParseConfig(string(Render(c)))
	if !ok || !back.Enabled[AgentsJail] || back.BanTime != "1h" || back.MaxRetry != 5 {
		t.Fatalf("%+v", back)
	}
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	if err := (&Manager{R: f, F: sys.NewRealFiles(root, "")}).Apply(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, AgentsPath)); !strings.Contains(string(b), "failregex") {
		t.Fatalf("filter: %s", b)
	}
}

func TestAttacksJail(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := &Manager{R: f, F: sys.NewRealFiles(root, ""), Exe: "/usr/local/bin/tuimgmt"}
	ctx := context.Background()
	c := DefaultConfig([]int{22})
	if err := m.Apply(ctx, c); err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(f.Calls(), "\n"); strings.Contains(s, "systemctl") {
		t.Fatalf("off, but: %s", s)
	}
	c.Enabled[AttacksJail] = true
	if err := m.Apply(ctx, c); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, attacksUnit))
	if !strings.Contains(string(b), "ExecStart=/usr/local/bin/tuimgmt attack-watch\n") || !m.F.Exists(AttacksLog) {
		t.Fatalf("unit: %s", b)
	}
	if s := strings.Join(f.Calls(), "\n"); strings.Index(s, "restart tuimgmt-attacks.service") < strings.Index(s, "fail2ban-client reload") {
		t.Fatalf("calls:\n%s", s)
	}
	if ch, err := m.SyncAttacks(ctx, true); ch || err != nil {
		t.Fatal("changed again", err)
	}
	c.Enabled[AttacksJail] = false
	if err := m.Apply(ctx, c); err != nil {
		t.Fatal(err)
	}
	if m.F.Exists(attacksUnit) || !strings.Contains(strings.Join(f.Calls(), "\n"), "systemctl disable --now --quiet tuimgmt-attacks.service") {
		t.Fatal("service left")
	}
	m.Exe = "/home/anna/tuimgmt"
	if _, err := m.SyncAttacks(ctx, true); err == nil {
		t.Fatal("a program the service can't read")
	}
}
