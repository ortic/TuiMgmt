package sys

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseOSRelease(t *testing.T) {
	o := ParseOSRelease(`PRETTY_NAME="Debian GNU/Linux 13 (trixie)"
NAME="Debian GNU/Linux"
VERSION_ID="13"
VERSION_CODENAME=trixie
ID=debian
`)
	if o.ID != "debian" || o.VersionID != "13" || o.VersionCodename != "trixie" || o.PrettyName != "Debian GNU/Linux 13 (trixie)" {
		t.Fatalf("unexpected %+v", o)
	}
	if !o.Supported() {
		t.Fatal("Debian 13 should be supported")
	}
	if (OSRelease{ID: "debian", VersionID: "11"}).Supported() {
		t.Fatal("Debian 11 should not be supported")
	}
	if (OSRelease{ID: "ubuntu", VersionID: "13"}).Supported() || (OSRelease{ID: "ubuntu", VersionID: "22.04"}).Supported() {
		t.Fatal("Ubuntu 13 and 22.04 should not be supported")
	}
	if u := (OSRelease{ID: "ubuntu", VersionID: "24.04"}); !u.Supported() || !u.IsUbuntu() || u.Mirror() != "archive.ubuntu.com" {
		t.Fatal("Ubuntu 24.04 should be supported")
	}
}

func TestParseProc(t *testing.T) {
	up, err := ParseUptime("93784.50 1000.00\n")
	if err != nil || up != 93784*time.Second+500*time.Millisecond {
		t.Fatalf("uptime %v %v", up, err)
	}
	l, err := ParseLoadAvg("0.15 0.20 1.05 1/234 5678\n")
	if err != nil || l != [3]float64{0.15, 0.20, 1.05} {
		t.Fatalf("load %v %v", l, err)
	}
	m := ParseMeminfo("MemTotal:        4000 kB\nMemAvailable:    1000 kB\nHugePages_Total:       0\n")
	if m["MemTotal"] != 4000*1024 || m["MemAvailable"] != 1000*1024 || m["HugePages_Total"] != 0 {
		t.Fatalf("meminfo %v", m)
	}
}

func TestServiceStates(t *testing.T) {
	f := &FakeRunner{}
	f.On("systemctl list-units --all --type=service --no-legend --plain 'php*-fpm.service'",
		Result{Stdout: "php8.5-fpm.service loaded active running The PHP 8.5 FastCGI Process Manager\n"})
	f.On("systemctl show --property=Id,LoadState,ActiveState,SubState nginx.service supervisor.service fail2ban.service certbot.timer mariadb.service mysql.service postgresql.service redis-server.service php8.5-fpm.service",
		Result{Stdout: strings.Join([]string{
			"Id=nginx.service\nLoadState=loaded\nActiveState=active\nSubState=running",
			"Id=supervisor.service\nLoadState=loaded\nActiveState=failed\nSubState=failed",
			"Id=fail2ban.service\nLoadState=loaded\nActiveState=active\nSubState=running",
			"Id=certbot.timer\nLoadState=loaded\nActiveState=active\nSubState=waiting",
			"Id=mariadb.service\nLoadState=not-found\nActiveState=inactive\nSubState=dead",
			"Id=mysql.service\nLoadState=not-found\nActiveState=inactive\nSubState=dead",
			"Id=postgresql.service\nLoadState=not-found\nActiveState=inactive\nSubState=dead",
			"Id=redis-server.service\nLoadState=loaded\nActiveState=active\nSubState=running",
			"Id=php8.5-fpm.service\nLoadState=loaded\nActiveState=active\nSubState=running",
		}, "\n\n") + "\n"})
	got, err := ServiceStates(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, u := range got {
		labels = append(labels, u.Label)
	}
	// MariaDB and PostgreSQL aren't installed: not shown
	if l := strings.Join(labels, ","); l != "nginx,Supervisor,fail2ban,certbot renewal,Redis,php8.5-fpm" {
		t.Fatalf("units: %s", l)
	}
	if !got[0].Installed || got[0].Active != "active" {
		t.Errorf("nginx: %+v", got[0])
	}
	if got[1].Active != "failed" {
		t.Errorf("supervisor: %+v", got[1])
	}
	if got[5].Sub != "running" {
		t.Errorf("php: %+v", got[5])
	}
}

func TestFirewallStatus(t *testing.T) {
	f := &FakeRunner{}
	f.On("ufw status", Result{Stdout: "Status: active\n\nTo Action From\n"})
	if s := FirewallStatus(context.Background(), f); s != "active" {
		t.Fatalf("got %q", s)
	}
	if s := FirewallStatus(context.Background(), &FakeRunner{}); s != "" {
		t.Fatalf("unknown should be empty, got %q", s)
	}
}

func TestRunners(t *testing.T) {
	ctx := context.Background()
	res, err := ExecRunner{}.Query(ctx, "sh", "-c", "echo out; echo err >&2; exit 3")
	var ee *ExitError
	if !errors.As(err, &ee) || res.ExitCode != 3 || res.Stdout != "out\n" || !strings.Contains(err.Error(), "err") {
		t.Fatalf("res %+v err %v", res, err)
	}
	d := &DryRunner{Inner: ExecRunner{}}
	if _, err := d.Exec(ctx, "rm", "-rf", "/nonexistent dir"); err != nil {
		t.Fatal(err)
	}
	if p := d.Planned(); len(p) != 1 || p[0] != "rm -rf '/nonexistent dir'" {
		t.Fatalf("planned %v", p)
	}
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	l, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(path); err == nil || !strings.Contains(err.Error(), "another tuimgmt session") {
		t.Fatalf("second lock should fail, got %v", err)
	}
	l.Release()
	l2, err := AcquireLock(path)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	l2.Release()
}

func TestLockChanges(t *testing.T) {
	old := ChangeWait
	defer func() { ChangeWait = old }()
	ChangeWait = 250 * time.Millisecond
	p := filepath.Join(t.TempDir(), "lock")
	l, err := LockChanges(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	waits := 0
	if _, err := LockChanges(context.Background(), p, func(string) { waits++ }); !errors.Is(err, ErrLocked) || waits != 1 {
		t.Errorf("%v, waited %d times", err, waits)
	}
	ChangeWait = 5 * time.Second
	time.AfterFunc(100*time.Millisecond, l.Release)
	l2, err := LockChanges(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	l2.Release()
	if l, err := LockChanges(context.Background(), "", nil); err != nil {
		t.Error(err)
	} else {
		l.Release()
	}
}

func TestCancelEndsTheWholeGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (ExecRunner{}).Exec(ctx, "sh", "-c", "sleep 20 | cat"); err == nil {
		t.Error("want an error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}
