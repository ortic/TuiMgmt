package sites

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"tuimgmt/internal/sys"
)

// SetPHPVersion moves a PHP site to another installed PHP version: its
// pool goes from the old FPM to the new one (the socket stays the same, so
// nginx needs no change but the metadata). The site is down for a moment.
func (m *Manager) SetPHPVersion(ctx context.Context, s Site, v string) error {
	if !s.Managed || s.Type != PHP {
		return fmt.Errorf("%s isn't a PHP site made by tuimgmt", s.Domain)
	}
	s, err := m.current(s)
	if err != nil {
		return err
	}
	if v == s.PHPVersion {
		return fmt.Errorf("%s uses PHP %s already", s.Domain, v)
	}
	if !slices.Contains(m.PHPVersions(), v) {
		return fmt.Errorf("PHP %s isn't installed (Settings installs it)", v)
	}
	old := s
	s.PHPVersion = v
	// Two pools can't share the socket: stop the old one first.
	tx := sys.NewTxn(m.F)
	if _, err := tx.Remove(m.poolPath(old)); err != nil {
		return err
	}
	if _, err := m.exec(ctx, "systemctl", "reload", "php"+old.PHPVersion+"-fpm"); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	undo := func(err error) error {
		_, _ = m.F.Remove(m.poolPath(s))
		_, _ = m.exec(ctx, "systemctl", "reload", "php"+s.PHPVersion+"-fpm")
		err = errors.Join(err, tx.Rollback())
		_, e := m.exec(ctx, "systemctl", "reload", "php"+old.PHPVersion+"-fpm")
		return errors.Join(err, e)
	}
	if _, err := m.F.WriteFile(m.poolPath(s), RenderPool(s), 0o644); err != nil {
		return undo(err)
	}
	if _, err := m.exec(ctx, "php-fpm"+v, "-t"); err != nil {
		return undo(err)
	}
	if _, err := m.exec(ctx, "systemctl", "reload", "php"+v+"-fpm"); err != nil {
		return undo(err)
	}
	if err := m.rewrite(ctx, s); err != nil {
		return err
	}
	ps, err := m.Sup.List()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, p := range ps { // queue workers
		bin := "/usr/bin/php" + old.PHPVersion + " "
		if !p.Managed || p.Site != s.Domain || !strings.HasPrefix(p.Command, bin) {
			continue
		}
		p.Command = "/usr/bin/php" + v + " " + strings.TrimPrefix(p.Command, bin)
		if _, err := m.Sup.Apply(ctx, p); err != nil {
			return fmt.Errorf("the site uses PHP %s now, but not its program %s: %w", v, p.Name, err)
		}
	}
	if m.Tasks != nil {
		if err := m.Tasks.ChangePHP(ctx, s.Domain, old.PHPVersion, v); err != nil {
			return fmt.Errorf("the site uses PHP %s now, but not its scheduled tasks: %w", v, err)
		}
	}
	return nil
}
