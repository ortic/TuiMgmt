package sites

import (
	"context"
	"errors"
	"strings"

	"tuimgmt/internal/sys"
)

// writeNew writes a file as the site user unless it exists.
func (m *Manager) writeNew(ctx context.Context, s Site, p, content, mode string) error {
	m.log("$ as %s: write %s (mode %s) unless it exists", s.User, p, mode)
	_, err := sys.AsUser(ctx, m.R, s.User, content,
		`if [ -e "$1" ] || [ -L "$1" ]; then exit 0; fi; umask 077; cat > "$1"; chmod "$2" -- "$1"`, p, mode)
	return err
}

// putEnv puts the KEY=value lines of env at the end of the site's .env,
// which it makes if there is none. The folder may be from an earlier site:
// what is in its .env stays, older lines of the same keys as comments.
func (m *Manager) putEnv(ctx context.Context, s Site, env string) error {
	if env != "" {
		var keys []string
		for l := range strings.Lines(env) {
			k, _, _ := strings.Cut(l, "=")
			keys = append(keys, k)
		}
		m.log("$ as %s: put %s into %s if it exists", s.User, strings.Join(keys, ", "), s.EnvFile())
		if _, err := sys.AsUser(ctx, m.R, s.User, env, `set -e; if [ -L "$1" ]; then echo "$1 is a symlink; refused" >&2; exit 1; fi; `+
			`[ -e "$1" ] || exit 0; umask 077; t=$(mktemp "$1.XXXXXX"); sed -E "s/^[[:space:]]*(export[[:space:]]+)?($2)[[:space:]]*=/# &/; \$a\\" "$1" > "$t"; cat >> "$t"; mv -f -- "$t" "$1"`,
			s.EnvFile(), strings.Join(keys, "|")); err != nil {
			return err
		}
	}
	return m.writeNew(ctx, s, s.EnvFile(), "# Environment of the app, KEY=value per line.\n# PORT is set by tuimgmt.\n"+env, "600")
}

func (m *Manager) starterFiles(ctx context.Context, s Site, env string) error {
	if s.Type == Proxy || env != "" {
		if err := m.putEnv(ctx, s, env); err != nil {
			return err
		}
	}
	switch s.Type {
	case Static:
		return m.writeNew(ctx, s, s.Public()+"/index.html", "<!doctype html><title>"+s.Domain+"</title><h1>"+s.Domain+"</h1>\n", "640")
	case PHP:
		return m.writeNew(ctx, s, s.Public()+"/index.php", "<?php\necho 'Hello from ' . htmlspecialchars($_SERVER['HTTP_HOST']);\n", "640")
	}
	return nil
}

func (m *Manager) writePool(ctx context.Context, s Site) error {
	tx := sys.NewTxn(m.F)
	changed, err := tx.WriteFile(m.poolPath(s), RenderPool(s), 0o644)
	if err != nil || !changed {
		return err
	}
	if _, err := m.exec(ctx, "php-fpm"+s.PHPVersion, "-t"); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return m.reloadPool(ctx, s)
}

// reloadPool reloads the site's PHP-FPM and waits for the pool's socket: the
// reload returns before the new pool listens, and nginx answers 502 until then.
// A socket that doesn't come within a few seconds isn't an error here (the
// service's state shows on the dashboard).
func (m *Manager) reloadPool(ctx context.Context, s Site) error {
	if _, err := m.exec(ctx, "systemctl", "reload", "php"+s.PHPVersion+"-fpm"); err != nil {
		return err
	}
	_, _ = m.exec(ctx, "timeout", "5", "sh", "-c", `until [ -S "$0" ]; do sleep 0.1; done`, socket(s))
	return nil
}
