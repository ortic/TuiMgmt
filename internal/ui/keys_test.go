package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// sitesModel is the interface on the Sites screen with shop.ch (static) loaded.
func sitesModel(t *testing.T, w, h int) (Model, *sitesScreen) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	st := sites.Site{Domain: "shop.ch", User: "shop", Type: sites.Static}
	conf, _ := sites.RenderVhost(st, sites.VhostEnv{})
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"), conf, 0o644)
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := New(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root), Version: "test", DryRun: true, Bootstrapped: true})
	tm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	ss := tm.(Model).screens[1].(*sitesScreen)
	tm, _ = tm.Update(ss.load()())
	tm, _ = tm.Update(press("2"))
	m = tm.(Model)
	if site, ok := ss.selected(); !ok || !site.Managed {
		t.Fatalf("shop.ch not loaded as a managed site: %+v", site)
	}
	return m, ss
}

func statusLine(m Model) string {
	ls := strings.Split(m.View(), "\n")
	return ls[len(ls)-1]
}

func TestStatusBarShortensAndPointsToHelp(t *testing.T) {
	for _, w := range []int{60, 80, 100, 200} {
		m, _ := sitesModel(t, w, 24)
		bar := statusLine(m)
		if lipgloss.Width(bar) > w {
			t.Errorf("%d: bar too wide: %q", w, bar)
		}
		for _, want := range []string{"c change", "enter actions", "esc menu"} {
			if !strings.Contains(bar, want) {
				t.Errorf("%d: bar lacks %q: %q", w, want, bar)
			}
		}
		if w < 200 && !strings.Contains(bar, "? all keys") {
			t.Errorf("%d: cut bar should point to ?: %q", w, bar)
		}
		if strings.Contains(bar, "↑↓") {
			t.Errorf("%d: navigation keys belong to the help: %q", w, bar)
		}
	}
}

func TestKeysFollowTheSelectedRow(t *testing.T) {
	_, ss := sitesModel(t, 100, 30)
	var descs []string
	for _, k := range ss.Keys() {
		descs = append(descs, k.Help().Desc)
	}
	got := strings.Join(descs, ",")
	// A static site has no PHP and no database; it is not enabled yet.
	for _, no := range []string{"PHP version", "add database/Redis", "enable/disable"} {
		if strings.Contains(got, no) {
			t.Errorf("static site offers %q: %s", no, got)
		}
	}
	for _, want := range []string{"HTTPS", "enable", "access log", "error log", "delete"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q: %s", want, got)
		}
	}
}

func TestHelpListsScreenKeys(t *testing.T) {
	m, _ := sitesModel(t, 100, 30)
	tm, _ := m.Update(press("?"))
	v := tm.View()
	checkSize(t, v, 100, 30)
	for _, want := range []string{"HTTPS", "error log", "menu of these actions", "jump to a screen"} {
		if !strings.Contains(v, want) {
			t.Errorf("help lacks %q:\n%s", want, v)
		}
	}
	tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if tm.(Model).showHelp || !tm.(Model).focusMain {
		t.Fatal("esc should close the help and stay on the screen")
	}
}

func TestActionMenu(t *testing.T) {
	for _, sz := range [][2]int{{60, 16}, {100, 30}} {
		m, ss := sitesModel(t, sz[0], sz[1])
		tm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		v := tm.View()
		checkSize(t, v, sz[0], sz[1])
		if tm.(Model).menu == nil || !strings.Contains(v, "shop.ch") || !strings.Contains(v, "HTTPS") {
			t.Fatalf("%v: enter should open the action menu:\n%s", sz, v)
		}
		// The first action is "c change": enter runs it.
		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyEnter})
		if tm.(Model).menu != nil || ss.mode != modeForm || !strings.HasPrefix(ss.form.title, "Change ") {
			t.Fatalf("%v: enter should run change: mode %v", sz, ss.mode)
		}
		ss.mode = modeList
		// A letter runs its action directly.
		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyEnter})
		tm, cmd := tm.Update(press("L"))
		if tm.(Model).menu != nil || cmd == nil {
			t.Fatalf("%v: L should run the error log action", sz)
		}
		if msg, ok := cmd().(openLogMsg); !ok || !strings.HasSuffix(msg.path, "shop.ch.error.log") {
			t.Fatalf("%v: got %#v", sz, msg)
		}
		// esc only closes the menu.
		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyEnter})
		tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyEsc})
		if tm.(Model).menu != nil || !tm.(Model).focusMain {
			t.Fatal("esc should close the menu only")
		}
	}
}
