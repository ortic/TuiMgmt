package certs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/sys"
)

// hookRunner plays certbot: it runs the hook's part and waits for its answer.
type hookRunner struct {
	sys.FakeRunner
	root string
}

func (h *hookRunner) Exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	res, err := h.FakeRunner.Exec(ctx, name, args...)
	if name != "certbot" || args[0] != "certonly" {
		return res, err
	}
	d := filepath.Join(h.root, dnsDir)
	os.WriteFile(d+"/records", []byte("a.shop.ch AAA\nb.shop.ch BBB\n"), 0o600)
	os.WriteFile(d+"/ready", nil, 0o600)
	for range 500 {
		if _, err := os.Stat(d + "/go"); err == nil {
			return res, nil
		}
		if _, err := os.Stat(d + "/stop"); err == nil {
			return res, errors.New("killed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return res, errors.New("no answer")
}

func dnsManager(t *testing.T) (*Manager, *hookRunner) {
	root := t.TempDir()
	r := &hookRunner{root: root}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(root, ""), "")
	m.Server, m.dnsEvery, m.DNS = "", 10*time.Millisecond, &DNSPrompt{}
	return m, r
}

func TestRequestDNS(t *testing.T) {
	names := []string{"a.shop.ch", "b.shop.ch"}

	t.Run("goes on when all records are there", func(t *testing.T) {
		m, r := dnsManager(t)
		tries := make(chan int, 1)
		tries <- 0
		m.CheckTXT = func(_ context.Context, name, value string) error {
			n := <-tries
			tries <- n + 1
			if n < 4 || value != map[string]string{"_acme-challenge.a.shop.ch": "AAA", "_acme-challenge.b.shop.ch": "BBB"}[name] {
				return errors.New("not yet")
			}
			return nil
		}
		if err := m.RequestDNS(context.Background(), "a.shop.ch", names, false); err != nil {
			t.Fatal(err)
		}
		if n := <-tries; n < 6 {
			t.Errorf("only %d checks", n)
		}
		calls := strings.Join(r.Calls(), "\n")
		want := "certbot certonly --manual --preferred-challenges dns --manual-auth-hook /etc/letsencrypt/tuimgmt-dns-hook --no-autorenew --force-renewal --cert-name a.shop.ch --non-interactive --agree-tos -d a.shop.ch -d b.shop.ch --register-unsafely-without-email"
		if !strings.Contains(calls, want) || !strings.Contains(calls, "systemctl reload nginx") {
			t.Errorf("calls:\n%s", calls)
		}
		if m.DNS.Records() != nil {
			t.Error("prompt still active")
		}
	})

	for _, k := range []string{"continue", "stop"} {
		t.Run(k, func(t *testing.T) {
			m, _ := dnsManager(t)
			m.CheckTXT = func(context.Context, string, string) error { return errors.New("not yet") }
			m.DNS.Shown = func() {
				if rs := m.DNS.Records(); len(rs) != 2 || rs[0].Name != "_acme-challenge.a.shop.ch" || rs[0].Value != "AAA" {
					t.Errorf("records %+v", rs)
				}
				if k == "stop" {
					m.DNS.Stop()
				} else {
					m.DNS.Continue()
				}
			}
			err := m.RequestDNS(context.Background(), "a.shop.ch", names, false)
			if k == "continue" && err != nil || k == "stop" && (err == nil || !strings.Contains(err.Error(), "same records")) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestDNSCertRenewal(t *testing.T) {
	m, r := dnsManager(t)
	ctx := context.Background()
	dir := filepath.Join(r.root, "etc/letsencrypt/renewal")
	os.MkdirAll(dir, 0o755)
	conf := "[renewalparams]\nauthenticator = manual\nmanual_auth_hook = " + DNSHookPath + "\nautorenew = False\nserver = x\n"
	os.WriteFile(dir+"/a.shop.ch.conf", []byte(conf), 0o644)
	os.WriteFile(dir+"/web.ch.conf", []byte("[renewalparams]\nauthenticator = webroot\n"), 0o644)
	exp := time.Now().Add(60 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05+00:00")
	r.On("certbot certificates", sys.Result{Stdout: "  Certificate Name: a.shop.ch\n    Domains: a.shop.ch\n    Expiry Date: " + exp + " (VALID: 60 days)\n  Certificate Name: web.ch\n    Domains: web.ch\n    Expiry Date: " + exp + " (VALID: 60 days)\n"})

	if cs, err := m.List(ctx); err != nil || !cs[0].DNS || cs[1].DNS {
		t.Fatalf("%+v %v", cs, err)
	}
	if err := m.Renew(ctx, "a.shop.ch", true); err == nil {
		t.Error("a DNS renewal can't be tested")
	}
	if err := m.Renew(ctx, "a.shop.ch", false); err != nil { // not due: kept
		t.Fatal(err)
	}

	if err := m.RenewOpts(ctx, "", RenewOptions{Test: true}); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	if strings.Contains(calls, "certonly") || strings.Contains(calls, "--cert-name a.shop.ch") || !strings.Contains(calls, "--cert-name web.ch --dry-run") {
		t.Fatalf("calls:\n%s", calls)
	}
	if err := m.autorenewAgain("a.shop.ch"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dir + "/a.shop.ch.conf"); strings.Contains(string(b), "autorenew") || !strings.Contains(string(b), "server = x") {
		t.Fatalf("%s", b)
	}
}

func TestDNSHookSyntax(t *testing.T) {
	if out, err := exec.Command("sh", "-n", "-c", DNSHookScript).CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
}
