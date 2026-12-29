package sites

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/certs"
)

func TestSameProgramName(t *testing.T) {
	m, _, _ := testManager(t)
	ctx := context.Background()
	for i, d := range []string{"my-shop.ch", "my.shop.ch"} {
		if err := m.Create(ctx, Site{Domain: d, User: "shop", Type: Proxy, Port: 8001 + i}, CreateOptions{App: true, Binary: "server"}); err != nil {
			t.Fatal(err)
		}
	}
	ss, _ := m.List()
	if len(ss) != 2 || ss[0].ProgramName() != "my-shop-ch" || ss[1].ProgramName() != "my-shop-ch-2" {
		t.Fatalf("%+v", ss)
	}
	// deleting the second leaves the first's app alone
	if err := m.Delete(ctx, ss[1], DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if p, ok := m.Sup.Get("my-shop-ch"); !ok || p.Site != "my-shop.ch" {
		t.Error("the other site's program is gone")
	}
	if _, ok := m.Sup.Get("my-shop-ch-2"); ok {
		t.Error("its own program should be gone")
	}
	long, err := m.WithProgram(Site{Domain: strings.Repeat("abcdefghi.", 7) + "ch", User: "x", Type: Static})
	if err != nil || len(long.queueName()) > 64 || long.Validate() != nil {
		t.Errorf("long domain: %s %v", long.ProgramName(), err)
	}
}

func TestPortTaken(t *testing.T) {
	m, _, _ := testManager(t)
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "a.ch", User: "shop", Type: Proxy, Port: 8001}, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	err := m.Create(ctx, Site{Domain: "b.ch", User: "shop", Type: Proxy, Port: 8001}, CreateOptions{})
	if err == nil || !strings.Contains(err.Error(), "used by the site a.ch") {
		t.Fatalf("same port accepted: %v", err)
	}
	b := Site{Domain: "b.ch", User: "shop", Type: Proxy, Port: 8002}
	if err := m.Create(ctx, b, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ss, _ := m.List()
	b = ss[1]
	b.Port = 8001
	if err := m.Edit(ctx, ss[1], b, true); err == nil {
		t.Error("edit to the same port accepted")
	}
}

func TestRemovedAliasLeavesCertificate(t *testing.T) {
	m, f, _ := testManager(t)
	m.Certs = certs.NewManager(f, m.F, "a@b.ch")
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "shop.ch", Aliases: []string{"www.shop.ch"}, User: "shop", Type: Static}, CreateOptions{HTTPS: true, TLS: HTTPSOptions{SkipDNS: true}}); err != nil {
		t.Fatal(err)
	}
	ss, _ := m.List()
	n := len(f.Calls())
	s := ss[0]
	s.Aliases = nil
	if err := m.Edit(ctx, ss[0], s, true); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Calls()[n:] {
		if strings.HasPrefix(c, "certbot certonly") && !strings.Contains(c, "www.shop.ch") {
			return
		}
	}
	t.Errorf("certificate not renewed without the alias:\n%s", strings.Join(f.Calls()[n:], "\n"))
}

func TestRepairSeparatesPrograms(t *testing.T) {
	m, _, root := testManager(t)
	ctx := context.Background()
	// as an older version left them: two sites, one program
	a := Site{Domain: "my-shop.ch", User: "shop", Type: Proxy, Port: 8001, Enabled: true, Managed: true}
	b := Site{Domain: "my.shop.ch", User: "shop", Type: Proxy, Port: 8002, Enabled: true, Managed: true}
	for _, s := range []Site{a, b} {
		v, err := RenderVhost(s, VhostEnv{IPv6: true})
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(root, "etc/nginx/sites-available", s.Domain+".conf"), v, 0o644)
		os.Symlink("/etc/nginx/sites-available/"+s.Domain+".conf", filepath.Join(root, "etc/nginx/sites-enabled", s.Domain+".conf"))
	}
	if _, err := m.Sup.Apply(ctx, b.Program("server", "")); err != nil { // the second one overwrote it
		t.Fatal(err)
	}
	n, err := m.Repair(ctx)
	if err != nil || n == 0 {
		t.Fatalf("%d %v", n, err)
	}
	ss, _ := m.List()
	if ss[0].ProgramName() != "my-shop-ch-2" || ss[1].ProgramName() != "my-shop-ch" || !ss[0].Enabled {
		t.Fatalf("%+v", ss)
	}
	if p, ok := m.Sup.Get("my-shop-ch-2"); !ok || p.Port != 8001 || p.Site != "my-shop.ch" {
		t.Errorf("%+v", p)
	}
	if n, err := m.Repair(ctx); err != nil || n != 0 {
		t.Errorf("second run: %d changes, %v", n, err)
	}
}

func TestRepairRewritesPools(t *testing.T) {
	m, f, root := testManager(t)
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "p.ch", User: "shop", Type: PHP, PHPVersion: "8.6"}, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "etc/php/8.6/fpm/pool.d/p-ch.conf")
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// as v1.9.0 wrote it
	os.WriteFile(p, []byte(strings.Replace(string(want), ":/var/lib/php/sessions/", "", 1)), 0o644)
	calls := len(f.Calls())
	if n, err := m.Repair(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(want) {
		t.Errorf("pool:\n%s", b)
	}
	if c := strings.Join(f.Calls()[calls:], "\n"); !strings.Contains(c, "php-fpm8.6 -t") || !strings.Contains(c, "systemctl reload php8.6-fpm") {
		t.Errorf("not tested and reloaded:\n%s", c)
	}
	if n, err := m.Repair(ctx); err != nil || n != 0 {
		t.Errorf("second run: %d changes, %v", n, err)
	}
}

func TestVhostClosesSymlinksAndDotfiles(t *testing.T) {
	b, err := RenderVhost(Site{Domain: "a.ch", User: "shop", Type: Proxy, Port: 8001, StaticPath: "/static/", HTTPS: true}, VhostEnv{})
	if err != nil {
		t.Fatal(err)
	}
	c := string(b)
	if strings.Count(c, "disable_symlinks if_not_owner from=/home/shop;") != 2 {
		t.Errorf("symlinks in htdocs aren't checked:\n%s", c)
	}
	_, static, _ := strings.Cut(c, "location ^~ /static/")
	if static, _, _ = strings.Cut(static, "proxy_pass"); !strings.Contains(static, `location ~ /\.(?!well-known)`) {
		t.Errorf("dotfiles below the static path are public:\n%s", c)
	}
}
