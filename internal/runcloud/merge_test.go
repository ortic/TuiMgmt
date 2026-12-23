package runcloud

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// One Laravel project behind 21 RunCloud apps, one per domain, as on a real
// server: one site with every name.
func TestMergeManyApps(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{"home/hub/webapps/hub/.env": "APP_URL=https://hub.example.com\nDB_DATABASE=hub\n"}
	add := func(app, public string, domains ...string) {
		files["etc/nginx-rc/conf.d/"+app+".conf"] = ""
		files["etc/nginx-rc/conf.d/"+app+".d/main.conf"] = "root " + public + ";\nlocation / { fastcgi_pass unix:/x; }"
		for _, d := range domains {
			files["etc/nginx-rc/conf.d/"+app+".domains.d/"+d+".conf"] = "server { listen 443 ssl; server_name " + d + "; ssl_certificate x; }"
		}
		files["etc/php83rc/fpm.d/"+app+".conf"] = "[" + app + "]\nuser = hub\nphp_admin_value[memory_limit] = 256M\n"
	}
	for i := range 20 {
		add(fmt.Sprintf("hub-%02d", i), "/home/hub/webapps/hub/public", fmt.Sprintf("client-%02d.example.org", i))
	}
	add("hub-main", "/home/hub/webapps/hub/public", "hub.example.com", "dead.example.net")
	add("other", "/home/hub/webapps/other/public", "other.example.com")
	files["etc/nginx-rc/extra.d/hub-03.location.main.x.conf"] = "expires 1h;"
	write(t, root, files)
	apps, err := Scan(sys.NewRealFiles(root, t.TempDir()))
	if err != nil || len(apps) != 22 {
		t.Fatalf("%v, %d apps", err, len(apps))
	}
	// The .env is the project's: every app has it (the scan reads it only
	// as the files' owner).
	for i := range apps {
		if strings.HasPrefix(apps[i].Name, "hub") {
			apps[i].Env = map[string]string{"APP_URL": "https://hub.example.com"}
		}
	}
	m := Merge(Without(apps, []string{"dead.example.net"}))
	if len(m) != 2 || m[0].Name != "hub-main" || len(m[0].Merged) != 20 || m[1].Name != "other" || m[1].Merged != nil {
		t.Fatalf("merged: %+v", m)
	}
	s, _, err := m[0].Site([]string{"8.3"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Domain != "hub.example.com" || len(s.Aliases) != 20 || !s.HTTPS || s.MemoryMB != 256 || s.Type != sites.PHP ||
		slices.Contains(s.Names(), "dead.example.net") || !slices.Contains(s.Names(), "client-19.example.org") {
		t.Errorf("site: %+v", s)
	}
	if o, _, _ := m[1].Site([]string{"8.3"}); !s.CertPerName || o.CertPerName {
		t.Errorf("a certificate per name: %v for the joined apps, %v for one app", s.CertPerName, o.CertPerName)
	}
	if !strings.Contains(strings.Join(m[0].Notes, "\n"), "hub-03.location.main.x.conf") {
		t.Errorf("a joined app's notes are lost: %q", m[0].Notes)
	}
	if len(apps[0].Domains) != 1 {
		t.Errorf("the scanned apps changed: %+v", apps[0])
	}
}

func TestMergeDifferences(t *testing.T) {
	r := "/home/a/webapps/shop"
	m := Merge([]App{
		{Name: "x", User: "a", Root: r, PublicPath: "public", Stack: Native, PHPVersion: "8.4", Domains: []string{"x.ch"}, UploadMB: 64, Notes: []string{"same"}},
		{Name: "shop", User: "a", Root: r, PublicPath: "public", Stack: Hybrid, PHPVersion: "8.3", Domains: []string{"shop.ch"}, UploadMB: 32, Notes: []string{"same"}},
		{Name: "dist", User: "a", Root: r, PublicPath: "dist", Stack: Native, Domains: []string{"d.ch"}},
		{Name: "static", User: "a", Root: r, PublicPath: "public", Stack: Static, Domains: []string{"s.ch"}},
		{Name: "p1", User: "a", Root: r, PublicPath: "public", Stack: Proxy, ProxyPort: 1, Domains: []string{"p1.ch"}},
		{Name: "p2", User: "a", Root: r, PublicPath: "public", Stack: Proxy, ProxyPort: 2, Domains: []string{"p2.ch"}},
		{Name: "bad1"}, {Name: "bad2"},
	})
	if len(m) != 7 {
		t.Fatalf("%d apps: %+v", len(m), m)
	}
	a := m[0]
	if a.Name != "shop" || a.PHPVersion != "8.3" || a.Stack != Hybrid || a.UploadMB != 64 || !slices.Equal(a.Domains, []string{"shop.ch", "x.ch"}) ||
		len(a.Notes) != 2 || !strings.Contains(a.Notes[1], "x has PHP 8.4") {
		t.Errorf("merged: %+v", a)
	}
}

func TestSkip(t *testing.T) {
	apps := []App{{Name: "a", Domains: []string{"a.ch", "www.a.ch"}, HTTPS: []string{"a.ch"}}, {Name: "b", Domains: []string{"b.ch"}}, {Name: "preview"}}
	f := sys.NewRealFiles(t.TempDir(), "")
	st := LoadState(f)
	if err := SetSkip(&st, apps, []string{"nope"}, false); err == nil {
		t.Error("an unknown name is accepted")
	}
	if err := SetSkip(&st, apps, []string{"a.ch", "b.ch"}, false); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(f); err != nil {
		t.Fatal(err)
	}
	st = LoadState(f)
	got := Without(apps, st.Skip)
	if len(got) != 2 || !slices.Equal(got[0].Domains, []string{"www.a.ch"}) || len(got[0].HTTPS) != 0 || got[1].Name != "preview" {
		t.Errorf("without %q: %+v", st.Skip, got)
	}
	if got := Without(apps, []string{"a"}); len(got) != 2 || got[0].Name != "b" {
		t.Errorf("without app a: %+v", got)
	}
	if err := SetSkip(&st, apps, []string{"b.ch"}, true); err != nil || !slices.Equal(st.Skip, []string{"a.ch"}) {
		t.Errorf("undo: %v %q", err, st.Skip)
	}
	st.Phase = PhaseStaged
	if err := SetSkip(&st, apps, []string{"b"}, false); err == nil {
		t.Error("skip after stage")
	}
}
