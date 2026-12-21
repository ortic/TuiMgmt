package certs

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/sys"
)

const listing = `Saving debug log to /var/log/letsencrypt/letsencrypt.log

- - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - - -
Found the following certs:
  Certificate Name: shop.ch
    Serial Number: 3a
    Key Type: ECDSA
    Domains: shop.ch www.shop.ch
    Expiry Date: 2027-03-16 10:00:00+00:00 (VALID: 89 days)
    Certificate Path: /etc/letsencrypt/live/shop.ch/fullchain.pem
    Private Key Path: /etc/letsencrypt/live/shop.ch/privkey.pem
  Certificate Name: old.ch
    Domains: old.ch
    Expiry Date: 2026-12-01 00:00:00+00:00 (INVALID: EXPIRED)
    Certificate Path: /etc/letsencrypt/live/old.ch/fullchain.pem
`

func TestParse(t *testing.T) {
	cs := ParseCertificates(listing)
	if len(cs) != 2 || cs[0].Name != "shop.ch" || len(cs[0].Domains) != 2 || cs[0].Valid != "VALID: 89 days" || cs[1].Valid != "INVALID: EXPIRED" {
		t.Fatalf("%+v", cs)
	}
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	if d := cs[0].DaysLeft(now); d != 90 {
		t.Errorf("days %d", d)
	}
	if Short(cs[1].DaysLeft(now)) != "expired" {
		t.Error("old.ch should be expired")
	}
	if !cs[0].Covers([]string{"www.shop.ch"}) || cs[0].Covers([]string{"x.ch"}) {
		t.Error("covers")
	}
	ips := ParseIPAddr("2: eth0    inet 203.0.113.5/24 brd 203.0.113.255 scope global eth0\\       valid_lft forever\n2: eth0    inet6 2001:db8::5/64 scope global \n")
	if len(ips) != 2 || ips[0].String() != "203.0.113.5" {
		t.Fatalf("ips %v", ips)
	}
}

func TestRequestAndDNS(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := NewManager(f, sys.NewRealFiles(root, ""), "")
	m.LocalIPs = func(context.Context) ([]net.IP, error) { return []net.IP{net.ParseIP("203.0.113.5")}, nil }
	m.Resolve = func(_ context.Context, h string) ([]net.IP, error) {
		if h == "shop.ch" {
			return []net.IP{net.ParseIP("203.0.113.5")}, nil
		}
		return []net.IP{net.ParseIP("198.51.100.1")}, nil
	}
	ctx := context.Background()
	if err := m.CheckDNS(ctx, []string{"shop.ch"}); err != nil {
		t.Fatal(err)
	}
	err := m.CheckDNS(ctx, []string{"shop.ch", "www.shop.ch"})
	if err == nil || !strings.Contains(err.Error(), "www.shop.ch points to 198.51.100.1") {
		t.Fatalf("want DNS error, got %v", err)
	}
	if err := m.Request(ctx, "shop.ch", []string{"shop.ch", "www.shop.ch"}); err != nil {
		t.Fatal(err)
	}
	want := "certbot certonly --webroot -w /var/www/acme --cert-name shop.ch --non-interactive --agree-tos --keep-until-expiring -d shop.ch -d www.shop.ch --register-unsafely-without-email"
	if c := f.Calls(); c[len(c)-1] != want {
		t.Fatalf("got %q", c[len(c)-1])
	}
	if b, err := sys.NewRealFiles(root, "").ReadFile(HookPath); err != nil || string(b) != HookScript {
		t.Fatalf("hook %q %v", b, err)
	}
	if fi, _ := filepath.Glob(filepath.Join(root, "etc/letsencrypt/renewal-hooks/deploy/*")); len(fi) != 1 {
		t.Fatal("hook missing")
	}
	if err := m.Request(ctx, "x;rm", []string{"x"}); err == nil {
		t.Fatal("bad name must fail")
	}
	f.On("certbot delete --cert-name gone.ch --non-interactive", sys.Result{ExitCode: 1, Stdout: "No certificate found with name gone.ch"})
	if err := m.Delete(ctx, "gone.ch"); err != nil {
		t.Fatalf("deleting a missing cert is fine: %v", err)
	}
}

func TestMigrateWebroots(t *testing.T) {
	root := t.TempDir()
	conf := "version = 4.0.0\n[renewalparams]\nauthenticator = webroot\nwebroot_path = /home/shop/htdocs/shop.ch/public,\nserver = x\n[[webroot_map]]\nshop.ch = /home/shop/htdocs/shop.ch/public\nwww.shop.ch = /home/shop/htdocs/shop.ch/public\n"
	os.MkdirAll(filepath.Join(root, "etc/letsencrypt/renewal"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/letsencrypt/renewal/shop.ch.conf"), []byte(conf), 0o644)
	m := NewManager(&sys.FakeRunner{}, sys.NewRealFiles(root, ""), "")
	got, err := m.MigrateWebroots()
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/letsencrypt/renewal/shop.ch.conf"))
	want := "version = 4.0.0\n[renewalparams]\nauthenticator = webroot\nwebroot_path = /var/www/acme,\nserver = x\n[[webroot_map]]\nshop.ch = /var/www/acme\nwww.shop.ch = /var/www/acme\n"
	if string(b) != want {
		t.Fatalf("got\n%s", b)
	}
	if got, _ := m.MigrateWebroots(); len(got) != 0 {
		t.Fatal("second run changed again")
	}

	// the Ortic Cloud Panel's challenge folder (an empty webroot_map)
	cp := "[renewalparams]\nauthenticator = webroot\nwebroot_path = /var/lib/cloudpanel/acme,\nserver = x\n[[webroot_map]]\n"
	os.WriteFile(filepath.Join(root, "etc/letsencrypt/renewal/cp.ch.conf"), []byte(cp), 0o644)
	if got, err := m.MigrateWebroots(); err != nil || len(got) != 1 || got[0] != "cp.ch" {
		t.Fatalf("%v %v", got, err)
	}
	b, _ = os.ReadFile(filepath.Join(root, "etc/letsencrypt/renewal/cp.ch.conf"))
	if want := strings.Replace(cp, "/var/lib/cloudpanel/acme", "/var/www/acme", 1); string(b) != want {
		t.Fatalf("got\n%s", b)
	}
}

func TestLastRenewal(t *testing.T) {
	ctx := context.Background()
	show := sys.CommandLine("systemctl", "show", "certbot.service", "--property=Result,ExecMainStatus,ExecMainExitTimestamp,InvocationID")
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := NewManager(f, sys.NewRealFiles(t.TempDir(), ""), "")
	f.On(show, sys.Result{Stdout: "Result=success\nExecMainStatus=0\nExecMainExitTimestamp=\nInvocationID=\n"})
	if r := m.LastRenewal(ctx); r.When != "" || r.Summary() != "no automatic renewal has run yet" {
		t.Errorf("never ran: %+v", r)
	}
	f.On(show, sys.Result{Stdout: "Result=success\nExecMainStatus=0\nExecMainExitTimestamp=Wed 2026-12-16 03:12:00 UTC\nInvocationID=abc\n"})
	if r := m.LastRenewal(ctx); !r.OK || !strings.HasSuffix(r.Summary(), ": ok") || r.Lines != nil {
		t.Errorf("ok: %+v", r)
	}
	f.On(show, sys.Result{Stdout: "Result=exit-code\nExecMainStatus=1\nExecMainExitTimestamp=Wed 2026-12-16 03:12:00 UTC\nInvocationID=abc\n"})
	f.On(sys.CommandLine("journalctl", "_SYSTEMD_INVOCATION_ID=abc", "--output=cat", "--no-pager", "--lines=40"),
		sys.Result{Stdout: "Starting certbot.service...\nFailed to renew certificate shop.ch with error: Connection refused\n\nAll renewals failed.\n"})
	r := m.LastRenewal(ctx)
	if r.OK || !strings.Contains(r.Summary(), "FAILED (exit-code, exit status 1)") || len(r.Lines) != 3 || !strings.Contains(r.Lines[1], "shop.ch") {
		t.Errorf("failed: %+v", r)
	}
}
