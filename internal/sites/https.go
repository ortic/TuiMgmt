package sites

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"tuimgmt/internal/certs"
)

// MissingCerts: the site is served over HTTPS, but not under all its names.
type MissingCerts struct {
	Domain  string
	Reasons []string // "name: why", one per name
}

func (e *MissingCerts) Error() string {
	return fmt.Sprintf("HTTPS is on, but these names have no certificate and stay on HTTP: %s. Once that is fixed: tuimgmt site https %s (or h in Sites)", strings.Join(e.Reasons, "; "), e.Domain)
}

// obtained is what getting certificates for single names came to.
type obtained struct {
	missing []string // names without a valid certificate
	reasons []string // why, "name: …"
	shared  []string // names whose certificate still covers others too
	asked   bool     // certbot got at least one
}

// obtain gets every name a certificate of its own. One that fails doesn't
// stop the others, and a valid certificate is kept.
func (m *Manager) obtain(ctx context.Context, names []string, skipDNS bool) (obtained, error) {
	var o obtained
	// Without the list (certbot runs just now) every name would look as if
	// it had no certificate, and go back to HTTP.
	have, err := m.Certs.List(ctx)
	if err != nil {
		return o, fmt.Errorf("nothing changed, the certificates can't be listed (try again in a minute): %w", err)
	}
	for _, n := range names {
		c, ok := certs.Lookup(have, n)
		valid := ok && c.Covers([]string{n}) && c.Expiry.After(time.Now())
		if valid && len(c.Domains) > 1 {
			// Taking the others out now would break them until nginx has
			// their own certificates.
			o.shared = append(o.shared, n)
			continue
		}
		if valid && !c.DNS && c.DaysLeft(time.Now()) >= 30 { // certbot renews from then on
			m.log("%s: certificate kept, %d days left", n, c.DaysLeft(time.Now()))
			continue
		}
		why := ""
		if !skipDNS {
			why = m.Certs.DNSProblem(ctx, n)
		}
		if why == "" {
			if err := m.Certs.Request(ctx, n, []string{n}); err != nil {
				why = err.Error()
			} else {
				o.asked = true
			}
		}
		if err := ctx.Err(); err != nil {
			return o, err
		}
		switch {
		case why == "":
		case valid:
			m.log("warning: %s keeps its certificate (%d days left), a new one failed: %s", n, c.DaysLeft(time.Now()), why)
		default:
			m.log("warning: no certificate for %s: %s", n, why)
			o.missing, o.reasons = append(o.missing, n), append(o.reasons, n+": "+why)
		}
	}
	return o, nil
}

// certPerName switches the site to a certificate per name, or gets the
// ones that are missing.
func (m *Manager) certPerName(ctx context.Context, s Site, o HTTPSOptions) error {
	got, err := m.obtain(ctx, s.Names(), o.SkipDNS)
	if err != nil {
		return err
	}
	if len(got.missing) == len(s.Names()) {
		return fmt.Errorf("no certificate for any name: %s", strings.Join(got.reasons, "; "))
	}
	s.HTTPS, s.HSTS, s.NoCert = true, o.HSTS, got.missing
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	// nginx has the others' own certificates now.
	var errs []error
	for _, n := range got.shared {
		if err := m.Certs.Request(ctx, n, []string{n}); err != nil {
			errs = append(errs, fmt.Errorf("the certificate %s still has the other names too: %w", n, err))
			continue
		}
		got.asked = true
	}
	if got.asked { // the vhost may be the same as before
		if _, err := m.exec(ctx, "systemctl", "reload", "nginx"); err != nil {
			errs = append(errs, err)
		}
	}
	if len(got.missing) > 0 {
		errs = append(errs, &MissingCerts{Domain: s.Domain, Reasons: got.reasons})
	}
	return errors.Join(errs...)
}

// deleteCerts removes certificates no site uses any more.
func (m *Manager) deleteCerts(ctx context.Context, names []string) error {
	var errs []error
	for _, n := range names {
		errs = append(errs, m.Certs.Delete(ctx, n))
	}
	return errors.Join(errs...)
}

// DropCert deletes one certificate of the site: with one per name only that
// name goes back to HTTP, else (or if it was the last) the whole site.
func (m *Manager) DropCert(ctx context.Context, s Site, name string) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	if !slices.Contains(s.CertNames(), name) {
		return fmt.Errorf("the site %s doesn't use the certificate %s", s.Domain, name)
	}
	if len(s.CertNames()) == 1 {
		return m.DisableHTTPS(ctx, s, true)
	}
	s.NoCert = append(slices.Clone(s.NoCert), name)
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	return m.Certs.Delete(ctx, name)
}

// EnableHTTPS gets a certificate for all names of the site and switches it
// to HTTPS; HTTP then redirects. Also used to extend the certificate after
// the names changed.
func (m *Manager) EnableHTTPS(ctx context.Context, s Site, o HTTPSOptions) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	return m.enableHTTPS(ctx, s, o)
}

func (m *Manager) enableHTTPS(ctx context.Context, s Site, o HTTPSOptions) error {
	if m.Certs == nil {
		return errors.New("certbot isn't available")
	}
	was := s.CertNames()
	if o.PerName != nil {
		s.CertPerName = *o.PerName
	}
	if s.CertPerName {
		if o.DNS {
			return errors.New("a certificate per domain needs HTTP validation; with DNS validation the site has one for all its domains (choose --dns=false or --per-domain=false)")
		}
		if !s.Enabled {
			return errors.New("enable the site first: Let's Encrypt checks it over HTTP")
		}
		return m.certPerName(ctx, s, o)
	}
	if o.DNS {
		if err := m.Certs.RequestDNS(ctx, s.Domain, s.Names(), false); err != nil {
			return err
		}
	} else {
		if !s.Enabled {
			return errors.New("enable the site first: Let's Encrypt checks it over HTTP")
		}
		if !o.SkipDNS {
			if err := m.Certs.CheckDNS(ctx, s.Names()); err != nil {
				return err
			}
		}
		if err := m.Certs.Request(ctx, s.Domain, s.Names()); err != nil {
			return err
		}
	}
	s.HTTPS, s.HSTS, s.NoCert = true, o.HSTS, nil
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	return m.deleteCerts(ctx, slices.DeleteFunc(was, func(n string) bool { return n == s.Domain }))
}

// requestAgain gets the certificate for the site's changed names, the way
// it was got before.
func (m *Manager) requestAgain(ctx context.Context, s Site) error {
	if m.Certs.UsesDNS(s.Domain) {
		return m.Certs.RequestDNS(ctx, s.Domain, s.Names(), false)
	}
	return m.Certs.Request(ctx, s.Domain, s.Names())
}

// DisableHTTPS serves the site over HTTP only again.
func (m *Manager) DisableHTTPS(ctx context.Context, s Site, deleteCert bool) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	was := s.CertNames()
	s.HTTPS, s.HSTS, s.NoCert = false, false, nil
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	if deleteCert && m.Certs != nil {
		return m.deleteCerts(ctx, was)
	}
	return nil
}
