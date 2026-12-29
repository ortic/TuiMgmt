package sites

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"tuimgmt/internal/sys"
)

// current is the site as it is on the server now. Callers may hold an older
// copy (the list of an open TUI): writing that back would undo what was
// changed since, even turn the password protection off.
func (m *Manager) current(s Site) (Site, error) {
	if !s.Managed {
		return s, errors.New("tuimgmt didn't make this site")
	}
	cur, ok := m.Get(s.Domain)
	if !ok || !cur.Managed {
		return s, fmt.Errorf("the site %s isn't there any more", s.Domain)
	}
	return cur, nil
}

// merge is cur with what was changed from old to s.
func merge(cur, old, s Site) Site {
	c, o, n := reflect.ValueOf(&cur).Elem(), reflect.ValueOf(old), reflect.ValueOf(s)
	for i := range c.NumField() {
		a, b := o.Field(i), n.Field(i)
		if a.Kind() == reflect.Slice && a.Len() == 0 && b.Len() == 0 {
			continue
		}
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			c.Field(i).Set(b)
		}
	}
	return cur
}

// Attach gives an existing site a database or a Redis user: the lines go
// to the end of its .env (written as the site user), and the app restarts.
func (m *Manager) Attach(ctx context.Context, s Site, kind string) (Site, error) {
	if !s.HasFiles() {
		return s, errors.New("a redirect has no app for a database or Redis")
	}
	s, err := m.current(s)
	if err != nil {
		return s, err
	}
	old := s
	if kind == "mysql" { // the same database, whichever server it is
		kind = "mariadb"
	}
	env, err := m.makeService(ctx, &s, kind)
	if err != nil {
		return s, err
	}
	if err := m.putEnv(ctx, s, env); err != nil {
		return old, errors.Join(err, m.dropServices(ctx, old, s))
	}
	if err := m.rewrite(ctx, s); err != nil {
		return s, err
	}
	if p, ok := m.Sup.Get(s.ProgramName()); ok && p.Site == s.Domain {
		st, _ := m.Sup.Status(ctx)
		if ps := st[p.Name]; len(ps) > 0 && ps[0].State == "RUNNING" {
			return s, m.Sup.Control(ctx, "restart", p.Name)
		}
	}
	return s, nil
}

func (m *Manager) rewrite(ctx context.Context, s Site) error {
	conf, err := RenderVhost(s, m.vhostEnv(ctx))
	if err != nil {
		return err
	}
	tx := sys.NewTxn(m.F)
	changed, err := tx.WriteFile(s.Conf, conf, 0o644)
	if err != nil || !changed {
		return err
	}
	return m.testAndReload(ctx, tx)
}

// Edit changes what can change after a site was made: its other names,
// the redirect between names, the app port and the static path. The
// domain, user and type stay. With HTTPS the certificate is extended to
// new names first (they must point here already unless skipDNS); with one
// per name, new names that fail are served over HTTP (MissingCerts).
func (m *Manager) Edit(ctx context.Context, old, s Site, skipDNS bool) error {
	if s.Domain != old.Domain || s.User != old.User || s.Type != old.Type {
		return errors.New("domain, user and type can't change; make a new site")
	}
	cur, err := m.current(old)
	if err != nil {
		return err
	}
	old, s = cur, merge(cur, old, s)
	s.Managed, s.Enabled, s.Conf = old.Managed, old.Enabled, old.Conf
	s.NoCert = slices.DeleteFunc(slices.Clone(s.NoCert), func(n string) bool { return !slices.Contains(s.Names(), n) })
	if s.HTTPS && len(s.TLSNames()) == 0 {
		return errors.New("the names that would be left have no certificate; turn HTTPS off first, or get them one (tuimgmt site https)")
	}
	if err := s.Validate(); err != nil {
		return err
	}
	all, _ := m.List()
	for _, e := range all {
		if e.Domain == s.Domain {
			continue
		}
		for _, n := range s.Names() {
			if slices.Contains(e.Names(), n) {
				return fmt.Errorf("%s is already used by the site %s", n, e.Domain)
			}
		}
	}
	if s.Type == Proxy && s.Port != old.Port {
		if u := m.portUser(s.Port, s.Domain); u != "" {
			return fmt.Errorf("port %d is used by %s already", s.Port, u)
		}
		used, _ := sys.ListeningTCP(ctx, m.R)
		for _, l := range used {
			if l.Port == s.Port {
				return fmt.Errorf("port %d is in use already", s.Port)
			}
		}
	}
	added := slices.DeleteFunc(s.Names(), func(n string) bool { return slices.Contains(old.Names(), n) })
	newNames := len(added) > 0
	var missing error
	if s.HTTPS && newNames && m.Certs == nil {
		return errors.New("certbot isn't available")
	}
	if s.HTTPS && newNames && s.CertPerName {
		got, err := m.obtain(ctx, added, skipDNS)
		if err != nil {
			return err
		}
		if len(got.missing) > 0 {
			s.NoCert = append(s.NoCert, got.missing...)
			missing = &MissingCerts{Domain: s.Domain, Reasons: got.reasons}
		}
	} else if s.HTTPS && newNames {
		if !skipDNS && !m.Certs.UsesDNS(s.Domain) {
			if err := m.Certs.CheckDNS(ctx, s.Names()); err != nil {
				return err
			}
		}
		if err := m.requestAgain(ctx, s); err != nil {
			return err
		}
	}
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	if s.Type == Proxy && s.Port != old.Port && m.Sup != nil {
		if p, ok := m.Sup.Get(s.ProgramName()); ok && p.Managed && p.Site == s.Domain {
			p.Port = s.Port
			if _, err := m.Sup.Apply(ctx, p); err != nil {
				return err
			}
			if st, err := m.Sup.Status(ctx); err == nil {
				if x := st[p.Name]; len(x) > 0 && x[0].State == "RUNNING" {
					if err := m.Sup.Control(ctx, "restart", p.Name); err != nil {
						return err
					}
				}
			}
		}
	}
	// A name that was removed must leave the certificate too: once its DNS
	// points elsewhere, the renewal would fail for all names.
	if s.HTTPS && s.CertPerName {
		var certErr error
		if m.Certs != nil {
			certErr = m.deleteCerts(ctx, slices.DeleteFunc(old.CertNames(), func(n string) bool { return slices.Contains(s.Names(), n) }))
		}
		return errors.Join(certErr, missing)
	}
	gone := slices.ContainsFunc(old.Names(), func(n string) bool { return !slices.Contains(s.Names(), n) })
	if s.HTTPS && gone && !newNames && m.Certs != nil {
		if err := m.requestAgain(ctx, s); err != nil {
			return fmt.Errorf("the site is changed, but its certificate still has the removed names; renew it (HTTPS) before it expires: %w", err)
		}
	}
	return nil
}

// SetLimits changes the upload size, the PHP memory (0: default) and the
// requests per second from one address (0: no limit) of a site.
func (m *Manager) SetLimits(ctx context.Context, s Site, uploadMB, memoryMB, rate int) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	s.UploadMB, s.MemoryMB, s.Rate = uploadMB, memoryMB, rate
	if err := s.validLimits(); err != nil {
		return err
	}
	if s.Type != PHP && memoryMB != 0 {
		return errors.New("PHP memory is only for PHP sites")
	}
	if s.Type == PHP {
		if err := m.writePool(ctx, s); err != nil {
			return err
		}
	}
	return m.rewrite(ctx, s)
}
