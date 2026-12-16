package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sys"
)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICGzp8etvtezXbcj6fZMAUNCrU4YagNXJd0ikZi44OgB anna@laptop"

func TestUsersScreen(t *testing.T) {
	root := t.TempDir()
	w := func(p, s string) {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	w("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nanna:x:1000:1000::/home/anna:/bin/bash\nshop:x:1001:1001::/home/shop:/usr/sbin/nologin\n")
	w("/etc/group", "sudo:x:27:anna\nanna:x:1000:\nshop:x:1001:www-data\n")
	w("/etc/shadow", "anna:$y$x:20000:0:99999:7:::\nshop:!:20000:0:99999:7::1:\n")
	w("/etc/shells", "/bin/bash\n/bin/sh\n")
	t.Setenv("SUDO_USER", "anna")
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("runuser -u anna -- sh -c '[ -e \"$1\" ] || exit 0; exec cat -- \"$1\"' sh /home/anna/.ssh/authorized_keys", sys.Result{Stdout: testKey + "\n"})
	f.On("getent passwd bob", sys.Result{ExitCode: 2})
	f.On("getent group bob", sys.Result{ExitCode: 2})
	var s Screen = newUsersScreen(Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)})
	s = runCmds(t, s, s.Init())
	v := s.View(100, 24)
	checkSize(t, fit(v, 100, 24), 100, 24)
	for _, want := range []string{"anna (you)", "sudo", "shop", "locked", "nologin"} {
		if !strings.Contains(v, want) {
			t.Fatalf("list lacks %q:\n%s", want, v)
		}
	}
	// SSH keys of anna.
	s, cmd := s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	if v = s.View(100, 24); !strings.Contains(v, "SHA256:00WcX3Pc1fCcYdV9NjtFlJ9cyvIaKvsdW70KoQvNAgY") || !strings.Contains(v, "anna@laptop") {
		t.Fatalf("keys:\n%s", v)
	}
	if !s.(*usersScreen).InSubView() {
		t.Fatal("keys view should be a sub view")
	}
	s, _ = s.Update(press("d"))
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	if v = s.View(100, 24); !strings.Contains(v, "that's you") {
		t.Fatalf("removing own last key must be refused:\n%s", v)
	}
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyEsc})
	// New user with sudo and a key; the generated password is shown once.
	s, _ = s.Update(press("n"))
	s = typeText(t, s, "bob")
	for range 2 {
		s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	s, _ = s.Update(press(" "))
	for range 2 {
		s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	s = typeText(t, s, testKey)
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	s = runCmds(t, s, cmd)
	v = s.View(100, 24)
	if !strings.Contains(v, "Password of bob:") {
		t.Fatalf("no password note:\n%s", v)
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "useradd --create-home --home-dir /home/bob --shell /bin/bash --user-group --groups sudo bob") {
		t.Fatalf("calls:\n%s", calls)
	}
	// Deleting a user that owns sites is refused up front.
	us := s.(*usersScreen)
	us.sites = map[string][]string{"shop": {"shop.ch"}}
	us.cursor = 1
	s, _ = s.Update(press("d"))
	if v = s.View(100, 24); !strings.Contains(v, "owns shop.ch") {
		t.Fatalf("delete with sites:\n%s", v)
	}
	// SFTP-only for a site user: a form, then the change.
	s, _ = s.Update(press("f"))
	if v = s.View(100, 24); !strings.Contains(v, "SFTP-only: shop") || !strings.Contains(v, "/home/shop/htdocs") {
		t.Fatalf("sftp form:\n%s", v)
	}
	checkSize(t, fit(v, 100, 24), 100, 24)
	s, cmd = s.Update(tea.KeyMsg{Type: tea.KeyEnter})
	runCmds(t, s, cmd)
	if calls = strings.Join(f.Calls(), "\n"); !strings.Contains(calls, "sshd -t") {
		t.Fatalf("SFTPOn not run:\n%s", calls)
	}
	// anna owns no site: refused
	us.sites, us.cursor = map[string][]string{"shop": {"shop.ch"}}, 0
	s, _ = s.Update(press("f"))
	if v = s.View(100, 24); !strings.Contains(v, "owns none") {
		t.Fatalf("sftp for a user without sites:\n%s", v)
	}
}
