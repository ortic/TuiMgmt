package sites

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

// DeleteOptions say what goes beyond the nginx config, pool and app.
type DeleteOptions struct {
	Files bool // the site's folder
	DB    bool // the database and its user made with the site
	User  bool // the Linux user with its home (only if no other site uses it)
}

// Delete removes a site made by tuimgmt.
func (m *Manager) Delete(ctx context.Context, s Site, o DeleteOptions) error {
	if !s.Managed {
		return errors.New("tuimgmt didn't make this site; remove it by hand")
	}
	s, err := m.current(s)
	if err != nil {
		return err
	}
	if err := s.Validate(); err != nil {
		return err
	}
	if !s.HasFiles() {
		o.Files, o.User = false, false
	}
	if o.Files {
		// Refuse before anything is removed: the site folder must be a
		// real folder of the user, not reached through a symlink.
		dir := s.Dir()
		if !strings.HasPrefix(dir, "/home/"+s.User+"/htdocs/") || strings.Contains(dir, "..") {
			return fmt.Errorf("refusing to delete %s", dir)
		}
		if _, err := sys.AsUser(ctx, m.R, s.User, "", `[ ! -e "$1" ] || { cd -P -- "$1" && [ "$(pwd -P)" = "$1" ]; }`, dir); err != nil {
			return fmt.Errorf("%s isn't a plain folder of %s (a symlink on the way?); nothing was deleted", dir, s.User)
		}
	}
	if o.User {
		all, _ := m.List()
		for _, other := range all {
			if other.Domain != s.Domain && other.User == s.User {
				return fmt.Errorf("the user %s still has the site %s", s.User, other.Domain)
			}
		}
	}
	// While the site is still listed: if this fails, it can be tried again.
	if m.Tasks != nil {
		if err := m.Tasks.RemoveSite(ctx, s.Domain); err != nil {
			return fmt.Errorf("scheduled tasks: %w", err)
		}
	}
	if p, ok := m.Sup.Get(s.ProgramName()); ok && p.Site == s.Domain {
		if err := m.Sup.Remove(ctx, p); err != nil {
			return err
		}
	}
	// other programs of the site, e.g. queue workers
	if ps, err := m.Sup.List(); err == nil {
		for _, p := range ps {
			if p.Managed && p.Site == s.Domain && p.Name != s.ProgramName() {
				if err := m.Sup.Remove(ctx, p); err != nil {
					return err
				}
			}
		}
	}
	tx := sys.NewTxn(m.F)
	if _, err := tx.Remove(s.CustomFile()); err != nil {
		return err
	}
	if _, err := tx.Remove(m.enabled(siteFile(s))); err != nil {
		return err
	}
	if _, err := tx.Remove(s.Conf); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := m.testAndReload(ctx, tx); err != nil {
		return err
	}
	if _, err := m.F.Remove(s.AuthFile()); err != nil {
		return err
	}
	// The site is gone from nginx and the list now, so the rest is done even
	// if certbot can't delete the certificate (it may be running just now).
	var certErr error
	if s.HTTPS && m.Certs != nil {
		for _, n := range s.CertNames() {
			if err := m.Certs.Delete(ctx, n); err != nil {
				certErr = errors.Join(certErr, fmt.Errorf("the site is deleted, but not its certificate (try again: tuimgmt cert rm %s): %w", n, err))
			}
		}
	}
	if s.Type == PHP && m.ownsProgram(s) {
		if ch, err := m.F.Remove(m.poolPath(s)); err != nil {
			return errors.Join(err, certErr)
		} else if ch {
			if _, err := m.exec(ctx, "systemctl", "reload", "php"+s.PHPVersion+"-fpm"); err != nil {
				return errors.Join(err, certErr)
			}
		}
	}
	if o.DB && s.DB != "" && m.DB != nil {
		if err := m.DB.DropDB(ctx, s.DB); err != nil {
			return errors.Join(err, certErr)
		}
		if err := m.DB.DropUser(ctx, mariadb.User{Name: s.DB, Host: "localhost"}); err != nil {
			return errors.Join(err, certErr)
		}
	}
	if o.DB && s.PG != "" && m.PG != nil && m.PG.Installed() {
		if err := m.PG.DropForSite(ctx, s.PG); err != nil {
			return errors.Join(err, certErr)
		}
	}
	if o.DB && s.Redis != "" && m.Redis != nil && m.Redis.Installed() {
		if err := m.Redis.DropForSite(ctx, s.Redis); err != nil {
			return errors.Join(err, certErr)
		}
	}
	if o.User && m.isAdmin(ctx, s.User) {
		return fmt.Errorf("%s is an admin (sudo or you); not deleted with the site", s.User)
	}
	if o.User {
		if err := m.Users().SFTPOff(ctx, s.User); err != nil {
			return errors.Join(err, certErr)
		}
		// userdel keeps the group while www-data is in it.
		_, _ = m.exec(ctx, "gpasswd", "--delete", "www-data", s.User)
		if _, err := m.exec(ctx, "userdel", "--remove", s.User); err != nil {
			return errors.Join(err, certErr)
		}
		if _, err := m.R.Query(ctx, "getent", "group", s.User); err == nil {
			_, err = m.exec(ctx, "groupdel", s.User)
			return errors.Join(err, certErr)
		}
		return nil
	}
	if o.Files {
		dir := s.Dir()
		if !strings.HasPrefix(dir, "/home/"+s.User+"/htdocs/") || strings.Contains(dir, "..") {
			return fmt.Errorf("refusing to delete %s", dir)
		}
		m.log("$ as %s: rm -rf -- %s", s.User, dir)
		if _, err := sys.AsUser(ctx, m.R, s.User, "", `rm -rf -- "$1"`, dir); err != nil {
			return errors.Join(err, certErr)
		}
	}
	return certErr
}
