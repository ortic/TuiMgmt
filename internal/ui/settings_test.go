package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/backup"
	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/sys"
)

func TestSettingsScreen(t *testing.T) {
	root := t.TempDir()
	files := sys.NewRealFiles(root, "")
	paths := sys.PathsUnder(root)
	os.MkdirAll(filepath.Join(root, "etc/php/8.4/fpm/pool.d"), 0o755)
	os.MkdirAll(filepath.Join(root, "etc/php/8.6/fpm/pool.d"), 0o755)
	os.MkdirAll(filepath.Dir(filepath.Join(root, paths.StateFile)), 0o755)
	bootstrap.SaveState(files, paths.StateFile, bootstrap.State{PHPVersion: "8.6"})
	f := &sys.FakeRunner{}
	f.Default(sys.Result{Stdout: "active\n"})
	f.On("apt-config dump APT::Periodic::Unattended-Upgrade", sys.Result{Stdout: `APT::Periodic::Unattended-Upgrade "1";` + "\n"})
	deps := Deps{Runner: f, Files: files, Paths: paths}
	ss := newSettingsScreen(deps)
	// The sites manager reads /etc/php; point it at the fixture.
	var s Screen = ss
	s = runCmds(t, s, s.Init())
	v := s.View(100, 30)
	checkSize(t, fit(v, 100, 30), 100, 30)
	for _, want := range []string{"PHP", "8.6", "default", "8000–8999", "not set", "on"} {
		if !strings.Contains(v, want) {
			t.Fatalf("view lacks %q:\n%s", want, v)
		}
	}
	// Ports form validates.
	s, _ = s.Update(press("p"))
	ss.form.get("min").input.SetValue("80")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, cmd := s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	if v = s.View(100, 30); !strings.Contains(v, "from 1024 to 65535") {
		t.Fatalf("bad ports accepted:\n%s", v)
	}
	s, _ = s.Update(press("p"))
	ss.form.get("min").input.SetValue("9000")
	ss.form.get("max").input.SetValue("9100")
	ss.form.cursor = len(ss.form.fields)
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	if st, _ := bootstrap.LoadState(files, paths.StateFile); st.PortMin != 9000 || st.PortMax != 9100 {
		t.Fatalf("ports not saved: %+v\n%s", st, s.View(100, 30))
	}
}

func TestSettingsBackupRemote(t *testing.T) {
	root := t.TempDir()
	files := sys.NewRealFiles(root, "")
	paths := sys.PathsUnder(root)
	os.MkdirAll(filepath.Dir(filepath.Join(root, paths.StateFile)), 0o755)
	bootstrap.SaveState(files, paths.StateFile, bootstrap.State{})
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICGzp8etvtezXbcj6fZMAUNCrU4YagNXJd0ikZi44OgB tuimgmt-backup@web1"
	os.MkdirAll(filepath.Join(root, "root/.ssh"), 0o700)
	os.WriteFile(filepath.Join(root, backup.KeyFile), []byte("k"), 0o600)
	os.WriteFile(filepath.Join(root, backup.KeyFile+".pub"), []byte(key+"\n"), 0o644)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	ss := newSettingsScreen(Deps{Runner: f, Files: files, Paths: paths})
	var s Screen = ss
	s = runCmds(t, s, s.Init())
	if !strings.Contains(s.View(100, 30), "only on this server") {
		t.Fatalf("view:\n%s", s.View(100, 30))
	}
	s, _ = s.Update(press("o"))
	v := s.View(80, 24)
	checkSize(t, fit(v, 80, 24), 80, 24)
	if !strings.Contains(strings.ReplaceAll(v, "\n", ""), "AAAAC3NzaC1lZDI1NTE5") {
		t.Fatalf("key not shown:\n%s", v)
	}
	ss.form.get("target").input.SetValue("bkp@backup.example.com:/srv/web1")
	ss.form.cursor = len(ss.form.fields)
	s, cmd := s.Update(press("enter"))
	s = runCmds(t, s, cmd)
	st, _ := bootstrap.LoadState(files, paths.StateFile)
	if st.BackupRemote != "bkp@backup.example.com:/srv/web1" {
		t.Fatalf("state: %+v\n%s", st, s.View(100, 30))
	}
	if calls := strings.Join(f.Calls(), "\n"); !strings.Contains(calls, "-- bkp@backup.example.com 'mkdir -p") {
		t.Fatalf("no test login:\n%s", calls)
	}
	// a bad target is refused in the form
	s, _ = s.Update(press("o"))
	ss.form.get("target").input.SetValue("-oProxyCommand=x:/y")
	ss.form.cursor = len(ss.form.fields)
	s, _ = s.Update(press("enter"))
	if !strings.Contains(s.View(100, 30), "user@host:/absolute/path") {
		t.Fatalf("bad target:\n%s", s.View(100, 30))
	}
}
