package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

func TestCertsScreen(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	site := sites.Site{Domain: "shop.ch", User: "shop", Type: sites.Static, HTTPS: true}
	conf, _ := sites.RenderVhost(site, sites.VhostEnv{})
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"), conf, 0o644)
	os.Symlink("/etc/nginx/sites-available/shop.ch.conf", filepath.Join(root, "etc/nginx/sites-enabled/shop.ch.conf"))

	exp := time.Now().Add(10 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05+00:00")
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("certbot certificates", sys.Result{Stdout: "Found the following certs:\n  Certificate Name: shop.ch\n    Domains: shop.ch\n    Expiry Date: " + exp + " (VALID: 10 days)\n    Certificate Path: /etc/letsencrypt/live/shop.ch/fullchain.pem\n"})
	f.On("systemctl show certbot.timer --property=ActiveState,NextElapseUSecRealtime,LastTriggerUSec", sys.Result{Stdout: "ActiveState=active\nNextElapseUSecRealtime=Thu 2026-12-17 03:00:00 UTC\n"})
	deps := Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)}

	var s Screen = newCertsScreen(deps)
	s = runCmds(t, s, s.Init())
	v := s.View(90, 20)
	checkSize(t, fit(v, 90, 20), 90, 20)
	for _, want := range []string{"renewal timer active", "shop.ch", "10d", "Site      shop.ch"} {
		if !strings.Contains(v, want) {
			t.Fatalf("lacks %q:\n%s", want, v)
		}
	}

	s, cmd := s.Update(press("T"))
	s = runCmds(t, s, cmd)
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "certbot renew --non-interactive --no-random-sleep-on-renew --cert-name shop.ch --dry-run") {
		t.Fatal("test renewal not run")
	}

	s, _ = s.Update(press("d"))
	if !strings.Contains(s.View(90, 20), "goes back to HTTP only") {
		t.Fatalf("delete form:\n%s", s.View(90, 20))
	}
	s = typeText(t, s, "shop.ch")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, cmd = s.Update(press("enter"))
	_ = runCmds(t, s, cmd)
	b, _ := os.ReadFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"))
	if strings.Contains(string(b), "443") || !strings.Contains(strings.Join(f.Calls(), "\n"), "certbot delete --cert-name shop.ch") {
		t.Fatalf("site should be back on HTTP and the cert deleted:\n%s", b)
	}

	// Sites screen shows the days left.
	var ss Screen = newSitesScreen(deps)
	ss = runCmds(t, ss, ss.Init())
	if v := ss.View(90, 20); !strings.Contains(v, "HTTPS") {
		t.Fatalf("sites:\n%s", v)
	}
}

// Deleting one of a site's certificates takes only that name off HTTPS.
func TestCertPerDomain(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	site := sites.Site{Domain: "hub.ch", Aliases: []string{"a.org", "gone.org"}, User: "shop", Type: sites.Static, HTTPS: true, CertPerName: true, NoCert: []string{"gone.org"}}
	conf, _ := sites.RenderVhost(site, sites.VhostEnv{})
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/hub.ch.conf"), conf, 0o644)
	os.Symlink("/etc/nginx/sites-available/hub.ch.conf", filepath.Join(root, "etc/nginx/sites-enabled/hub.ch.conf"))
	exp := time.Now().Add(50 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05+00:00")
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("certbot certificates", sys.Result{Stdout: "  Certificate Name: a.org\n    Domains: a.org\n    Expiry Date: " + exp + " (VALID: 50 days)\n  Certificate Name: hub.ch\n    Domains: hub.ch\n    Expiry Date: " + exp + " (VALID: 50 days)\n"})
	deps := Deps{Runner: f, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root)}

	var ss Screen = newSitesScreen(deps)
	ss = runCmds(t, ss, ss.Init())
	v := ss.View(90, 30)
	checkSize(t, fit(v, 90, 30), 90, 30)
	for _, want := range []string{"partly", "one certificate per domain", "HTTP only gone.org"} {
		if !strings.Contains(v, want) {
			t.Errorf("sites: lacks %q:\n%s", want, v)
		}
	}
	ss, _ = ss.Update(press("h"))
	if v := ss.View(90, 30); !strings.Contains(v, "One per domain") {
		t.Errorf("https form:\n%s", v)
	}

	var s Screen = newCertsScreen(deps)
	s = runCmds(t, s, s.Init())
	s, _ = s.Update(press("d"))
	if v := s.View(90, 20); !strings.Contains(v, "a.org goes back to HTTP only") || !strings.Contains(v, "keep theirs") {
		t.Fatalf("delete form:\n%s", v)
	}
	s = typeText(t, s, "a.org")
	s, _ = s.Update(tea.KeyMsg{Type: tea.KeyDown})
	s, cmd := s.Update(press("enter"))
	_ = runCmds(t, s, cmd)
	b, _ := os.ReadFile(filepath.Join(root, "etc/nginx/sites-available/hub.ch.conf"))
	if c := strings.Join(f.Calls(), "\n"); !strings.Contains(string(b), "live/hub.ch/") || strings.Contains(string(b), "live/a.org/") || !strings.Contains(c, "certbot delete --cert-name a.org") {
		t.Fatalf("vhost:\n%s\n%s", b, c)
	}
}
