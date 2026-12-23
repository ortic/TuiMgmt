package runcloud

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// testdata/server holds the configuration of a real RunCloud server
// (hybrid stack, Laravel, PHP 8.2), without certificates and secrets.
func realServer(t *testing.T) []App {
	t.Helper()
	f := sys.NewRealFiles("testdata/server", t.TempDir())
	if !Present(f) {
		t.Fatal("RunCloud not detected")
	}
	apps, err := Scan(f)
	if err != nil {
		t.Fatal(err)
	}
	return apps
}

func TestScanRealServer(t *testing.T) {
	apps := realServer(t)
	if len(apps) != 1 {
		t.Fatalf("apps: %+v", apps)
	}
	a := apps[0]
	want := App{
		Name: "demo-app", User: "demo_app", Root: "/home/demo_app/webapps/demo-app",
		PublicPath: "public", Domains: []string{"card.example.com"},
		Preview: []string{"demo-app.abc123.p.runcloud.link"},
		HTTPS:   []string{"card.example.com"}, Stack: Hybrid, PHPVersion: "8.2", UploadMB: 256, MemoryMB: 256,
		DeployKey: "/opt/RunCloud/.ssh/demo_app_rsa",
	}
	if a.Name != want.Name || a.User != want.User || a.Root != want.Root || a.PublicPath != want.PublicPath ||
		!slices.Equal(a.Domains, want.Domains) || !slices.Equal(a.Preview, want.Preview) || !slices.Equal(a.HTTPS, want.HTTPS) ||
		a.Stack != want.Stack || a.PHPVersion != want.PHPVersion || a.UploadMB != want.UploadMB || a.MemoryMB != want.MemoryMB ||
		a.DeployKey != want.DeployKey {
		t.Errorf("got  %+v\nwant %+v", a, want)
	}
	if db, u, h := a.Database(); db != "demo_app" || u != "demo_app" || h != "localhost" {
		t.Errorf("database: %s %s %s", db, u, h)
	}
	notes := strings.Join(a.Notes, "\n")
	for _, w := range []string{"deploy key", "trailing slash redirect", "AddType text/cache-manifest .manifest"} {
		if !strings.Contains(notes, w) {
			t.Errorf("notes lack %q:\n%s", w, notes)
		}
	}
	if strings.Contains(notes, "RewriteEngine") || strings.Contains(notes, "index.php") {
		t.Errorf("Laravel's standard lines are noted:\n%s", notes)
	}

	s, sn, err := a.Site([]string{"8.5", "8.3", "8.4"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Domain != "card.example.com" || len(s.Aliases) != 0 || s.User != "demo_app" || s.Type != sites.PHP ||
		s.PHPVersion != "8.3" || !s.HTTPS || s.UploadMB != 256 || s.MemoryMB != 256 {
		t.Errorf("site: %+v", s)
	}
	if s.Dir() != "/home/demo_app/htdocs/card.example.com" {
		t.Error(s.Dir())
	}
	if j := strings.Join(sn, "\n"); !strings.Contains(j, "PHP 8.2 → 8.3") || !strings.Contains(j, "Apache") || !strings.Contains(j, "runcloud.link") {
		t.Errorf("site notes:\n%s", j)
	}
	if _, _, err := a.Site([]string{"8.1"}); err == nil {
		t.Error("PHP 8.1 only: no error")
	}
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScanNativeAndProxy(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"etc/nginx-rc/conf.d/default_server.conf":                  "server { listen 80 default_server; }",
		"etc/nginx-rc/conf.d/shop.conf":                            "include /etc/nginx-rc/conf.d/shop.domains.d/*.conf;",
		"etc/nginx-rc/conf.d/shop.d/main.conf":                     "root /home/shop/webapps/shop;\nclient_max_body_size 32m;\nlocation ~ \\.php$ { include /etc/nginx-rc/conf.d/shop.d/php.conf; }",
		"etc/nginx-rc/conf.d/shop.d/php.conf":                      "fastcgi_pass unix:/var/run/shop.sock;",
		"etc/nginx-rc/conf.d/shop.domains.d/shop.example.com.conf": "server {\n server_name shop.example.com www.shop.example.com;\n listen 80;\n}\n",
		"etc/php84rc/fpm.d/shop.conf":                              "[shop]\nuser = shop\nphp_admin_value[upload_max_filesize] = 64M\nphp_value[memory_limit] = 1G\n",
		"etc/nginx-rc/extra.d/shop.location.main.cache.conf":       "expires 1h;",
		"var/spool/cron/crontabs/shop":                             "* * * * * php artisan schedule:run",
		"etc/nginx-rc/conf.d/api.conf":                             "",
		"etc/nginx-rc/conf.d/api.d/main.conf":                      "root /home/api/webapps/api/public;\nlocation / { proxy_pass http://127.0.0.1:3000; }",
		"etc/nginx-rc/conf.d/api.domains.d/x.runcloud.link.conf":   "server { server_name api-x.runcloud.link; }",
		"etc/supervisor/conf.d/api-worker.conf":                    "[program:api]\ncommand=/home/api/webapps/api/server\nuser=api\n",
		"home/api/.keep":                                           "",
		"home/shop/.keep":                                          "",
	})
	apps, err := Scan(sys.NewRealFiles(root, t.TempDir()))
	if err != nil || len(apps) != 2 {
		t.Fatalf("%v %+v", err, apps)
	}
	api, shop := apps[0], apps[1]

	if shop.Stack != Native || shop.PHPVersion != "8.4" || shop.PublicPath != "" || shop.UploadMB != 32 || shop.MemoryMB != 1024 ||
		!slices.Equal(shop.Domains, []string{"shop.example.com", "www.shop.example.com"}) || len(shop.HTTPS) != 0 {
		t.Errorf("shop: %+v", shop)
	}
	n := strings.Join(shop.Notes, "\n")
	if !strings.Contains(n, "extra.d/shop.location.main.cache.conf") || !strings.Contains(n, "crontab") {
		t.Errorf("shop notes:\n%s", n)
	}
	s, sn, err := shop.Site([]string{"8.4"})
	if err != nil || s.PHPVersion != "8.4" || s.HTTPS || s.Aliases[0] != "www.shop.example.com" ||
		!strings.Contains(strings.Join(sn, "\n"), "its files go into public/") {
		t.Errorf("shop site: %+v %v %v", s, sn, err)
	}

	if api.Stack != Proxy || api.ProxyPort != 3000 || len(api.Domains) != 0 || api.Preview[0] != "api-x.runcloud.link" ||
		!strings.Contains(strings.Join(api.Notes, "\n"), "api-worker.conf") {
		t.Errorf("api: %+v", api)
	}
	if _, _, err := api.Site(nil); err == nil || !strings.Contains(err.Error(), "preview name") {
		t.Errorf("api without a domain: %v", err)
	}
}

// lms on the third server (2026-12-21): Laravel's front controller and
// the built SPA in dist/, a preview name on temp-site.link, and a copy of
// it under RunCloud's own user.
func TestScanDistWebRoot(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"etc/nginx-rc/conf.d/lms.conf":                                    "include /etc/nginx-rc/conf.d/lms.domains.d/*.conf;",
		"etc/nginx-rc/conf.d/lms.d/main.conf":                             "root /home/lms/webapps/lms/dist;\nlocation / { include /etc/nginx-rc/conf.d/lms.d/proxy.conf; }",
		"etc/nginx-rc/conf.d/lms.d/proxy.conf":                            "proxy_pass http://backend;",
		"etc/nginx-rc/conf.d/lms.domains.d/lms.abc.p.temp-site.link.conf": "server {\n server_name lms.abc.p.temp-site.link;\n listen 80;\n}\n",
		"etc/nginx-rc/conf.d/lms.domains.d/lms.example.conf":              "server {\n server_name www.lms.example;\n listen 80;\n}\n",
		"etc/php82rc/fpm.d/lms.conf":                                      "[lms]\nuser = lms\n",
		"etc/nginx-rc/conf.d/backup.conf":                                 "",
		"etc/nginx-rc/conf.d/backup.d/main.conf":                          "root /home/runcloud/webapps/backup/dist;",
		"etc/nginx-rc/conf.d/backup.domains.d/backup.example.conf":        "server {\n server_name backup.example;\n}\n",
		"home/lms/.keep":      "",
		"home/runcloud/.keep": "",
	})
	apps, err := Scan(sys.NewRealFiles(root, t.TempDir()))
	if err != nil || len(apps) != 2 {
		t.Fatalf("%v %+v", err, apps)
	}
	backup, lms := apps[0], apps[1]
	if lms.PublicPath != "dist" || !slices.Equal(lms.Domains, []string{"www.lms.example"}) || lms.Preview[0] != "lms.abc.p.temp-site.link" {
		t.Errorf("lms: %+v", lms)
	}
	lms.Domains = append(lms.Domains, "live.lms.example")
	lms.HTTPS = []string{"live.lms.example", "www.lms.example"}
	lms.Env = map[string]string{"APP_URL": "https://WWW.lms.example/"}
	s, _, err := lms.Site([]string{"8.3"})
	if err != nil || s.WebRoot != "dist" || s.Domain != "www.lms.example" || s.Public() != "/home/lms/htdocs/www.lms.example/dist" {
		t.Errorf("lms site: %+v %v", s, err)
	}
	if _, _, err := backup.Site([]string{"8.3"}); err == nil || !strings.Contains(err.Error(), "runcloud") {
		t.Errorf("app of the user runcloud: %v", err)
	}
	deep := lms
	deep.PublicPath = "app/public"
	if s, _, err := deep.Site([]string{"8.3"}); err != nil || s.Public() != "/home/lms/htdocs/www.lms.example/app/public" {
		t.Errorf("a web root deeper down: %+v %v", s, err)
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[string]int{"256m": 256, "512M": 512, "1g": 1024, "2048k": 2, "100": 1, "": 0, "x": 0} {
		if got := sizeMB(in); got != want {
			t.Errorf("sizeMB(%q) = %d, want %d", in, got, want)
		}
	}
	for _, c := range []struct {
		want string
		in   []string
		got  string
		ok   bool
	}{
		{"8.2", []string{"8.5", "8.3"}, "8.3", true},
		{"8.3", []string{"8.3"}, "8.3", true},
		{"8.10", []string{"8.9", "8.11"}, "8.11", true},
		{"8.6", []string{"8.5"}, "", false},
	} {
		if got, ok := pickPHP(c.want, c.in); got != c.got || ok != c.ok {
			t.Errorf("pickPHP(%s, %v) = %s %v", c.want, c.in, got, ok)
		}
	}
}

// A custom web app (location / filled in extra.d) is a proxy although
// RunCloud keeps a PHP pool for it; a web root may be deeper than one folder.
func TestScanCustomProxyAndDeepWebRoot(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"etc/nginx-rc/conf.d/hub.conf":                             "",
		"etc/nginx-rc/conf.d/hub.d/main.conf":                      "root /home/hub/webapps/hub/public;\nlocation / { include /etc/nginx-rc/extra.d/hub.location.root.*.conf; }",
		"etc/nginx-rc/conf.d/hub.domains.d/hub.example.com.conf":   "server {\n server_name hub.example.com;\n}\n",
		"etc/nginx-rc/extra.d/hub.location.root.hub.conf":          "proxy_pass         http://localhost:8080;",
		"etc/php85rc/fpm.d/hub.conf":                               "[hub]\nuser = hub\n",
		"etc/nginx-rc/conf.d/lang.conf":                            "",
		"etc/nginx-rc/conf.d/lang.d/main.conf":                     "root /home/lang/webapps/lang/web/public;\n",
		"etc/nginx-rc/conf.d/lang.d/php.conf":                      "fastcgi_pass unix:/var/run/lang.sock;",
		"etc/nginx-rc/conf.d/lang.domains.d/lang.example.com.conf": "server {\n server_name lang.example.com;\n}\n",
		"etc/nginx-rc/extra.d/lang.location.main-before.x.conf":    "location /api/ { proxy_pass http://127.0.0.1:9000; }",
		"etc/php85rc/fpm.d/lang.conf":                              "[lang]\nuser = lang\n",
	})
	apps, err := Scan(sys.NewRealFiles(root, t.TempDir()))
	if err != nil || len(apps) != 2 {
		t.Fatalf("%v %+v", err, apps)
	}
	hub, _, err := apps[0].Site([]string{"8.5"})
	if err != nil || hub.Type != sites.Proxy || hub.Port != 8080 {
		t.Errorf("hub: %+v %v", hub, err)
	}
	lang, _, err := apps[1].Site([]string{"8.5"})
	if err != nil || lang.Type != sites.PHP || lang.Public() != "/home/lang/htdocs/lang.example.com/web/public" {
		t.Errorf("lang: %+v %v", lang, err)
	}
	for _, bad := range []string{"../x", "web/..", "web//public", "/web", "web/", "web/.git"} {
		lang.WebRoot = bad
		if lang.Validate() == nil {
			t.Errorf("web root %q is accepted", bad)
		}
	}
}
