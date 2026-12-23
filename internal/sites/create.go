package sites

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tuimgmt/internal/docker"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/users"
	"tuimgmt/internal/validate"
)

// CreateOptions are the extras of a new site.
type CreateOptions struct {
	// App makes the Supervisor program of a proxy site. Binary is its file
	// name in app/ (default: the user name).
	App    bool
	Binary string
	// Node runs Binary (default server.js) in app/ with Node.js instead of
	// a binary; nodejs is installed when it isn't yet.
	Node bool
	// Docker runs this image (e.g. ki:latest) as the app instead; Docker
	// must be installed (tuimgmt settings docker on).
	Docker string
	Health string // health check path for deploys, e.g. /health
	// DB makes a MariaDB database and user named after the domain and
	// writes DATABASE_URL into .env.
	DB bool
	// PG makes a PostgreSQL database and role instead (DATABASE_URL).
	PG bool
	// Redis makes a Redis user for the site (REDIS_URL, REDIS_PREFIX).
	Redis bool
	// HTTPS gets a certificate right after the site is online.
	HTTPS bool
	TLS   HTTPSOptions
}

// HTTPSOptions are the choices when HTTPS is turned on.
type HTTPSOptions struct {
	HSTS    bool  // browsers keep to HTTPS for a year
	SkipDNS bool  // don't check the DNS records first (NAT, proxies)
	DNS     bool  // DNS validation: TXT records made by hand, for internal servers
	PerName *bool // a certificate per name instead of one for all; nil: as the site has it
}

// userUID returns the user's UID, or -1 when there is no such user.
func (m *Manager) userUID(ctx context.Context, user string) (int, error) {
	res, err := m.R.Query(ctx, "id", "-u", user)
	if err != nil {
		var ee *sys.ExitError
		if errors.As(err, &ee) {
			return -1, nil
		}
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(res.Stdout))
}

// Users is a users manager with the same runner, files and log.
func (m *Manager) Users() *users.Manager { return &users.Manager{R: m.R, F: m.F, Log: m.Log} }

// isAdmin: user is in the sudo group or the person running tuimgmt.
// Such users never become site users nor get deleted with a site.
func (m *Manager) isAdmin(ctx context.Context, user string) bool {
	if user == users.Current() {
		return true
	}
	res, err := m.R.Query(ctx, "id", "-nG", user)
	return err == nil && slices.Contains(strings.Fields(res.Stdout), "sudo")
}

// EnsureUser makes the site user (no login shell) unless it exists, and
// lets nginx (www-data) into its group so nginx can read public/.
func (m *Manager) EnsureUser(ctx context.Context, user string) error {
	if err := validate.User(user); err != nil {
		return err
	}
	uid, err := m.userUID(ctx, user)
	if err != nil {
		return err
	}
	switch {
	case uid < 0:
		group := []string{"--user-group"}
		if _, err := m.R.Query(ctx, "getent", "group", user); err == nil {
			group = []string{"--gid", user} // left over from an earlier user
		}
		args := append([]string{"--create-home", "--home-dir", "/home/" + user, "--shell", "/usr/sbin/nologin"}, group...)
		if _, err := m.exec(ctx, "useradd", append(args, user)...); err != nil {
			return err
		}
	case m.isAdmin(ctx, user):
		return fmt.Errorf("%s is an admin (sudo or you); sites get users of their own", user)
	case uid < 1000:
		return fmt.Errorf("%s is a system user (uid %d)", user, uid)
	}
	if _, err := m.exec(ctx, "chmod", "750", "/home/"+user); err != nil {
		return err
	}
	_, err = m.exec(ctx, "usermod", "-aG", user, "www-data")
	return err
}

// Create sets up a new site: user, folders, PHP pool, nginx config and
// the app. nginx and PHP configs are rolled back when their test fails.
func (m *Manager) Create(ctx context.Context, s Site, o CreateOptions) error {
	if o.DB && o.PG {
		return errors.New("one database per site: MariaDB or PostgreSQL")
	}
	if s.Type == Redirect && (o.DB || o.PG || o.Redis) {
		return errors.New("a redirect has no database or Redis")
	}
	s.Domain = strings.ToLower(strings.TrimSpace(s.Domain))
	if err := s.Validate(); err != nil {
		return err
	}
	if o.Binary != "" && !regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`).MatchString(o.Binary) {
		return errors.New("binary: a file name like myapp")
	}
	if o.Health != "" {
		if err := validate.URLPath(o.Health); err != nil {
			return err
		}
	}
	if o.Docker != "" {
		if o.Node || o.Binary != "" {
			return errors.New("the app is a Docker image, a Node.js script or a binary, not several")
		}
		if err := docker.ValidImage(o.Docker); err != nil {
			return err
		}
		if s.Type == Proxy && o.App && !m.F.Exists(docker.Binary) {
			return errors.New("install Docker first: tuimgmt settings docker on (or Settings)")
		}
	}
	existing, _ := m.List()
	for _, e := range existing {
		for _, n := range s.Names() {
			if slices.Contains(e.Names(), n) {
				return fmt.Errorf("%s is already used by the site %s", n, e.Domain)
			}
		}
	}
	file := s.Domain + ".conf"
	if m.F.Exists(m.available(file)) {
		return fmt.Errorf("%s exists already", m.available(file))
	}
	s, err := m.WithProgram(s)
	if err != nil {
		return err
	}
	if s.Type == Proxy {
		if u := m.portUser(s.Port, s.Domain); u != "" {
			return fmt.Errorf("port %d is used by %s already", s.Port, u)
		}
		// Without an app here something may listen already: a container, say.
		if o.App {
			ls, _ := sys.ListeningTCP(ctx, m.R)
			for _, l := range ls {
				if l.Port == s.Port {
					return fmt.Errorf("port %d is in use already", s.Port)
				}
			}
		}
	}

	if s.HasFiles() {
		if err := m.createFiles(ctx, &s, o); err != nil {
			return err
		}
	} else {
		m.log("%s redirects to %s", s.Domain, s.Target)
	}

	conf, err := RenderVhost(s, m.vhostEnv(ctx))
	if err != nil {
		return err
	}
	tx := sys.NewTxn(m.F)
	if _, err := tx.WriteFile(m.available(file), conf, 0o644); err != nil {
		return err
	}
	if _, err := tx.Symlink(m.available(file), m.enabled(file)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := m.testAndReload(ctx, tx); err != nil {
		return err
	}
	m.watchLogs(ctx)
	if s.Type == Proxy && o.App {
		p := s.Program(o.Binary, o.Health)
		if o.Docker != "" {
			p = s.DockerProgram(o.Docker, o.Health)
		}
		if o.Node {
			p = s.NodeProgram(o.Binary, o.Health)
			if !m.F.Exists(NodeBin) {
				if _, err := m.exec(ctx, "apt-get", "install", "-y", "-q", "nodejs"); err != nil {
					return fmt.Errorf("site is online, but Node.js couldn't be installed: %w", err)
				}
			}
		}
		if _, err := m.Sup.Apply(ctx, p); err != nil {
			return fmt.Errorf("site is online, but the app couldn't be set up: %w", err)
		}
	}
	if s.HasFiles() {
		m.log("site %s is set up in %s", s.Domain, s.Dir())
	}
	if o.HTTPS {
		s.Managed, s.Enabled, s.Conf = true, true, m.available(file)
		if err := m.enableHTTPS(ctx, s, o.TLS); err != nil {
			var mc *MissingCerts
			if errors.As(err, &mc) {
				return err
			}
			return fmt.Errorf("the site is online over HTTP, but HTTPS failed: %w", err)
		}
	}
	return nil
}

// createFiles makes the site's user, folders, starter files, database
// and Redis users and PHP pool.
func (m *Manager) createFiles(ctx context.Context, s *Site, o CreateOptions) error {
	if err := m.EnsureUser(ctx, s.User); err != nil {
		return err
	}
	// As the user: the home is theirs, and a symlink they planted must not
	// make root create or chown folders elsewhere.
	dirs := []string{"/home/" + s.User + "/htdocs", s.Dir(), s.Public(), s.AppDir()}
	m.log("$ as %s: install -d -m 750 %s", s.User, strings.Join(dirs, " "))
	if _, err := sys.AsUser(ctx, m.R, s.User, "", `install -d -m 750 -- "$@"`, dirs...); err != nil {
		return err
	}
	env := ""
	for _, what := range []struct {
		on   bool
		kind string
	}{{o.DB, "mariadb"}, {o.PG, "postgres"}, {o.Redis, "redis"}} {
		if !what.on {
			continue
		}
		e, err := m.makeService(ctx, s, what.kind)
		if err != nil {
			return errors.Join(err, m.dropServices(ctx, Site{}, *s))
		}
		env += e
	}
	if err := m.starterFiles(ctx, *s, env); err != nil {
		return errors.Join(err, m.dropServices(ctx, Site{}, *s))
	}
	if s.Type == PHP {
		if err := m.writePool(ctx, *s); err != nil {
			return err
		}
	}
	return nil
}

// watchLogs reloads fail2ban: it looks for log files only when it loads its
// jails, so it wouldn't see the attacks on a new site. Bans stay.
func (m *Manager) watchLogs(ctx context.Context) {
	if _, err := m.exec(ctx, "fail2ban-client", "reload"); err != nil {
		m.log("warning: fail2ban doesn't watch the new site's logs yet: %v", err)
	}
}

func (m *Manager) vhostEnv(ctx context.Context) VhostEnv {
	env := VhostEnv{IPv6: m.IPv6}
	if res, err := m.R.Query(ctx, "nginx", "-v"); err == nil {
		env.HTTP2On = NginxHasHTTP2On(res.Stderr + res.Stdout)
	}
	return env
}

// rewrite writes the vhost of an existing site again (after a change).
// Services a site can get: mariadb, postgres, redis.
var Services = []string{"mariadb", "postgres", "redis"}

// makeService makes the database or Redis user of a site, notes it in s
// and returns the lines for its .env.
func (m *Manager) makeService(ctx context.Context, s *Site, kind string) (string, error) {
	name := mariadb.NameFromDomain(s.Domain)
	switch kind {
	case "mariadb", "postgres":
		if s.DB != "" || s.PG != "" {
			return "", errors.New("the site has a database already (one per site: DATABASE_URL)")
		}
	}
	switch kind {
	case "mariadb":
		if m.DB == nil {
			return "", errors.New("no MariaDB or MySQL here: install one in Settings (M) or with tuimgmt settings mariadb|mysql on")
		}
		pw, err := m.DB.SetupForSite(ctx, name)
		if err != nil {
			return "", fmt.Errorf("database: %w", err)
		}
		s.DB = name
		m.log("database %s with user %s@localhost; DATABASE_URL is in %s", name, name, s.EnvFile())
		return "DATABASE_URL=" + mariadb.DatabaseURL(name, pw, name) + "\n", nil
	case "postgres":
		if m.PG == nil || !m.PG.Installed() {
			return "", errors.New("no PostgreSQL here: install it in Settings (P) or with tuimgmt settings postgres on")
		}
		pw, err := m.PG.SetupForSite(ctx, name)
		if err != nil {
			return "", fmt.Errorf("PostgreSQL: %w", err)
		}
		s.PG = name
		m.log("PostgreSQL database %s with role %s; DATABASE_URL is in %s", name, name, s.EnvFile())
		return "DATABASE_URL=" + postgres.DatabaseURL(name, pw, name) + "\n", nil
	case "redis":
		if s.Redis != "" {
			return "", errors.New("the site has a Redis user already")
		}
		if m.Redis == nil || !m.Redis.Installed() {
			return "", errors.New("no Redis here: install it in Settings (K) or with tuimgmt settings redis on")
		}
		pw, err := m.Redis.SetupForSite(ctx, name)
		if err != nil {
			return "", fmt.Errorf("redis: %w", err)
		}
		s.Redis = name
		m.log("Redis user %s (keys %s:*); REDIS_URL and REDIS_PREFIX are in %s", name, name, s.EnvFile())
		return "REDIS_URL=" + redis.URL(name, pw) + "\nREDIS_PREFIX=" + name + ":\n", nil
	}
	return "", fmt.Errorf("unknown service %q (%s)", kind, strings.Join(Services, ", "))
}

// dropServices drops what makeService made for s since old, after a later
// step failed: it's empty, and nobody has its password.
func (m *Manager) dropServices(ctx context.Context, old, s Site) error {
	var errs []error
	if s.DB != old.DB && m.DB != nil {
		errs = append(errs, m.DB.DropDB(ctx, s.DB), m.DB.DropUser(ctx, mariadb.User{Name: s.DB, Host: "localhost"}))
	}
	if s.PG != old.PG {
		errs = append(errs, m.PG.DropForSite(ctx, s.PG))
	}
	if s.Redis != old.Redis {
		errs = append(errs, m.Redis.DropForSite(ctx, s.Redis))
	}
	return errors.Join(errs...)
}
