package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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
