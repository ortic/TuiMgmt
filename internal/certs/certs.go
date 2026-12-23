// Package certs manages Let's Encrypt certificates with certbot.
package certs

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

// HookPath is run by certbot after every renewal: nginx loads the new certificate.
const HookPath = "/etc/letsencrypt/renewal-hooks/deploy/tuimgmt-reload-nginx"

// HookScript is the content of HookPath.
const HookScript = "#!/bin/sh\n# Managed by tuimgmt: nginx picks up renewed certificates.\nsystemctl reload nginx\n"

// Cert is one certificate as `certbot certificates` lists it.
type Cert struct {
	Name    string
	Domains []string
	Expiry  time.Time
	Valid   string // e.g. "VALID: 89 days", "INVALID: EXPIRED"
	Path    string
	DNS     bool // got with DNS validation: a person has to renew it
}

// DaysLeft until the certificate expires (negative when expired).
func (c Cert) DaysLeft(now time.Time) int {
	return int(math.Round(c.Expiry.Sub(now).Hours() / 24))
}

// ParseCertificates parses the output of `certbot certificates`.
func ParseCertificates(s string) []Cert {
	var out []Cert
	var cur *Cert
	for line := range strings.SplitSeq(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "Certificate Name":
			out = append(out, Cert{Name: v})
			cur = &out[len(out)-1]
		case "Domains":
			if cur != nil {
				cur.Domains = strings.Fields(v)
			}
		case "Expiry Date":
			if cur != nil {
				date, valid, _ := strings.Cut(v, " (")
				cur.Valid = strings.TrimSuffix(valid, ")")
				if t, err := time.Parse("2006-01-02 15:04:05-07:00", strings.TrimSpace(date)); err == nil {
					cur.Expiry = t
				}
			}
		case "Certificate Path":
			if cur != nil {
				cur.Path = v
			}
		}
	}
	return out
}

// Manager runs certbot.
type Manager struct {
	R     sys.Runner
	F     sys.Files
	Log   func(string)
	Email string // for the Let's Encrypt account; may be empty
	// Server is another ACME server (tests: Pebble), from $TUIMGMT_ACME_SERVER.
	Server string
	// Resolve and LocalIPs are for the DNS check; replaced in tests.
	Resolve  func(ctx context.Context, host string) ([]net.IP, error)
	LocalIPs func(ctx context.Context) ([]net.IP, error)
	// DNS shows the records of a DNS validation; nil: they are only logged.
	DNS *DNSPrompt
	// CheckTXT tells why a TXT record isn't published yet; replaced in tests.
	CheckTXT func(ctx context.Context, name, value string) error
	dnsEvery time.Duration // between two checks
}

// NewManager uses Let's Encrypt (or $TUIMGMT_ACME_SERVER).
func NewManager(r sys.Runner, f sys.Files, email string) *Manager {
	m := &Manager{R: r, F: f, Email: email, Server: os.Getenv("TUIMGMT_ACME_SERVER"), CheckTXT: checkTXT, dnsEvery: 10 * time.Second}
	m.Resolve = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	m.LocalIPs = func(ctx context.Context) ([]net.IP, error) {
		res, err := r.Query(ctx, "ip", "-o", "addr", "show", "scope", "global")
		if err != nil {
			return nil, err
		}
		return ParseIPAddr(res.Stdout), nil
	}
	return m
}

func (m *Manager) log(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	m.log("$ %s", sys.CommandLine(name, args...))
	res, err := m.R.Exec(ctx, name, args...)
	if err == nil {
		for l := range strings.SplitSeq(strings.TrimSpace(res.Stdout+res.Stderr), "\n") {
			if strings.TrimSpace(l) != "" {
				m.log("  %s", l)
			}
		}
	}
	return res, err
}

// ParseIPAddr picks the addresses out of `ip -o addr show`.
func ParseIPAddr(s string) []net.IP {
	var out []net.IP
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || (f[2] != "inet" && f[2] != "inet6") {
			continue
		}
		addr, _, _ := strings.Cut(f[3], "/")
		if ip := net.ParseIP(addr); ip != nil {
			out = append(out, ip)
		}
	}
	return out
}

// List returns the certificates certbot knows.
func (m *Manager) List(ctx context.Context) ([]Cert, error) {
	res, err := m.R.Query(ctx, "certbot", "certificates")
	if err != nil {
		return nil, err
	}
	cs := ParseCertificates(res.Stdout + res.Stderr)
	for i := range cs {
		cs[i].DNS = m.UsesDNS(cs[i].Name)
	}
	return cs, nil
}

// Installed reads the certificates from /etc/letsencrypt/live, without
// certbot: `certbot certificates` holds certbot's lock while it runs, and
// what is asked for often (tuimgmt status) must not make a renewal fail.
func (m *Manager) Installed() []Cert {
	names, err := m.F.ReadDir(liveDir)
	if err != nil {
		return nil
	}
	var out []Cert
	for _, n := range names {
		p := path.Join(liveDir, n, "cert.pem")
		b, err := m.F.ReadFile(p)
		if err != nil {
			continue // the README certbot puts there
		}
		block, _ := pem.Decode(b)
		if block == nil {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		out = append(out, Cert{Name: n, Domains: c.DNSNames, Expiry: c.NotAfter, Path: p, DNS: m.UsesDNS(n)})
	}
	return out
}

const liveDir = "/etc/letsencrypt/live"

// CheckDNS makes sure every name resolves to an address of this server, so
// that Let's Encrypt's HTTP check can reach it.
func (m *Manager) CheckDNS(ctx context.Context, names []string) error {
	local, err := m.LocalIPs(ctx)
	if err != nil {
		return fmt.Errorf("can't list this server's addresses: %w", err)
	}
	var errs, ls []string
	for _, n := range names {
		if p := m.dnsProblem(ctx, n, local); p != "" {
			errs = append(errs, n+" "+p)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	for _, l := range local {
		ls = append(ls, l.String())
	}
	return fmt.Errorf("DNS: %s; this server has %s. Fix the DNS records, or skip the check if the server is behind NAT or a proxy",
		strings.Join(errs, "; "), strings.Join(ls, ", "))
}

// DNSProblem tells in a few words why name doesn't reach this server ("":
// it does).
func (m *Manager) DNSProblem(ctx context.Context, name string) string {
	local, err := m.LocalIPs(ctx)
	if err != nil {
		return "can't be checked: " + err.Error()
	}
	return m.dnsProblem(ctx, name, local)
}

func (m *Manager) dnsProblem(ctx context.Context, name string, local []net.IP) string {
	ips, err := m.Resolve(ctx, name)
	if err != nil || len(ips) == 0 {
		return "has no DNS record"
	}
	var got []string
	for _, ip := range ips {
		if slices.ContainsFunc(local, func(l net.IP) bool { return l.Equal(ip) }) {
			return ""
		}
		got = append(got, ip.String())
	}
	return "points to " + strings.Join(got, ", ")
}

func (m *Manager) ensureHook() error {
	_, err := m.F.WriteFile(HookPath, []byte(HookScript), 0o755)
	return err
}

// ACMERoot is the webroot of every site's HTTP challenge. It belongs to
// root, so certbot (root) never writes into a folder a site user controls.
const ACMERoot = "/var/www/acme"

// EnsureACMERoot makes the challenge folder (0755, root).
func (m *Manager) EnsureACMERoot(ctx context.Context) error {
	_, err := m.exec(ctx, "install", "-d", "-m", "755", "-o", "root", "-g", "root", ACMERoot, ACMERoot+"/.well-known", ACMERoot+"/.well-known/acme-challenge")
	return err
}

var webrootLine = regexp.MustCompile(`(?m)^([ \t]*[A-Za-z0-9_.*-]+[ \t]*=[ \t]*)(?:/home/[^,\n]*|/opt/RunCloud/letsencrypt/?|/var/lib/cloudpanel/acme/?)(,?)[ \t]*$`)

// MigrateWebroots points the renewal configs that still use a site's own
// folder (/home/…/public), RunCloud's (a certificate got before an
// import's cutover) or the Ortic Cloud Panel's (a server moved off it by
// hand), at ACMERoot. It returns the names it changed.
func (m *Manager) MigrateWebroots() ([]string, error) {
	const dir = "/etc/letsencrypt/renewal"
	files, err := m.F.ReadDir(dir)
	if err != nil {
		return nil, nil // no certificates yet
	}
	var changed []string
	for _, f := range files {
		if !strings.HasSuffix(f, ".conf") {
			continue
		}
		p := dir + "/" + f
		b, err := m.F.ReadFile(p)
		if err != nil {
			return changed, err
		}
		if !strings.Contains(string(b), "authenticator = webroot") {
			continue
		}
		out := webrootLine.ReplaceAll(b, []byte("${1}"+ACMERoot+"${2}"))
		if string(out) == string(b) {
			continue
		}
		m.log("renewal of %s: webroot → %s", strings.TrimSuffix(f, ".conf"), ACMERoot)
		if _, err := m.F.WriteFile(p, out, 0o644); err != nil {
			return changed, err
		}
		changed = append(changed, strings.TrimSuffix(f, ".conf"))
	}
	return changed, nil
}

// Request gets (or extends) the certificate name for domains with the
// webroot method: certbot puts the challenge into webroot/.well-known/.
func (m *Manager) Request(ctx context.Context, name string, domains []string) error {
	webroot := ACMERoot
	for _, d := range append([]string{name}, domains...) {
		if err := validate.Domain(d); err != nil {
			return err
		}
	}
	if err := m.ensureHook(); err != nil {
		return err
	}
	if err := m.EnsureACMERoot(ctx); err != nil {
		return err
	}
	args := []string{"certonly", "--webroot", "-w", webroot, "--cert-name", name,
		"--non-interactive", "--agree-tos"}
	wasDNS := m.UsesDNS(name)
	if wasDNS {
		args = append(args, "--force-renewal") // or certbot keeps the old way
	} else {
		args = append(args, "--keep-until-expiring")
	}
	for _, d := range domains {
		args = append(args, "-d", d)
	}
	args = append(args, m.accountArgs()...)
	if _, err := m.exec(ctx, "certbot", args...); err != nil {
		return err
	}
	if wasDNS {
		return m.autorenewAgain(name)
	}
	return nil
}

// accountArgs are certbot's options for the ACME account and server.
func (m *Manager) accountArgs() []string {
	args := []string{"--register-unsafely-without-email"}
	if m.Email != "" {
		args = []string{"--email", m.Email}
	}
	if m.Server != "" {
		args = append(args, "--server", m.Server, "--no-verify-ssl")
	}
	return args
}

// Renew renews one certificate if it is due; test only tries it (--dry-run).
func (m *Manager) Renew(ctx context.Context, name string, test bool) error {
	return m.RenewOpts(ctx, name, RenewOptions{Test: test})
}

// RenewOptions: Test is a dry run against the staging server, Force renews
// even when the certificate isn't due.
type RenewOptions struct{ Test, Force bool }

// RenewOpts renews one certificate, or all when name is empty. One with DNS
// validation shows its new records and waits for them; "all" leaves those out.
func (m *Manager) RenewOpts(ctx context.Context, name string, o RenewOptions) error {
	if name != "" {
		if err := validate.Domain(name); err != nil {
			return err
		}
	}
	if name != "" && m.UsesDNS(name) {
		if o.Test {
			return errors.New("a renewal with DNS validation can't be tested: it needs new TXT records every time")
		}
		cs, err := m.List(ctx)
		if err != nil {
			return err
		}
		c, ok := Lookup(cs, name)
		if !ok {
			return fmt.Errorf("no certificate %s", name)
		}
		return m.RequestDNS(ctx, name, c.Domains, o.Force)
	}
	// certbot skips the ones with DNS validation (autorenew = False), but
	// not when it is forced or in a dry run.
	if name == "" && (o.Force || o.Test) {
		cs, err := m.List(ctx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(cs, func(c Cert) bool { return c.DNS }) {
			var errs []error
			for _, c := range cs {
				if c.DNS {
					m.log("%s left out: it has DNS validation", c.Name)
				} else if err := m.RenewOpts(ctx, c.Name, o); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
				}
			}
			return errors.Join(errs...)
		}
	}
	if _, err := m.MigrateWebroots(); err != nil {
		return err
	}
	if err := m.EnsureACMERoot(ctx); err != nil {
		return err
	}
	// Started by hand: no random delay (certbot waits up to 8 min without a TTY).
	args := []string{"renew", "--non-interactive", "--no-random-sleep-on-renew"}
	if name != "" {
		args = append(args, "--cert-name", name)
	}
	if o.Force && !o.Test {
		args = append(args, "--force-renewal")
	}
	if o.Test {
		args = append(args, "--dry-run")
	}
	// Another ACME server (tests): --dry-run would switch to Let's Encrypt's
	// staging server, and its certificate isn't trusted.
	if m.Server != "" {
		args = append(args, "--server", m.Server, "--no-verify-ssl")
	}
	_, err := m.exec(ctx, "certbot", args...)
	return err
}

// Delete revokes nothing; it removes the certificate from this server.
func (m *Manager) Delete(ctx context.Context, name string) error {
	if err := validate.Domain(name); err != nil {
		return err
	}
	_, err := m.exec(ctx, "certbot", "delete", "--cert-name", name, "--non-interactive")
	var ee *sys.ExitError
	if errors.As(err, &ee) && strings.Contains(ee.Result.Stdout+ee.Result.Stderr, "No certificate found") {
		return nil
	}
	return err
}

// Timer is the state of the renewal timer.
type Timer struct {
	Active string // active, inactive, ...
	Next   string // next run, as systemd prints it
	Last   string
}

// TimerState asks systemd about certbot.timer.
func (m *Manager) TimerState(ctx context.Context) Timer {
	res, err := m.R.Query(ctx, "systemctl", "show", "certbot.timer",
		"--property=ActiveState,NextElapseUSecRealtime,LastTriggerUSec")
	if err != nil {
		return Timer{}
	}
	b := sys.ParseSystemctlShow(res.Stdout)
	if len(b) == 0 {
		return Timer{}
	}
	return Timer{Active: b[0]["ActiveState"], Next: b[0]["NextElapseUSecRealtime"], Last: b[0]["LastTriggerUSec"]}
}

// LastRun is the outcome of the last automatic renewal (certbot.service,
// started by certbot.timer). Renewals started by hand aren't in it.
type LastRun struct {
	When   string   // exit time as systemd prints it; empty: never ran
	OK     bool     // Result=success
	Result string   // systemd's Result: success, exit-code, timeout, …
	Status string   // exit status of certbot
	Lines  []string // what that run printed, last lines (only when it failed)
}

// LastRenewal asks systemd how the last run of certbot.service went.
func (m *Manager) LastRenewal(ctx context.Context) LastRun {
	res, err := m.R.Query(ctx, "systemctl", "show", "certbot.service",
		"--property=Result,ExecMainStatus,ExecMainExitTimestamp,InvocationID")
	if err != nil {
		return LastRun{}
	}
	b := sys.ParseSystemctlShow(res.Stdout)
	if len(b) == 0 {
		return LastRun{}
	}
	p := b[0]
	r := LastRun{When: p["ExecMainExitTimestamp"], Result: p["Result"], Status: p["ExecMainStatus"]}
	if r.When == "" || r.When == "n/a" {
		return LastRun{}
	}
	r.OK = r.Result == "success" && (r.Status == "" || r.Status == "0")
	if id := p["InvocationID"]; !r.OK && id != "" {
		out, err := m.R.Query(ctx, "journalctl", "_SYSTEMD_INVOCATION_ID="+id, "--output=cat", "--no-pager", "--lines=40")
		if err == nil {
			for _, l := range strings.Split(out.Stdout, "\n") {
				if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "-- ") {
					r.Lines = append(r.Lines, l)
				}
			}
			if len(r.Lines) > 8 {
				r.Lines = r.Lines[len(r.Lines)-8:]
			}
		}
	}
	return r
}

// Summary is one line about a LastRun.
func (r LastRun) Summary() string {
	switch {
	case r.When == "":
		return "no automatic renewal has run yet"
	case r.OK:
		return "last automatic renewal " + r.When + ": ok"
	}
	s := "last automatic renewal " + r.When + ": FAILED (" + r.Result
	if r.Status != "" && r.Status != "0" {
		s += ", exit status " + r.Status
	}
	return s + ")"
}

// Lookup finds a certificate by name.
func Lookup(cs []Cert, name string) (Cert, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return Cert{}, false
}

// Covers tells whether the certificate has all names.
func (c Cert) Covers(names []string) bool {
	for _, n := range names {
		if !slices.Contains(c.Domains, n) {
			return false
		}
	}
	return true
}

// Short formats days left: "62d", "expired".
func Short(days int) string {
	if days < 0 {
		return "expired"
	}
	return strconv.Itoa(days) + "d"
}
