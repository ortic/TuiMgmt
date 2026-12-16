package users

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestSFTPOnOff(t *testing.T) {
	m, r := fixture(t)
	ctx := context.Background()
	var opened string
	old := openDir
	t.Cleanup(func() { openDir = old })
	openDir = func(path string, uid int) (*os.File, error) {
		opened = path
		return os.Open(t.TempDir())
	}
	r.On("getent group "+SFTPGroup, sys.Result{ExitCode: 2})
	r.On(sys.CommandLine("mountpoint", "-q", SFTPMount("shop")), sys.Result{ExitCode: 1})
	shop, err := m.Get(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SFTPOn(ctx, shop, "/usr/local/bin/tuimgmt"); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, want := range []string{
		"groupadd --system " + SFTPGroup,
		"sshd -t", "systemctl try-reload-or-restart ssh", "systemctl enable --quiet tuimgmt-sftp.service",
		"install -d -m 755 -o root -g root /srv/sftp/shop/htdocs",
		"mount --no-canonicalize --bind /proc/",
		"mount --no-canonicalize -o remount,bind,nosuid,nodev /srv/sftp/shop/htdocs",
		"gpasswd --add shop " + SFTPGroup,
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if opened != "/home/shop/htdocs" {
		t.Errorf("opened %q", opened)
	}
	conf, _ := m.F.ReadFile(SFTPSSHConf)
	if !strings.Contains(string(conf), "ChrootDirectory /srv/sftp/%u") || !strings.Contains(string(conf), "ForceCommand internal-sftp") {
		t.Errorf("conf:\n%s", conf)
	}
	unit, _ := m.F.ReadFile(SFTPUnit)
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/tuimgmt sftp mount") {
		t.Errorf("unit:\n%s", unit)
	}

	// admins and the person running tuimgmt are refused
	anna, _ := m.Get(ctx, "anna")
	if err := m.SFTPOn(ctx, anna, "x"); err == nil {
		t.Error("sudo user made SFTP-only")
	}

	// a failing sshd -t takes the config back
	m2, r2 := fixture(t)
	r2.On("sshd -t", sys.Result{ExitCode: 255, Stderr: "bad"})
	if err := m2.SFTPOn(ctx, shop, "x"); err == nil || m2.F.Exists(SFTPSSHConf) {
		t.Errorf("sshd -t failure: %v, conf left: %v", err, m2.F.Exists(SFTPSSHConf))
	}

	// off
	r3 := &sys.FakeRunner{}
	r3.Default(sys.Result{})
	r3.On("getent group "+SFTPGroup, sys.Result{Stdout: SFTPGroup + ":x:998:other,shop\n"})
	m.R = r3
	os.MkdirAll(filepath.Join(m.F.(*sys.RealFiles).Root, "/srv/sftp/shop"), 0o755)
	if err := m.SFTPOff(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	calls = strings.Join(r3.Calls(), "\n")
	for _, want := range []string{"gpasswd --delete shop " + SFTPGroup, "umount --lazy /srv/sftp/shop/htdocs", "rmdir /srv/sftp/shop/htdocs /srv/sftp/shop"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
}

func TestOpenDirRefusesLinks(t *testing.T) {
	d := t.TempDir()
	real := filepath.Join(d, "real")
	os.Mkdir(real, 0o755)
	os.Symlink(real, filepath.Join(d, "link"))
	if f, err := openDir(real, os.Getuid()); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}
	if _, err := openDir(filepath.Join(d, "link"), os.Getuid()); err == nil {
		t.Error("followed a symlink")
	}
	if _, err := openDir(real, os.Getuid()+1); err == nil {
		t.Error("accepted a folder of another user")
	}
}
