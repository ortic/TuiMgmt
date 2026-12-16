package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestComparePHPAndAvailable(t *testing.T) {
	if ComparePHP("8.10", "8.9") <= 0 || ComparePHP("7.4", "8.0") >= 0 || ComparePHP("8.4", "8.4") != 0 {
		t.Fatal("ComparePHP")
	}
	r := &sys.FakeRunner{}
	r.On(sys.CommandLine("apt-cache", "search", "--names-only", `^php[0-9]+\.[0-9]+-fpm$`), sys.Result{Stdout: "php8.2-fpm - x\nphp8.6-fpm - x\nphp8.10-fpm - x\nphp-fpm - x\n"})
	if got := strings.Join(AvailablePHP(context.Background(), r), ","); got != "8.10,8.6,8.2" {
		t.Fatalf("available: %s", got)
	}
}

func settingsTestEnv(t *testing.T) (*Env, *sys.FakeRunner, string) {
	t.Helper()
	root := t.TempDir()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	e := &Env{Runner: r, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root), OS: sys.OSRelease{VersionCodename: "trixie"}}
	os.MkdirAll(filepath.Join(root, filepath.Dir(e.Paths.StateFile)), 0o755)
	if err := SaveState(e.Files, e.Paths.StateFile, State{PHPVersion: "8.4", Email: "a@b.ch"}); err != nil {
		t.Fatal(err)
	}
	return e, r, root
}

func TestSettingsState(t *testing.T) {
	e, r, _ := settingsTestEnv(t)
	ctx := context.Background()
	for _, bad := range [][2]int{{80, 9000}, {9000, 8000}, {8000, 8005}, {60000, 70000}} {
		if SetPorts(e, bad[0], bad[1]) == nil {
			t.Errorf("accepted ports %v", bad)
		}
	}
	if err := SetPorts(e, 9000, 9099); err != nil {
		t.Fatal(err)
	}
	if err := SetEmail(ctx, e, "not-mail"); err == nil {
		t.Error("accepted a bad email")
	}
	if err := SetEmail(ctx, e, "ops@example.ch"); err != nil {
		t.Fatal(err)
	}
	if err := SetAutoUpdates(ctx, e, false); err != nil {
		t.Fatal(err)
	}
	st, _ := LoadState(e.Files, e.Paths.StateFile)
	if lo, hi := st.Ports(); lo != 9000 || hi != 9099 || st.Email != "ops@example.ch" || st.AutoUpdates || st.PHPVersion != "8.4" {
		t.Fatalf("%+v", st)
	}
	data, _ := e.Files.ReadFile("/etc/apt/apt.conf.d/20auto-upgrades")
	if !strings.Contains(string(data), `Unattended-Upgrade "0"`) {
		t.Fatalf("auto-upgrades: %s", data)
	}
	// The setup run again keeps email and ports.
	if _, err := stepState(ctx, e, Options{}); err != nil {
		t.Fatal(err)
	}
	st, _ = LoadState(e.Files, e.Paths.StateFile)
	if st.Email != "ops@example.ch" || st.PortMin != 9000 {
		t.Fatalf("setup lost settings: %+v", st)
	}
	_ = r
}

func TestInstallAndRemovePHP(t *testing.T) {
	e, r, root := settingsTestEnv(t)
	os.MkdirAll(filepath.Join(root, "/usr/share/keyrings"), 0o755)
	os.WriteFile(filepath.Join(root, suryKeyring), []byte("k"), 0o644)
	r.On(sys.CommandLine("apt-cache", "search", "--names-only", `^php[0-9]+\.[0-9]+-fpm$`), sys.Result{Stdout: "php8.4-fpm - x\nphp8.6-fpm - x\n"})
	ctx := context.Background()
	if _, err := InstallPHP(ctx, e, "7.0"); err == nil || !strings.Contains(err.Error(), "no php7.0-fpm") {
		t.Fatalf("missing version: %v", err)
	}
	v, err := InstallPHP(ctx, e, "")
	if err != nil || v != "8.6" {
		t.Fatalf("%s %v", v, err)
	}
	calls := strings.Join(r.Calls(), "\n")
	if !strings.Contains(calls, "php8.6-fpm") || !strings.Contains(calls, "systemctl enable --now php8.6-fpm") {
		t.Fatalf("calls:\n%s", calls)
	}
	st, _ := LoadState(e.Files, e.Paths.StateFile)
	if st.PHPVersion != "8.6" {
		t.Fatalf("default: %s", st.PHPVersion)
	}
	r.On(sys.CommandLine("dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n", "php8.6-*"), sys.Result{Stdout: "php8.6-fpm installed\nphp8.6-cli installed\nphp8.6-gd not-installed\n"})
	if err := RemovePHP(ctx, e, "8.6", []string{"8.4", "8.6"}); err != nil {
		t.Fatal(err)
	}
	calls = strings.Join(r.Calls(), "\n")
	if !strings.Contains(calls, "purge") || !strings.Contains(calls, "php8.6-fpm php8.6-cli") || strings.Contains(calls, "php8.6-gd") {
		t.Fatalf("purge:\n%s", calls)
	}
	st, _ = LoadState(e.Files, e.Paths.StateFile)
	if st.PHPVersion != "8.4" {
		t.Fatalf("default after remove: %s", st.PHPVersion)
	}
	if err := RemovePHP(ctx, e, "../x", nil); err == nil {
		t.Fatal("accepted a bad version")
	}
}
