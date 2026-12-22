package certs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tuimgmt/internal/validate"
)

// DNS validation without an API of the DNS provider: certbot's manual
// plugin calls DNSHookPath for every name. The hook leaves the TXT records
// in dnsDir and holds certbot back until tuimgmt has seen them in the public
// DNS. When it is stopped meanwhile, the hook kills certbot before Let's
// Encrypt checks anything: the order stays open, and the next try gets the
// same records (a failed check would make new ones).
const (
	DNSHookPath = "/etc/letsencrypt/tuimgmt-dns-hook"
	dnsDir      = "/run/tuimgmt-dns"

	// DNSDueDays: a certificate with DNS validation can be renewed from
	// here on (nobody renews it by itself).
	DNSDueDays = 30
	dnsWait    = time.Hour
)

// DNSHookScript is the content of DNSHookPath.
const DNSHookScript = `#!/bin/sh
# Managed by tuimgmt: hands the TXT records of a DNS validation to tuimgmt
# and waits until they are published.
D=` + dnsDir + `
umask 077
[ -f "$D/pid" ] || { echo "renew this certificate with tuimgmt: its DNS records change every time" >&2; exit 1; }
# certbot would go on after a failed hook, so it has to be killed.
stop() {
  p=$PPID
  while [ "${p:-0}" -gt 1 ]; do
    [ "$(cat "/proc/$p/comm" 2>/dev/null)" = certbot ] && kill -9 "$p" && exit 1
    p=$(sed 's/.*) //' "/proc/$p/stat" 2>/dev/null | cut -d' ' -f2)
  done
  exit 1
}
echo "$CERTBOT_DOMAIN $CERTBOT_VALIDATION" >> "$D/records"
[ "${CERTBOT_REMAINING_CHALLENGES:-0}" = 0 ] || exit 0
: > "$D/ready"
while [ ! -e "$D/go" ]; do
  [ -e "$D/stop" ] && stop
  kill -0 "$(cat "$D/pid" 2>/dev/null)" 2>/dev/null || stop
  sleep 1
done
`

// DNSRecord is a TXT record the user has to make.
type DNSRecord struct {
	Name, Value string
	Seen        bool   // the domain's name servers have it
	Note        string // why not
}

// DNSPrompt connects a waiting DNS validation with the user: the records to
// show, and the answers. The zero value is ready; nil means nobody answers.
type DNSPrompt struct {
	// Shown is called when the records are known (may be nil).
	Shown func()

	mu         sync.Mutex
	records    []DNSRecord
	cont, stop bool
}

// Records are the records of the validation that waits now, or nil.
func (p *DNSPrompt) Records() []DNSRecord {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.records)
}

// Continue lets Let's Encrypt check now, whatever tuimgmt sees.
func (p *DNSPrompt) Continue() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cont = p.records != nil
}

// Stop ends the validation; the records stay good for the next try.
func (p *DNSPrompt) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stop = p.records != nil
}

func (p *DNSPrompt) set(rs []DNSRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records, p.cont, p.stop = slices.Clone(rs), false, false
}

func (p *DNSPrompt) update(rs []DNSRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = slices.Clone(rs)
}

func (p *DNSPrompt) answer() (cont, stop bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cont, p.stop
}

func renewalConf(name string) string { return "/etc/letsencrypt/renewal/" + name + ".conf" }

var (
	manualLine    = regexp.MustCompile(`(?m)^authenticator = manual[ \t]*$`)
	autorenewLine = regexp.MustCompile(`(?m)^autorenew = .*\n`)
)

// UsesDNS tells whether the certificate was got with DNS validation.
func (m *Manager) UsesDNS(name string) bool {
	if validate.Domain(name) != nil {
		return false
	}
	b, err := m.F.ReadFile(renewalConf(name))
	return err == nil && manualLine.Match(b) && strings.Contains(string(b), DNSHookPath)
}

// autorenewAgain lets certbot's timer renew a certificate that went from
// DNS to HTTP validation (certbot keeps the old setting).
func (m *Manager) autorenewAgain(name string) error {
	b, err := m.F.ReadFile(renewalConf(name))
	if err != nil {
		return nil // dry run
	}
	_, err = m.F.WriteFile(renewalConf(name), autorenewLine.ReplaceAll(b, nil), 0o644)
	return err
}

// RequestDNS gets (or renews) the certificate name for domains with DNS
// validation: it shows the TXT records and waits for them. A certificate
// for the same names that isn't due is kept, unless force is set.
func (m *Manager) RequestDNS(ctx context.Context, name string, domains []string, force bool) error {
	for _, d := range append([]string{name}, domains...) {
		if err := validate.Domain(d); err != nil {
			return err
		}
	}
	if !force && m.UsesDNS(name) {
		cs, err := m.List(ctx)
		if err != nil {
			return err
		}
		c, ok := Lookup(cs, name)
		if left := c.DaysLeft(time.Now()); ok && c.Covers(domains) && len(c.Domains) == len(domains) && left >= DNSDueDays {
			m.log("the certificate has %d days left: kept (it can be renewed from %d days on)", left, DNSDueDays)
			return nil
		}
	}
	if err := m.ensureHook(); err != nil {
		return err
	}
	if _, err := m.F.WriteFile(DNSHookPath, []byte(DNSHookScript), 0o755); err != nil {
		return err
	}
	if _, err := m.exec(ctx, "rm", "-rf", dnsDir); err != nil {
		return err
	}
	if _, err := m.exec(ctx, "install", "-d", "-m", "700", dnsDir); err != nil {
		return err
	}
	defer func() { _, _ = m.exec(context.WithoutCancel(ctx), "rm", "-rf", dnsDir) }()
	if _, err := m.F.WriteFile(dnsDir+"/pid", []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return err
	}

	args := []string{"certonly", "--manual", "--preferred-challenges", "dns", "--manual-auth-hook", DNSHookPath,
		"--no-autorenew", "--force-renewal", "--cert-name", name, "--non-interactive", "--agree-tos"}
	for _, d := range domains {
		args = append(args, "-d", d)
	}
	args = append(args, m.accountArgs()...)

	done, watched := make(chan struct{}), make(chan error, 1)
	go func() { watched <- m.watchDNS(ctx, done) }()
	_, err := m.exec(ctx, "certbot", args...)
	close(done)
	if stopped := <-watched; stopped != nil && err != nil {
		return stopped
	}
	if err != nil {
		return err
	}
	// The deploy hook only runs for `certbot renew`.
	_, err = m.exec(ctx, "systemctl", "reload", "nginx")
	return err
}

// watchDNS shows the records once the hook has them all and lets certbot go
// on when they are published. It returns why it stopped certbot, if it did.
func (m *Manager) watchDNS(ctx context.Context, done <-chan struct{}) error {
	p := m.DNS
	if p == nil {
		p = &DNSPrompt{}
	}
	defer p.set(nil)
	put := func(name string) {
		if _, err := m.F.WriteFile(dnsDir+"/"+name, []byte("\n"), 0o600); err != nil {
			m.log("%v", err)
		}
	}
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for !m.F.Exists(dnsDir + "/ready") {
		select {
		case <-done:
			return nil
		case <-tick.C:
		}
	}
	b, err := m.F.ReadFile(dnsDir + "/records")
	if err != nil {
		put("stop")
		return err
	}
	rs := parseRecords(string(b))
	p.set(rs)
	m.log("Create these TXT records at the DNS provider (keep other records):")
	for _, r := range rs {
		m.log("")
		m.log("  name:  %s", r.Name)
		m.log("  type:  TXT")
		m.log("  value: %s", r.Value)
	}
	m.log("")
	m.log("Waiting until the domain's name servers have them (up to %d minutes) …", int(dnsWait.Minutes()))
	if p.Shown != nil {
		p.Shown()
	}

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	checked := make(chan []DNSRecord, 1)
	check := func() { go func() { checked <- m.checkRecords(cctx, rs) }() }
	check()
	var next <-chan time.Time
	timeout := time.After(dnsWait)
	const again = "; nothing was checked yet, so the same records are good for the next try within a few days"
	for {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			put("stop")
			return ctx.Err()
		case <-timeout:
			put("stop")
			return errors.New("the TXT records didn't show up in time" + again)
		case rs = <-checked:
			p.update(rs)
			if !slices.ContainsFunc(rs, func(r DNSRecord) bool { return !r.Seen }) {
				m.log("all records are there")
				put("go")
				<-done
				return nil
			}
			next = time.After(m.dnsEvery)
		case <-next:
			next = nil
			check()
		case <-tick.C:
			cont, stop := p.answer()
			if stop {
				put("stop")
				return errors.New("stopped" + again)
			}
			if cont {
				m.log("going on without waiting")
				put("go")
				<-done
				return nil
			}
		}
	}
}

func parseRecords(s string) []DNSRecord {
	var out []DNSRecord
	for l := range strings.Lines(s) {
		if d, v, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			out = append(out, DNSRecord{Name: "_acme-challenge." + strings.TrimPrefix(d, "*."), Value: v})
		}
	}
	return out
}

func (m *Manager) checkRecords(ctx context.Context, rs []DNSRecord) []DNSRecord {
	out := slices.Clone(rs)
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			r := &out[i]
			r.Seen, r.Note = true, ""
			if err := m.CheckTXT(ctx, r.Name, r.Value); err != nil {
				r.Seen, r.Note = false, err.Error()
			}
		})
	}
	wg.Wait()
	return out
}

// publicDNS are asked for a domain's name servers: this server's own
// resolver may have an internal view of the zone.
var publicDNS = []string{"1.1.1.1", "9.9.9.9"}

func resolverAt(ip string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 4 * time.Second}
		return d.DialContext(ctx, network, net.JoinHostPort(ip, "53"))
	}}
}

func notFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

// checkTXT asks all name servers of the zone, as Let's Encrypt does, so that
// no resolver's cache matters. nil: every one that answers has the value.
func checkTXT(ctx context.Context, name, value string) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var pub *net.Resolver
	var hosts []*net.NS
	var err error
	for _, ip := range publicDNS {
		pub = resolverAt(ip)
		if hosts, err = zoneNS(ctx, pub, name); err == nil || notFound(err) {
			break
		}
	}
	if notFound(err) {
		return errors.New("the public DNS doesn't know the domain")
	} else if err != nil {
		return fmt.Errorf("can't ask the public DNS: %w", err)
	}
	answered := 0
	for _, h := range hosts {
		host := strings.TrimSuffix(h.Host, ".")
		ips, err := pub.LookupIP(ctx, "ip4", h.Host)
		if err != nil || len(ips) == 0 {
			continue
		}
		txt, err := resolverAt(ips[0].String()).LookupTXT(ctx, name+".")
		switch {
		case notFound(err):
			return fmt.Errorf("not on %s yet", host)
		case err != nil:
			continue // Let's Encrypt asks another one then, too
		case !slices.Contains(txt, value):
			return fmt.Errorf("%s has another value", host)
		}
		answered++
	}
	if answered == 0 {
		return errors.New("the domain's name servers don't answer this server")
	}
	return nil
}

// zoneNS finds the name servers of the zone name is in.
func zoneNS(ctx context.Context, r *net.Resolver, name string) ([]*net.NS, error) {
	for strings.Contains(name, ".") {
		ns, err := r.LookupNS(ctx, name+".")
		if err == nil && len(ns) > 0 {
			return ns, nil
		}
		if err != nil && !notFound(err) {
			return nil, err
		}
		_, name, _ = strings.Cut(name, ".")
	}
	return nil, &net.DNSError{Err: "no such zone", Name: name, IsNotFound: true}
}
