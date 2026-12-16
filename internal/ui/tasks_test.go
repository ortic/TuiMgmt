package ui

import (
	"context"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
)

func pressAll(m tea.Model, keys ...string) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		for t, n := range map[tea.KeyType]string{tea.KeyDown: "down", tea.KeyUp: "up", tea.KeyEnter: "enter", tea.KeyEsc: "esc", tea.KeyPgDown: "pgdown", tea.KeyCtrlC: "ctrl+c"} {
			if n == k {
				msg = tea.KeyMsg{Type: t}
			}
		}
		m, cmd = m.Update(msg)
	}
	return m, cmd
}

// Nothing is listed yet on a new server: no key may crash the interface.
func TestKeysOnEmptyLists(t *testing.T) {
	const letters = "abcdefghijklmnoprstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ /+-"
	for i := range testModel(t, 100, 30).screens {
		for _, k := range letters {
			for _, after := range []string{"enter", "x", "d", "e"} {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("screen %d, down %q down %s: %v\n%s", i, k, after, r, debug.Stack())
						}
					}()
					m := testModel(t, 100, 30)
					m.active, m.focusMain = i, true
					tm, _ := pressAll(m, "down", string(k), "down", "pgdown", after, "up", "down")
					checkSize(t, tm.View(), 100, 30)
				}()
			}
		}
	}
}

func TestQuitAsksWhileATaskRuns(t *testing.T) {
	m := testModel(t, 100, 30)
	isQuit := func(c tea.Cmd) bool {
		if c == nil {
			return false
		}
		_, ok := c().(tea.QuitMsg)
		return ok
	}
	if _, c := pressAll(m, "q"); !isQuit(c) {
		t.Fatal("q should quit when nothing runs")
	}
	var deadline bool
	task := runTask(m.deps, "x", "test", func(ctx context.Context, _ func(string)) error {
		_, deadline = ctx.Deadline()
		return nil
	})
	for _, k := range []string{"q", "ctrl+c"} {
		tm, c := pressAll(m, k)
		if isQuit(c) || !strings.Contains(tm.View(), "still running") {
			t.Fatalf("%s quits in the middle of a change:\n%s", k, tm.View())
		}
		if _, c := pressAll(tm, "down", k); isQuit(c) {
			t.Fatalf("another key should disarm %s", k)
		}
		if _, c := pressAll(tm, k); !isQuit(c) {
			t.Fatalf("second %s should quit", k)
		}
	}
	task()
	if deadline {
		t.Error("a task must not have a time limit")
	}
	if _, c := pressAll(m, "q"); !isQuit(c) {
		t.Fatal("q should quit again after the task")
	}
}

func TestTaskWaitsForOtherChanges(t *testing.T) {
	old := sys.ChangeWait
	defer func() { sys.ChangeWait = old }()
	sys.ChangeWait = 300 * time.Millisecond
	d := Deps{Paths: sys.Paths{ChangeLock: filepath.Join(t.TempDir(), "lock")}}
	l, err := sys.AcquireLock(d.Paths.ChangeLock)
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	fn := func(context.Context, func(string)) error { ran = true; return nil }
	msg := runTask(d, "x", "t", fn)().(opMsg)
	if ran || msg.err == nil {
		t.Fatalf("ran beside another change: %+v", msg)
	}
	if runFree(d, "x", "t", fn)(); !ran {
		t.Error("runFree shouldn't wait")
	}
	ran = false
	l.Release()
	if msg := runTask(d, "x", "t", fn)().(opMsg); !ran || msg.err != nil {
		t.Errorf("%v", msg.err)
	}
}

func TestKeysOnEmptyTaskList(t *testing.T) {
	m := testModel(t, 100, 30)
	s := newSitesScreen(m.deps)
	s.tk = &siteTasks{}
	for _, k := range []string{"enter", "s", "e", "d", "l"} {
		s.tasksKey("down")
		s.tasksKey(k)
		s.tasksKey("up")
	}
}

func TestDeletingATaskAsks(t *testing.T) {
	m := testModel(t, 100, 30)
	s := newSitesScreen(m.deps)
	s.tk = &siteTasks{site: sites.Site{Domain: "shop.ch", User: "shop", Managed: true},
		list: []tasks.Task{{Site: "shop.ch", Name: "x", Schedule: "hourly", Command: "true"}}}
	s.tasksKey("d")
	if s.mode != modeForm || s.busy != "" || !strings.Contains(s.View(100, 30), "Delete task x") {
		t.Fatalf("no question:\n%s", s.View(100, 30))
	}
	if s.key(tea.KeyMsg{Type: tea.KeyEsc}); s.mode != modeList || s.tk == nil {
		t.Error("esc should go back to the tasks")
	}
	s.tasksKey("d")
	var c tea.Cmd
	for range 3 {
		if c = s.key(tea.KeyMsg{Type: tea.KeyEnter}); s.mode == modeBusy {
			break
		}
	}
	if s.mode != modeBusy || c == nil || s.busy != "delete task x" {
		t.Errorf("not deleted: %v %q", s.mode, s.busy)
	}
}
