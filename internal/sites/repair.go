package sites

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"tuimgmt/internal/sys"
)

// RewriteAll writes the vhosts of all managed sites again with the
// current template (after an update of tuimgmt); one nginx test and reload.
func (m *Manager) RewriteAll(ctx context.Context) (int, error) {
	ss, err := m.List()
	if err != nil {
		return 0, err
	}
	env := m.vhostEnv(ctx)
	tx := sys.NewTxn(m.F)
	n := 0
	for _, s := range ss {
		if !s.Managed {
			continue
		}
		conf, err := RenderVhost(s, env)
		if err != nil {
			return 0, errors.Join(err, tx.Rollback())
		}
		ch, err := tx.WriteFile(s.Conf, conf, 0o644)
		if err != nil {
			return 0, errors.Join(err, tx.Rollback())
		}
		if ch {
			m.log("rewrote %s", s.Conf)
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, m.testAndReload(ctx, tx)
}

// Repair brings the sites of older versions up to date: sites that share a
// program name get their own, the vhosts and PHP pools are written with the
// current templates, and grants that also match other databases are narrowed. On an
// up-to-date server it changes nothing.
func (m *Manager) Repair(ctx context.Context) (int, error) {
	n, err := m.separatePrograms(ctx)
	if err != nil {
		return n, err
	}
	k, err := m.RewriteAll(ctx)
	if n += k; err != nil {
		return n, err
	}
	k, err = m.rewritePools(ctx)
	if n += k; err != nil {
		return n, fmt.Errorf("PHP pools: %w", err)
	}
	if m.DB != nil {
		gs, err := m.DB.FixGrants(ctx)
		for _, g := range gs {
			m.log("%s@%s: access narrowed to the database %s", g.User, g.Host, g.DB)
		}
		if n += len(gs); err != nil {
			return n, fmt.Errorf("database grants: %w", err)
		}
	}
	if m.Tasks != nil {
		k, err := m.Tasks.Repair(ctx)
		if n += k; err != nil {
			return n, fmt.Errorf("tasks: %w", err)
		}
	}
	m.watchLogs(ctx)
	return n, nil
}

// rewritePools writes the PHP-FPM pools with the current template, one PHP
// version after the other. A pool that isn't there stays away.
func (m *Manager) rewritePools(ctx context.Context) (int, error) {
	ss, err := m.List()
	if err != nil {
		return 0, err
	}
	byVersion := map[string][]Site{}
	for _, s := range ss {
		if s.Managed && s.Type == PHP {
			byVersion[s.PHPVersion] = append(byVersion[s.PHPVersion], s)
		}
	}
	n := 0
	for _, v := range slices.Sorted(maps.Keys(byVersion)) {
		tx := sys.NewTxn(m.F)
		var changed []Site
		for _, s := range byVersion[v] {
			if _, err := m.F.ReadFile(m.poolPath(s)); err != nil {
				continue
			}
			ch, err := tx.WriteFile(m.poolPath(s), RenderPool(s), 0o644)
			if err != nil {
				return n, errors.Join(err, tx.Rollback())
			}
			if ch {
				m.log("rewrote %s", m.poolPath(s))
				changed = append(changed, s)
			}
		}
		if len(changed) == 0 {
			continue
		}
		if _, err := m.exec(ctx, "php-fpm"+v, "-t"); err != nil {
			return n, errors.Join(err, tx.Rollback())
		}
		if err := m.reloadPool(ctx, changed[0]); err != nil {
			return n, err
		}
		n += len(changed)
	}
	return n, nil
}

// separatePrograms finds sites with the same program name. The one whose
// app or pool is there keeps it; the others get a new one.
func (m *Manager) separatePrograms(ctx context.Context) (int, error) {
	ss, err := m.List()
	if err != nil {
		return 0, err
	}
	groups := map[string][]Site{}
	var order []string
	for _, s := range ss {
		if s.Managed && (s.Type == Proxy || s.Type == PHP) {
			k := string(s.Type) + " " + s.ProgramName()
			if groups[k] == nil {
				order = append(order, k)
			}
			groups[k] = append(groups[k], s)
		}
	}
	n := 0
	for _, k := range order {
		g := groups[k]
		keep := max(0, slices.IndexFunc(g, m.ownsProgram))
		for i, s := range g {
			if i == keep {
				continue
			}
			if err := m.moveProgram(ctx, s); err != nil {
				return n, fmt.Errorf("%s: %w", s.Domain, err)
			}
			n++
		}
	}
	return n, nil
}

// ownsProgram: the PHP pool or Supervisor program of that name is s's own.
func (m *Manager) ownsProgram(s Site) bool {
	if s.Type == PHP {
		b, err := m.F.ReadFile(m.poolPath(s))
		return err == nil && strings.Contains(string(b), "= "+s.Dir()+"/:")
	}
	p, ok := m.Sup.Get(s.ProgramName())
	return ok && p.Site == s.Domain
}

// moveProgram gives a site whose program name is another site's its own.
func (m *Manager) moveProgram(ctx context.Context, old Site) error {
	s, err := m.WithProgram(old)
	if err != nil {
		return err
	}
	m.log("%s shares the name %s with another site; it gets %s", s.Domain, old.ProgramName(), s.ProgramName())
	switch s.Type {
	case PHP:
		if m.ownsProgram(old) { // under another PHP version, but the same socket
			if _, err := m.F.Remove(m.poolPath(old)); err != nil {
				return err
			}
		}
		if err := m.writePool(ctx, s); err != nil {
			return err
		}
	case Proxy:
		// The other site's app overwrote this one's settings: start again
		// from what is in the app folder.
		p := s.Program("", "")
		if !m.F.Exists(p.Binary) && m.F.Exists(s.AppDir()+"/server.js") {
			p = s.NodeProgram("", "")
		}
		if !m.F.Exists(p.Needs()) {
			m.log("warning: the app of %s isn't known any more; deploy it again: tuimgmt app deploy %s <binary>", s.Domain, p.Name)
		}
		if _, err := m.Sup.Apply(ctx, p); err != nil {
			return err
		}
	}
	return m.rewrite(ctx, s)
}
