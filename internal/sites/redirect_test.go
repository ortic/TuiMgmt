package sites

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormTarget(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://New.Example.com/":    "https://new.example.com",
		"https://example.com/blog/":   "https://example.com/blog/",
		"http://203.0.113.7:8080/a":   "http://203.0.113.7:8080/a",
		"https://[2001:db8::1]/x":     "https://[2001:db8::1]/x",
		" https://example.com/a%20b ": "https://example.com/a%20b",
	} {
		if got, err := NormTarget(in); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "example.com", "ftp://example.com", "https://u:p@example.com", "https://example.com/?a=1",
		"https://example.com/#x", "https://example.com/a;return 200", "https://example.com/$host", "https://example.com/a b",
		"https://exa mple.com", "https://example.com/../etc", "https://example.com/{x}", "javascript:alert(1)", "https://example.com:99999"} {
		if got, err := NormTarget(bad); err == nil {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
}

func TestRedirectSite(t *testing.T) {
	s := Site{Domain: "old.ch", Aliases: []string{"www.old.ch"}, Type: Redirect, Target: "https://new.ch"}
	b, err := RenderVhost(s, VhostEnv{})
	if err != nil {
		t.Fatal(err)
	}
	c := string(b)
	if !strings.Contains(c, "return 301 https://new.ch$request_uri;") || strings.Contains(c, "disable_symlinks") || strings.Contains(c, "/home/") ||
		!strings.Contains(c, "acme-challenge") {
		t.Fatalf("vhost:\n%s", c)
	}
	s.DropPath, s.Temporary = true, true
	if b, _ = RenderVhost(s, VhostEnv{}); !strings.Contains(string(b), "return 302 https://new.ch/;") {
		t.Fatalf("drop path:\n%s", b)
	}
	for _, bad := range []Site{
		{Domain: "old.ch", Type: Redirect, Target: "https://www.old.ch", Aliases: []string{"www.old.ch"}},
		{Domain: "old.ch", Type: Redirect, Target: "https://New.ch"},
		{Domain: "old.ch", Type: Redirect, Target: "https://new.ch", User: "old"},
		{Domain: "old.ch", Type: Redirect},
	} {
		if bad.Validate() == nil {
			t.Errorf("should fail: %+v", bad)
		}
	}

	m, f, root := testManager(t)
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "old.ch", Type: Redirect, Target: "https://new.ch/x"}, CreateOptions{App: true}); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	if strings.Contains(calls, "useradd") || strings.Contains(calls, "runuser") || strings.Contains(calls, "supervisor") || !strings.Contains(calls, "nginx -t") {
		t.Errorf("calls:\n%s", calls)
	}
	got, ok := m.Get("old.ch")
	if !ok || got.Type != Redirect || got.Target != "https://new.ch/x" || got.HasFiles() {
		t.Fatalf("get %+v", got)
	}
	if _, err := m.Attach(ctx, got, "redis"); err == nil {
		t.Error("attach to a redirect")
	}
	if err := m.Delete(ctx, got, DeleteOptions{Files: true, User: true, DB: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(f.Calls(), "\n"), "userdel") {
		t.Error("deleting a redirect must not touch users")
	}
	if _, err := os.Stat(filepath.Join(root, "etc/nginx/sites-available/old.ch.conf")); !os.IsNotExist(err) {
		t.Error("conf left")
	}
}
