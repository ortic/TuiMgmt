package sites

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

func testManager(t *testing.T) (*Manager, *sys.FakeRunner, string) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/sites-available", "etc/nginx/sites-enabled", "etc/supervisor/conf.d", "etc/php/8.6/fpm/pool.d"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("id -u shop", sys.Result{ExitCode: 1, Stderr: "no such user"})
	f.On("getent group shop", sys.Result{ExitCode: 2})
	files := sys.NewRealFiles(root, "")
	sup := &supervisor.Manager{R: f, F: files, Dir: "/etc/supervisor/conf.d"}
	return &Manager{R: f, F: files, Sup: sup, NginxDir: "/etc/nginx", PHPDir: "/etc/php", IPv6: true}, f, root
}

func TestValidate(t *testing.T) {
	ok := Site{Domain: "shop.example.com", Aliases: []string{"www.shop.example.com"}, User: "shop", Type: Proxy, Port: 8001, StaticPath: "/static/"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []Site{
		{Domain: "shop.example.com;", User: "shop", Type: Static},
		{Domain: "a.ch", User: "root", Type: Static},
		{Domain: "a.ch", User: "shop", Type: Proxy, Port: 80},
		{Domain: "a.ch", User: "shop", Type: Proxy, Port: 8000, StaticPath: "/"},
		{Domain: "a.ch", User: "shop", Type: PHP},
		{Domain: "a.ch", User: "shop", Type: "cgi"},
		{Domain: "a.ch", User: "shop", Type: Static, WebRoot: ".."},
		{Domain: "a.ch", User: "shop", Type: Static, WebRoot: "a/../b"},
		{Domain: "a.ch", Type: Redirect, Target: "https://b.ch", WebRoot: "dist"},
	}
	for _, s := range bad {
		if s.Validate() == nil {
			t.Errorf("should fail: %+v", s)
		}
	}
	if u := validate.UserFromDomain("www.my-shop.co.uk"); u != "my-shop" {
		t.Errorf("user %q", u)
	}
	if u := validate.UserFromDomain("123.ch"); u != "site123" {
		t.Errorf("user %q", u)
	}
}

func TestRenderVhost(t *testing.T) {
	s := Site{Domain: "shop.ch", Aliases: []string{"www.shop.ch"}, User: "shop", Type: Proxy, Port: 8001, StaticPath: "/static/"}
	b, err := RenderVhost(s, VhostEnv{IPv6: true})
	if err != nil {
		t.Fatal(err)
	}
	c := string(b)
	for _, want := range []string{"server_name shop.ch www.shop.ch;", "listen [::]:80;", "proxy_pass http://127.0.0.1:8001;",
		"alias /home/shop/htdocs/shop.ch/public/;", "Connection $connection_upgrade", "root /var/www/acme;"} {
		if !strings.Contains(c, want) {
			t.Errorf("proxy vhost lacks %q:\n%s", want, c)
		}
	}
	got, ok := parseVhost(c)
	if !ok || got.Port != 8001 || got.Aliases[0] != "www.shop.ch" {
		t.Fatalf("parse back: %+v %v", got, ok)
	}
	b, _ = RenderVhost(Site{Domain: "d.ch", User: "d", Type: PHP, PHPVersion: "8.6", WebRoot: "dist"}, VhostEnv{})
	if c := string(b); !strings.Contains(c, "root /home/d/htdocs/d.ch/dist;") {
		t.Errorf("php vhost with web root dist:\n%s", c)
	} else if got, ok := parseVhost(c); !ok || got.WebRoot != "dist" {
		t.Errorf("web root parsed back: %+v", got)
	}
	b, _ = RenderVhost(Site{Domain: "p.ch", User: "p", Type: PHP, PHPVersion: "8.6"}, VhostEnv{})
	if c := string(b); !strings.Contains(c, "fastcgi_pass unix:/run/php/p-ch.sock;") || strings.Contains(c, "[::]") {
		t.Errorf("php vhost:\n%s", c)
	}
}

func TestCreateListDelete(t *testing.T) {
	m, f, root := testManager(t)
	ctx := context.Background()
	f.On("ss -Hltnp", sys.Result{Stdout: "LISTEN 0 4096 127.0.0.1:8000 0.0.0.0:*\n"})
	port, err := m.FreePort(ctx)
	if err != nil || port != 8001 {
		t.Fatalf("free port %d %v", port, err)
	}
	s := Site{Domain: "Shop.CH", User: "shop", Type: Proxy, Port: port}
	if err := m.Create(ctx, s, CreateOptions{App: true, Binary: "server", Health: "/health"}); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	for _, want := range []string{"useradd --create-home --home-dir /home/shop --shell /usr/sbin/nologin --user-group shop",
		"usermod -aG shop www-data", `runuser -u shop -- sh -c 'install -d -m 750 -- "$@"' sh /home/shop/htdocs /home/shop/htdocs/shop.ch /home/shop/htdocs/shop.ch/public /home/shop/htdocs/shop.ch/app`,
		"nginx -t", "systemctl reload nginx", "supervisorctl -c /etc/supervisor/supervisord.conf update shop-ch"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if target, _ := os.Readlink(filepath.Join(root, "etc/nginx/sites-enabled/shop.ch.conf")); target != "/etc/nginx/sites-available/shop.ch.conf" {
		t.Errorf("link %q", target)
	}
	conf, _ := os.ReadFile(filepath.Join(root, "etc/supervisor/conf.d/shop-ch.conf"))
	if !strings.Contains(string(conf), "autostart=false") || !strings.Contains(string(conf), `PORT="8001"`) {
		t.Errorf("supervisor conf without binary:\n%s", conf)
	}

	ss, err := m.List()
	if err != nil || len(ss) != 1 || !ss[0].Managed || !ss[0].Enabled || ss[0].Domain != "shop.ch" {
		t.Fatalf("list %+v %v", ss, err)
	}
	if err := m.Create(ctx, Site{Domain: "x.ch", Aliases: []string{"shop.ch"}, User: "x", Type: Static}, CreateOptions{}); err == nil {
		t.Fatal("a name used by another site must be refused")
	}

	if err := m.SetEnabled(ctx, ss[0], false); err != nil {
		t.Fatal(err)
	}
	if ss, _ = m.List(); ss[0].Enabled {
		t.Fatal("should be disabled")
	}

	if err := m.Delete(ctx, ss[0], DeleteOptions{Files: true}); err != nil {
		t.Fatal(err)
	}
	if ss, _ = m.List(); len(ss) != 0 {
		t.Fatalf("site still listed: %+v", ss)
	}
	calls = strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, `runuser -u shop -- sh -c 'rm -rf -- "$1"' sh /home/shop/htdocs/shop.ch`) || strings.Contains(calls, "userdel") {
		t.Errorf("delete calls:\n%s", calls)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/supervisor/conf.d/shop-ch.conf")); !os.IsNotExist(err) {
		t.Error("supervisor conf should be gone")
	}
}

func TestCreateRollsBackOnNginxError(t *testing.T) {
	m, f, root := testManager(t)
	f.On("nginx -t", sys.Result{ExitCode: 1, Stderr: "bad"})
	err := m.Create(context.Background(), Site{Domain: "shop.ch", User: "shop", Type: Static}, CreateOptions{})
	if err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Lstat(filepath.Join(root, "etc/nginx/sites-enabled/shop.ch.conf")); !os.IsNotExist(err) {
		t.Error("link should be rolled back")
	}
	if _, err := os.Stat(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf")); !os.IsNotExist(err) {
		t.Error("conf should be rolled back")
	}
}

func TestUnmanagedAndPHP(t *testing.T) {
	m, _, root := testManager(t)
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/legacy"), []byte("server {\n  server_name old.ch www.old.ch;\n}\n"), 0o644)
	os.WriteFile(filepath.Join(root, "etc/nginx/sites-available/default"), []byte("server {}\n"), 0o644)
	ss, _ := m.List()
	if len(ss) != 1 || ss[0].Managed || ss[0].Domain != "old.ch" || ss[0].Enabled {
		t.Fatalf("%+v", ss)
	}
	if err := m.Delete(context.Background(), ss[0], DeleteOptions{}); err == nil {
		t.Fatal("unmanaged sites must not be deleted")
	}
	if v := m.PHPVersions(); len(v) != 1 || v[0] != "8.6" {
		t.Fatalf("php versions %v", v)
	}
	if p := string(RenderPool(Site{Domain: "p.ch", User: "p", Type: PHP, PHPVersion: "8.6"})); !strings.Contains(p, "[p-ch]") || !strings.Contains(p, "open_basedir] = /home/p/htdocs/p.ch/:/tmp/:/var/lib/php/sessions/\n") {
		t.Fatalf("pool:\n%s", p)
	}
}

func TestHTTPS(t *testing.T) {
	if !NginxHasHTTP2On("nginx version: nginx/1.26.3") || NginxHasHTTP2On("nginx version: nginx/1.22.1") || !NginxHasHTTP2On("nginx/1.25.1") {
		t.Fatal("nginx version check")
	}
	s := Site{Domain: "shop.ch", User: "shop", Type: Proxy, Port: 8001, HTTPS: true, HSTS: true}
	b, _ := RenderVhost(s, VhostEnv{IPv6: true})
	c := string(b)
	for _, want := range []string{"return 301 https://$host$request_uri;", "listen [::]:443 ssl http2;",
		"ssl_certificate     /etc/letsencrypt/live/shop.ch/fullchain.pem;", "Strict-Transport-Security", "proxy_pass http://127.0.0.1:8001;"} {
		if !strings.Contains(c, want) {
			t.Errorf("lacks %q:\n%s", want, c)
		}
	}
	b, _ = RenderVhost(s, VhostEnv{HTTP2On: true})
	if c := string(b); !strings.Contains(c, "listen 443 ssl;") || !strings.Contains(c, "http2 on;") {
		t.Errorf("new nginx:\n%s", c)
	}

	m, f, root := testManager(t)
	m.Certs = certs.NewManager(f, m.F, "a@b.ch")
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "shop.ch", User: "shop", Type: Static}, CreateOptions{HTTPS: true, TLS: HTTPSOptions{SkipDNS: true}}); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"))
	if !strings.Contains(string(conf), "listen 443 ssl") || !strings.Contains(string(conf), `"https":true`) {
		t.Fatalf("not https:\n%s", conf)
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "certbot certonly --webroot -w /var/www/acme --cert-name shop.ch") || !strings.Contains(calls, "--email a@b.ch") {
		t.Fatalf("certbot not called:\n%s", calls)
	}
	ss, _ := m.List()
	if err := m.DisableHTTPS(ctx, ss[0], true); err != nil {
		t.Fatal(err)
	}
	conf, _ = os.ReadFile(filepath.Join(root, "etc/nginx/sites-available/shop.ch.conf"))
	if strings.Contains(string(conf), "443") || !strings.Contains(strings.Join(f.Calls(), "\n"), "certbot delete --cert-name shop.ch") {
		t.Fatalf("still https:\n%s", conf)
	}
	ss, _ = m.List()
	if err := m.SetEnabled(ctx, ss[0], false); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableHTTPS(ctx, ss[0], HTTPSOptions{SkipDNS: true}); err == nil {
		t.Fatal("a disabled site can't get a certificate")
	}
}

func TestLimits(t *testing.T) {
	s := Site{Domain: "shop.ch", User: "shop", Type: PHP, PHPVersion: "8.6"}
	plain, _ := RenderVhost(s, VhostEnv{})
	if strings.Contains(string(plain), "client_max_body_size") || !strings.Contains(string(RenderPool(s)), "upload_max_filesize] = 64M") ||
		strings.Contains(string(RenderPool(s)), "memory_limit") {
		t.Fatal("defaults must not change the configs")
	}
	s.UploadMB, s.MemoryMB = 512, 256
	v, _ := RenderVhost(s, VhostEnv{})
	pool := string(RenderPool(s))
	if !strings.Contains(string(v), "client_max_body_size 512m;") || !strings.Contains(pool, "post_max_size] = 512M") || !strings.Contains(pool, "memory_limit] = 256M") {
		t.Fatalf("limits missing:\n%s\n%s", v, pool)
	}
	s.MemoryMB = 5
	if s.Validate() == nil {
		t.Fatal("accepted 5 MB of memory")
	}
}

func TestRate(t *testing.T) {
	s := Site{Domain: "shop.ch", Aliases: []string{"www.shop.ch"}, User: "shop", Type: Proxy, Port: 8001, HTTPS: true, CertPerName: true}
	if v, _ := RenderVhost(s, VhostEnv{}); strings.Contains(string(v), "limit_req") {
		t.Fatalf("a limit nobody set:\n%s", v)
	}
	s.Rate = 10
	b, err := RenderVhost(s, VhostEnv{})
	if err != nil {
		t.Fatal(err)
	}
	v := string(b)
	// One zone for the site, used by the server block of each name.
	if strings.Count(v, "\nlimit_req_zone $binary_remote_addr zone=tm_shop-ch:10m rate=10r/s;\n") != 1 ||
		strings.Count(v, "limit_req zone=tm_shop-ch burst=40 nodelay;") != 2 {
		t.Fatalf("limit:\n%s", v)
	}
	s.Rate = -1
	if s.Validate() == nil {
		t.Fatal("accepted -1")
	}
	if (Site{Domain: "a.ch", Type: Redirect, Target: "https://b.ch", Rate: 5}).Validate() == nil {
		t.Fatal("accepted a limit for a redirect")
	}
}

func TestCanonicalRedirect(t *testing.T) {
	s := Site{Domain: "shop.ch", Aliases: []string{"www.shop.ch"}, User: "shop", Type: Static, Canonical: "www.shop.ch"}
	v, err := RenderVhost(s, VhostEnv{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"if ($host != www.shop.ch)", "return 301 http://www.shop.ch$request_uri;", `acme-challenge/")`} {
		if !strings.Contains(string(v), want) {
			t.Errorf("lacks %q:\n%s", want, v)
		}
	}
	s.HTTPS = true
	v, _ = RenderVhost(s, VhostEnv{})
	if !strings.Contains(string(v), "return 301 https://www.shop.ch$request_uri;") || strings.Contains(string(v), "$tm_redirect") {
		t.Errorf("https:\n%s", v)
	}
	for _, bad := range []Site{
		{Domain: "shop.ch", User: "shop", Type: Static, Canonical: "shop.ch"},
		{Domain: "shop.ch", Aliases: []string{"www.shop.ch"}, User: "shop", Type: Static, Canonical: "evil.ch"},
		{Domain: "shop.ch", Aliases: []string{"shop.ch"}, User: "shop", Type: Static},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestNodeAndQueuePrograms(t *testing.T) {
	s := Site{Domain: "api.ch", User: "api", Type: Proxy, Port: 8001}
	p := s.NodeProgram("", "/health")
	if p.Command != "/usr/bin/node /home/api/htdocs/api.ch/app/server.js" || p.Requires != "/home/api/htdocs/api.ch/app/server.js" || p.Binary != "" || p.Port != 8001 {
		t.Errorf("node: %+v", p)
	}
	q := Site{Domain: "blog.ch", User: "blog", Type: PHP, PHPVersion: "8.6"}.QueueProgram(2, "high,default")
	if q.Name != "blog-ch-queue" || q.Command != "/usr/bin/php8.6 artisan queue:work --sleep=3 --tries=3 --max-time=3600 --queue=high,default" || q.Numprocs != 2 || q.Site != "blog.ch" {
		t.Errorf("queue: %+v", q)
	}
	for _, bad := range []string{"a b", "a;b", ",a", "a,"} {
		if ValidQueue(bad) == nil {
			t.Errorf("queue %q accepted", bad)
		}
	}
}

func TestCustomDirectives(t *testing.T) {
	s := Site{Domain: "shop.ch", User: "shop", Type: Static}
	conf, _ := RenderVhost(s, VhostEnv{})
	if !strings.Contains(string(conf), "include /etc/nginx/tuimgmt/custom/shop.ch/*.conf;") {
		t.Fatalf("no include:\n%s", conf)
	}
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := NewManager(f, sys.NewRealFiles(root, ""), nil)
	s.Managed, s.Conf = true, "/etc/nginx/sites-available/shop.ch.conf"
	// an old vhost without the include gets it
	inc := "    include /etc/nginx/tuimgmt/custom/shop.ch/*.conf;\n"
	m.F.WriteFile(s.Conf, []byte(strings.Replace(string(conf), inc, "", 1)), 0o644)
	if err := m.SetCustom(context.Background(), s, "add_header X-Test 1;"); err != nil {
		t.Fatal(err)
	}
	if c, _ := m.Custom(s); c != "add_header X-Test 1;\n" {
		t.Errorf("custom: %q", c)
	}
	if b, _ := m.F.ReadFile(s.Conf); !strings.Contains(string(b), "custom/shop.ch/*.conf") {
		t.Errorf("vhost not rewritten:\n%s", b)
	}
	// nginx -t fails: the old directives come back
	f.On("nginx -t", sys.Result{ExitCode: 1, Stderr: "bad"})
	if err := m.SetCustom(context.Background(), s, "broken"); err == nil {
		t.Fatal("broken accepted")
	}
	if c, _ := m.Custom(s); c != "add_header X-Test 1;\n" {
		t.Errorf("not rolled back: %q", c)
	}
	f.On("nginx -t", sys.Result{})
	if err := m.SetCustom(context.Background(), s, "  \n"); err != nil || m.F.Exists(s.CustomFile()) {
		t.Errorf("empty should remove: %v", err)
	}
}
