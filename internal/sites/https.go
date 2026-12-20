package sites

import (
	"context"
	"errors"
)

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
	if !s.Enabled {
		return errors.New("enable the site first: Let's Encrypt checks it over HTTP")
	}
	if m.Certs == nil {
		return errors.New("certbot isn't available")
	}
	if !o.SkipDNS {
		if err := m.Certs.CheckDNS(ctx, s.Names()); err != nil {
			return err
		}
	}
	if err := m.Certs.Request(ctx, s.Domain, s.Names()); err != nil {
		return err
	}
	s.HTTPS, s.HSTS = true, o.HSTS
	return m.rewrite(ctx, s)
}

// DisableHTTPS serves the site over HTTP only again.
func (m *Manager) DisableHTTPS(ctx context.Context, s Site, deleteCert bool) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	s.HTTPS, s.HSTS = false, false
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	if deleteCert && m.Certs != nil {
		return m.Certs.Delete(ctx, s.Domain)
	}
	return nil
}
