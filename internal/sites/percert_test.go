package sites

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/sys"
)

func certList(cs map[string]string, days int) sys.Result {
	exp := time.Now().Add(time.Duration(days)*24*time.Hour + time.Hour).UTC().Format("2006-01-02 15:04:05+00:00")
	out := ""
	for n, d := range cs {
		out += fmt.Sprintf("  Certificate Name: %s\n    Domains: %s\n    Expiry Date: %s (VALID: %d days)\n", n, d, exp, days)
	}
	return sys.Result{Stdout: out}
}

// blocks are the server blocks of a vhost.
func blocks(conf string) []string { return strings.Split(conf, "\nserver {")[1:] }

func TestCertPerName(t *testing.T) {
	m, f, root := testManager(t)
	m.Certs = certs.NewManager(f, m.F, "a@b.ch")
	here := map[string]bool{"hub.ch": true, "a.org": true}
	m.Certs.LocalIPs = func(context.Context) ([]net.IP, error) { return []net.IP{net.ParseIP("192.0.2.1")}, nil }
	m.Certs.Resolve = func(_ context.Context, h string) ([]net.IP, error) {
		if here[h] {
			return []net.IP{net.ParseIP("192.0.2.1")}, nil
		}
		return nil, errors.New("no such host")
	}
	ctx := context.Background()
	conf := func() string {
		b, _ := os.ReadFile(filepath.Join(root, "etc/nginx/sites-available/hub.ch.conf"))
		return string(b)
	}
	since := func(n int) string { return strings.Join(f.Calls()[n:], "\n") }

	// one name without DNS: the others get theirs
	err := m.Create(ctx, Site{Domain: "hub.ch", Aliases: []string{"a.org", "gone.org"}, User: "shop", Type: Static, CertPerName: true}, CreateOptions{HTTPS: true})
	var mc *MissingCerts
	if !errors.As(err, &mc) || len(mc.Reasons) != 1 || !strings.Contains(err.Error(), "gone.org: has no DNS record") || strings.Contains(err.Error(), "HTTPS failed") {
		t.Fatalf("err = %v", err)
	}
	s, _ := m.Get("hub.ch")
	if !s.HTTPS || !slices.Equal(s.CertNames(), []string{"hub.ch", "a.org"}) || s.HasCert("gone.org") {
		t.Fatalf("site: %+v", s)
	}
	bs := blocks(conf())
	if len(bs) != 4 || !strings.Contains(bs[0], "server_name hub.ch a.org;") || !strings.Contains(bs[0], "return 301 https://$host") ||
		!strings.Contains(bs[1], "live/hub.ch/") || !strings.Contains(bs[2], "live/a.org/") || !strings.Contains(bs[2], "server_name a.org;") ||
		!strings.Contains(bs[3], "server_name gone.org;") || strings.Contains(bs[3], "443") || !strings.Contains(bs[3], "acme-challenge") || !strings.Contains(bs[3], "root /home/shop") {
		t.Fatalf("vhost:\n%s", conf())
	}
	if c := since(0); !strings.Contains(c, "--cert-name a.org --non-interactive") || strings.Contains(c, "--cert-name gone.org") || strings.Contains(c, "-d hub.ch -d") {
		t.Fatalf("certbot:\n%s", c)
	}

	// its DNS is fixed: only that one is asked for
	here["gone.org"] = true
	f.On("certbot certificates", certList(map[string]string{"hub.ch": "hub.ch", "a.org": "a.org"}, 80))
	n := len(f.Calls())
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{}); err != nil {
		t.Fatal(err)
	}
	if c := since(n); strings.Count(c, "certbot certonly") != 1 || !strings.Contains(c, "--cert-name gone.org") {
		t.Fatalf("again:\n%s", c)
	}
	if s, _ = m.Get("hub.ch"); len(s.NoCert) != 0 || len(s.CertNames()) != 3 {
		t.Fatalf("site: %+v", s)
	}

	// certbot busy: nothing may change
	f.On("certbot certificates", sys.Result{ExitCode: 1, Stderr: "Another instance of Certbot is already running."})
	before := conf()
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{}); err == nil || errors.As(err, &mc) || conf() != before {
		t.Fatalf("certbot busy: %v", err)
	}

	// DNS gone, but the certificate still valid: kept
	f.On("certbot certificates", certList(map[string]string{"hub.ch": "hub.ch", "a.org": "a.org", "gone.org": "gone.org"}, 20))
	delete(here, "gone.org")
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{}); err != nil {
		t.Fatal(err)
	}

	// edit: a new name that fails, and one that goes with its certificate
	ns := s
	ns.Aliases = []string{"a.org", "new.org"}
	n = len(f.Calls())
	if err := m.Edit(ctx, s, ns, false); !errors.As(err, &mc) || !strings.Contains(err.Error(), "new.org") {
		t.Fatalf("edit: %v", err)
	}
	if c := since(n); !strings.Contains(c, "certbot delete --cert-name gone.org") || strings.Contains(c, "certonly") {
		t.Fatalf("edit:\n%s", c)
	}
	s, _ = m.Get("hub.ch")
	if !slices.Equal(s.NoCert, []string{"new.org"}) {
		t.Fatalf("site: %+v", s)
	}

	// removing the names with certificates may not leave HTTPS without one
	if err := m.DropCert(ctx, s, "hub.ch"); err != nil {
		t.Fatal(err)
	}
	s, _ = m.Get("hub.ch")
	ns = s
	ns.Aliases = []string{"new.org"}
	if err := m.Edit(ctx, s, ns, true); err == nil {
		t.Fatal("HTTPS without a certificate accepted")
	}
	if !slices.Equal(s.CertNames(), []string{"a.org"}) {
		t.Fatalf("site: %+v", s)
	}

	// the last one: the site is back on HTTP
	if err := m.DropCert(ctx, s, "a.org"); err != nil {
		t.Fatal(err)
	}
	if s, _ = m.Get("hub.ch"); s.HTTPS || len(s.NoCert) != 0 || strings.Contains(conf(), "443") {
		t.Fatalf("site: %+v", s)
	}
	// nobody's DNS: an error, nothing changes
	clear(here)
	f.On("certbot certificates", sys.Result{})
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{}); err == nil || errors.As(err, &mc) || strings.Contains(conf(), "443") {
		t.Fatalf("no DNS at all: %v", err)
	}
}

// From one certificate to one per name and back: every name is always in a
// certificate nginx has loaded.
func TestCertPerNameSwitch(t *testing.T) {
	m, f, _ := testManager(t)
	m.Certs = certs.NewManager(f, m.F, "")
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "hub.ch", Aliases: []string{"a.org"}, User: "shop", Type: Static}, CreateOptions{HTTPS: true, TLS: HTTPSOptions{SkipDNS: true}}); err != nil {
		t.Fatal(err)
	}
	f.On("certbot certificates", certList(map[string]string{"hub.ch": "hub.ch a.org"}, 80))
	s, _ := m.Get("hub.ch")
	yes, no := true, false
	n := len(f.Calls())
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{SkipDNS: true, PerName: &yes}); err != nil {
		t.Fatal(err)
	}
	c := strings.Join(f.Calls()[n:], "\n")
	own, reload, shrink := strings.Index(c, "--cert-name a.org"), strings.Index(c, "reload nginx"), strings.Index(c, "--cert-name hub.ch")
	if own < 0 || reload < own || shrink < reload || strings.Contains(c, "-d a.org -d") || strings.LastIndex(c, "reload nginx") < shrink {
		t.Fatalf("order:\n%s", c)
	}
	s, _ = m.Get("hub.ch")
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{DNS: true}); err == nil {
		t.Fatal("DNS validation with a certificate per name accepted")
	}
	n = len(f.Calls())
	if err := m.EnableHTTPS(ctx, s, HTTPSOptions{SkipDNS: true, PerName: &no}); err != nil {
		t.Fatal(err)
	}
	c = strings.Join(f.Calls()[n:], "\n")
	if !strings.Contains(c, "-d hub.ch -d a.org") || strings.Index(c, "certbot delete --cert-name a.org") < strings.Index(c, "reload nginx") || strings.Contains(c, "delete --cert-name hub.ch") {
		t.Fatalf("back:\n%s", c)
	}
}

func TestCertPerNameCanonical(t *testing.T) {
	s := Site{Domain: "a.ch", Aliases: []string{"www.a.ch", "x.ch"}, User: "shop", Type: Static, HTTPS: true, CertPerName: true, Canonical: "www.a.ch", NoCert: []string{"x.ch"}}
	b, err := RenderVhost(s, VhostEnv{})
	if err != nil || strings.Contains(string(b), "http://www.a.ch") || !strings.Contains(string(b), "return 301 https://www.a.ch$request_uri;") {
		t.Errorf("%v\n%s", err, b)
	}
	// the redirect may not send anyone to HTTPS without a certificate
	s.NoCert = []string{"www.a.ch"}
	if b, _ := RenderVhost(s, VhostEnv{}); strings.Contains(string(b), "https://www.a.ch") || !strings.Contains(string(b), "return 301 http://www.a.ch$request_uri;") {
		t.Errorf("canonical without a certificate:\n%s", b)
	}
	s.NoCert = s.Names()
	if s.Validate() == nil {
		t.Error("HTTPS without any certificate")
	}
}
