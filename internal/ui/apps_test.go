package ui

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sys"
)

// noSupervisor answers like a server without supervisorctl.
type noSupervisor struct{ *sys.FakeRunner }

func (r noSupervisor) Query(ctx context.Context, name string, args ...string) (sys.Result, error) {
	if name == "supervisorctl" {
		return sys.Result{}, &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	return r.FakeRunner.Query(ctx, name, args...)
}

func TestAppsScreenNotInstalled(t *testing.T) {
	root := t.TempDir()
	var s Screen = newAppsScreen(Deps{Runner: noSupervisor{&sys.FakeRunner{}}, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s, _ = s.Update(s.Init()())
	v := s.View(60, 20)
	checkSize(t, v, 60, 20)
	if !strings.Contains(v, "isn't installed") || !strings.Contains(v, "apt install supervisor") || strings.Contains(v, "no such file") {
		t.Fatalf("view:\n%s", v)
	}
	s, cmd := s.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if cmd != nil || s.(InputCapturer).CapturesInput() {
		t.Fatal("n did something without Supervisor")
	}
}
