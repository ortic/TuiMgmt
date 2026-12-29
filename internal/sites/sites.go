// Package sites manages the nginx sites: reverse proxies to apps (usually
// Rust binaries run by Supervisor), static sites and PHP sites. Each site
// lives in /home/<user>/htdocs/<domain>/ and its user owns it.
package sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

// Type is what nginx does with the requests of a site.
type Type string

const (
	Proxy  Type = "proxy"  // pass to an app on 127.0.0.1:<port>
	Static Type = "static" // serve public/
	// Redirect answers every request with a redirect to Target; it has
	// no Linux user and no folder.
	Redirect Type = "redirect"
	PHP      Type = "php" // public/ with PHP-FPM
)

const (
	header   = "# Managed by tuimgmt. Changes made by hand are overwritten.\n"
	metaLine = "# tuimgmt-site: "
	// PortMin and PortMax are the range apps get their ports from.
	PortMin = 8000
	PortMax = 8999
)

// Site is one nginx server block.
type Site struct {
	Domain     string   `json:"domain"`
	Aliases    []string `json:"aliases,omitempty"`
	User       string   `json:"user"`
	Type       Type     `json:"type"`
	Port       int      `json:"port,omitempty"`        // proxy
	StaticPath string   `json:"static_path,omitempty"` // proxy: e.g. /static/, served from public/
	PHPVersion string   `json:"php_version,omitempty"` // php
	HTTPS      bool     `json:"https,omitempty"`       // certificate /etc/letsencrypt/live/<domain>
	HSTS       bool     `json:"hsts,omitempty"`
	DB         string   `json:"db,omitempty"`        // MariaDB database and user made with the site
	PG         string   `json:"pg,omitempty"`        // PostgreSQL database and role made with the site
	Redis      string   `json:"redis,omitempty"`     // Redis ACL user (keys <name>:*) made with the site
	Canonical  string   `json:"canonical,omitempty"` // the other names redirect here (www ↔ non-www)
	UploadMB   int      `json:"upload_mb,omitempty"` // largest request body; 0: the server's 64
	MemoryMB   int      `json:"memory_mb,omitempty"` // php: memory_limit; 0: PHP's default
	Rate       int      `json:"rate,omitempty"`      // requests per second from one address; 0: no limit
	Auth       bool     `json:"auth,omitempty"`      // password protection (AuthFile)
	Allow      []string `json:"allow,omitempty"`     // only these addresses (IP or CIDR); with Auth: these without a password
	Target     string   `json:"target,omitempty"`    // redirect: where to, e.g. https://new.example.com
	DropPath   bool     `json:"drop_path,omitempty"` // redirect: don't append the requested path
	Temporary  bool     `json:"temporary,omitempty"` // redirect: 302 instead of 301
	Prog       string   `json:"program,omitempty"`   // ProgramName when the one made from the domain was taken
	WebRoot    string   `json:"web_root,omitempty"`  // folder in Dir() nginx serves; "" is public (imported apps: dist …)

	// CertPerName: every name has a certificate of its own, named after it,
	// so one whose DNS is wrong doesn't hold up the others. NoCert are the
	// names that have none (yet): they are served over HTTP.
	CertPerName bool     `json:"cert_per_name,omitempty"`
	NoCert      []string `json:"no_cert,omitempty"`

	Managed bool   `json:"-"`
	Enabled bool   `json:"-"`
	Conf    string `json:"-"` // file in sites-available
}

// HasFiles tells whether the site has a user and a folder (all but redirects).
func (s Site) HasFiles() bool { return s.Type != Redirect }

// RedirectCode is 301, or 302 for a temporary redirect.
func (s Site) RedirectCode() int {
	if s.Temporary {
		return 302
	}
	return 301
}

// webRootName is a folder in the site's folder (dist, web/public), never . or ..
var webRootName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$`)

// Dir is the site's folder; Public, AppDir and EnvFile are in it.
func (s Site) Dir() string { return "/home/" + s.User + "/htdocs/" + s.Domain }
func (s Site) Public() string {
	if s.WebRoot != "" {
		return s.Dir() + "/" + s.WebRoot
	}
	return s.Dir() + "/public"
}
func (s Site) AppDir() string  { return s.Dir() + "/app" }
func (s Site) EnvFile() string { return s.Dir() + "/.env" }

// ProgramName is the Supervisor program (and PHP pool) of the site.
func (s Site) ProgramName() string {
	if s.Prog != "" {
		return s.Prog
	}
	return strings.ReplaceAll(s.Domain, ".", "-")
}

// queueName is the Supervisor program of the site's queue worker.
func (s Site) queueName() string { return s.ProgramName() + "-queue" }

// Names are all host names of the site.
func (s Site) Names() []string { return append([]string{s.Domain}, s.Aliases...) }

// TLSNames are the names served over HTTPS.
func (s Site) TLSNames() []string {
	if !s.HTTPS {
		return nil
	}
	return slices.DeleteFunc(s.Names(), func(n string) bool { return s.CertPerName && slices.Contains(s.NoCert, n) })
}

// HasCert tells whether the name is served over HTTPS.
func (s Site) HasCert(name string) bool { return slices.Contains(s.TLSNames(), name) }

// CertNames are the certificates the site uses.
func (s Site) CertNames() []string {
	if s.HTTPS && !s.CertPerName {
		return []string{s.Domain}
	}
	return s.TLSNames()
}

// Validate checks everything that goes into files and commands.
// Upload is the largest upload in MB (64 unless set).
func (s Site) Upload() int {
	if s.UploadMB > 0 {
		return s.UploadMB
	}
	return 64
}

// RateBurst is how many requests over Rate still get through at once, for
// pages that load many files.
func (s Site) RateBurst() int { return 4 * s.Rate }

func (s Site) validLimits() error {
	if s.UploadMB != 0 && (s.UploadMB < 1 || s.UploadMB > 10240) {
		return errors.New("upload: 1 to 10240 MB")
	}
	if s.MemoryMB != 0 && (s.MemoryMB < 32 || s.MemoryMB > 8192) {
		return errors.New("PHP memory: 32 to 8192 MB")
	}
	if s.Rate < 0 || s.Rate > 1000 {
		return errors.New("requests per second: 1 to 1000")
	}
	if s.Rate != 0 && s.Type == Redirect {
		return errors.New("a redirect has no request limit")
	}
	return nil
}

func (s Site) Validate() error {
	if err := s.validLimits(); err != nil {
		return err
	}
	if s.Canonical != "" && !slices.Contains(s.Names(), s.Canonical) {
		return fmt.Errorf("redirect target %s isn't one of the site's names", s.Canonical)
	}
	if s.Canonical != "" && len(s.Names()) < 2 {
		return errors.New("a redirect needs a second name (alias)")
	}
	seen := map[string]bool{}
	for _, n := range s.Names() {
		if seen[n] {
			return fmt.Errorf("%s is listed twice", n)
		}
		seen[n] = true
	}
	for _, d := range s.Names() {
		if err := validate.Domain(d); err != nil {
			return err
		}
	}
	for _, n := range s.NoCert {
		if !seen[n] {
			return fmt.Errorf("%s (without a certificate) isn't one of the site's names", n)
		}
	}
	if s.HTTPS && len(s.TLSNames()) == 0 {
		return errors.New("HTTPS without a certificate for any name")
	}
	if s.HasFiles() {
		if err := validate.User(s.User); err != nil {
			return err
		}
	} else if s.User != "" || s.DB != "" || s.PG != "" || s.Redis != "" {
		return errors.New("a redirect has no user, database or Redis")
	}
	if _, err := ParseAllow(strings.Join(s.Allow, ",")); err != nil {
		return err
	}
	if s.WebRoot != "" && (!webRootName.MatchString(s.WebRoot) || !s.HasFiles()) {
		return fmt.Errorf("web root %q: a folder in the site's folder, e.g. dist or web/public (letters, digits, . _ -)", s.WebRoot)
	}
	if s.Prog != "" {
		if err := validate.Program(s.Prog); err != nil {
			return err
		}
	}
	switch s.Type {
	case Proxy:
		if err := validate.Port(s.Port); err != nil {
			return err
		}
		if s.StaticPath != "" {
			if err := validate.URLPath(s.StaticPath); err != nil {
				return err
			}
			if !strings.HasSuffix(s.StaticPath, "/") || s.StaticPath == "/" {
				return errors.New("static path must end with / and not be / (e.g. /static/)")
			}
		}
	case Static:
	case Redirect:
		t, err := NormTarget(s.Target)
		if err != nil {
			return err
		}
		if t != s.Target {
			return fmt.Errorf("redirect target: write it as %s", t)
		}
		if slices.Contains(s.Names(), targetHost(t)) {
			return errLoop
		}
	case PHP:
		if !regexp.MustCompile(`^\d+\.\d+$`).MatchString(s.PHPVersion) {
			return errors.New("choose a PHP version")
		}
	default:
		return fmt.Errorf("unknown site type %q", s.Type)
	}
	return nil
}

// Manager reads and changes the sites.
type Manager struct {
	R        sys.Runner
	F        sys.Files
	Sup      *supervisor.Manager
	NginxDir string // /etc/nginx
	PHPDir   string // /etc/php
	IPv6     bool
	// PortMin and PortMax: the range FreePort picks from (Settings).
	PortMin, PortMax int
	Log              func(string)
	Certs            *certs.Manager    // nil: HTTPS can't be turned on
	DB               *mariadb.Manager  // nil: no databases
	PG               *postgres.Manager // nil or not installed: no PostgreSQL
	Redis            *redis.Manager    // nil or not installed: no Redis
	// Tasks are the sites' scheduled tasks: they go with the site, and their
	// commands follow it to another PHP version (nil: none).
	Tasks interface {
		Repair(ctx context.Context) (int, error)
		RemoveSite(ctx context.Context, domain string) error
		ChangePHP(ctx context.Context, domain, from, to string) error
	}
}

// NewManager uses the Debian paths.
func NewManager(r sys.Runner, f sys.Files, sup *supervisor.Manager) *Manager {
	return &Manager{R: r, F: f, Sup: sup, NginxDir: "/etc/nginx", PHPDir: "/etc/php", IPv6: sys.HasIPv6(), PortMin: PortMin, PortMax: PortMax}
}

func (m *Manager) log(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	m.log("$ %s", sys.CommandLine(name, args...))
	return m.R.Exec(ctx, name, args...)
}

func (m *Manager) available(file string) string {
	return path.Join(m.NginxDir, "sites-available", file)
}
func (m *Manager) enabled(file string) string { return path.Join(m.NginxDir, "sites-enabled", file) }

func (m *Manager) poolPath(s Site) string {
	return path.Join(m.PHPDir, s.PHPVersion, "fpm", "pool.d", s.ProgramName()+".conf")
}

var serverNameRe = regexp.MustCompile(`(?m)^\s*server_name\s+([^;]+);`)

// List reads all sites in sites-available, those tuimgmt didn't make too.
func (m *Manager) List() ([]Site, error) {
	files, err := m.F.ReadDir(path.Join(m.NginxDir, "sites-available"))
	if err != nil {
		return nil, err
	}
	var out []Site
	for _, f := range files {
		if f == "000-tuimgmt-default" || strings.HasPrefix(f, ".") {
			continue
		}
		b, err := m.F.ReadFile(m.available(f))
		if err != nil {
			continue
		}
		s, ok := parseVhost(string(b))
		enabled := m.F.Exists(m.enabled(f))
		if !ok {
			if f == "default" && !enabled {
				continue // Debian's default site, switched off by the setup
			}
			s = Site{Domain: f}
			if mm := serverNameRe.FindStringSubmatch(string(b)); mm != nil {
				names := strings.Fields(mm[1])
				s.Domain, s.Aliases = names[0], names[1:]
			}
		}
		s.Managed, s.Enabled, s.Conf = ok, enabled, m.available(f)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Site) int { return strings.Compare(a.Domain, b.Domain) })
	return out, nil
}

func parseVhost(conf string) (Site, bool) {
	for line := range strings.SplitSeq(conf, "\n") {
		if j, ok := strings.CutPrefix(line, metaLine); ok {
			var s Site
			if json.Unmarshal([]byte(j), &s) == nil && s.Domain != "" {
				return s, true
			}
		}
	}
	return Site{}, false
}

// Get finds a site by its domain.
func (m *Manager) Get(domain string) (Site, bool) {
	ss, _ := m.List()
	for _, s := range ss {
		if s.Domain == domain {
			return s, true
		}
	}
	return Site{}, false
}

// FreePort is the first port of the app range that no site uses and
// nothing listens on.
func (m *Manager) FreePort(ctx context.Context) (int, error) {
	used := map[int]bool{}
	if ls, err := sys.ListeningTCP(ctx, m.R); err == nil {
		for _, l := range ls {
			used[l.Port] = true
		}
	}
	ss, _ := m.List()
	for _, s := range ss {
		used[s.Port] = true
	}
	if ps, err := m.Sup.List(); err == nil {
		for _, p := range ps {
			used[p.Port] = true
		}
	}
	lo, hi := m.PortMin, m.PortMax
	if lo == 0 || hi == 0 {
		lo, hi = PortMin, PortMax
	}
	for p := lo; p <= hi; p++ {
		if !used[p] {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port between %d and %d (Settings has the range)", lo, hi)
}

// maxProgram leaves room for "-queue" in Supervisor's 64 characters.
const maxProgram = 56

// uniqueProgram gives s a program name nothing else uses: my-shop.ch and
// my.shop.ch would both be my-shop-ch, and overwrite each other's app or
// PHP pool. taken tells whether a name is in use.
func uniqueProgram(s Site, taken func(string) bool) Site {
	s.Prog = ""
	base := s.ProgramName()
	if len(base) > maxProgram {
		base = base[:maxProgram]
	}
	free := func(n string) bool { return !taken(n) && !taken(n+"-queue") }
	name := base
	for i := 2; !free(name); i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	if name != s.ProgramName() {
		s.Prog = name
	}
	return s
}

// WithProgram is s with a program name that no other site, program or PHP
// pool has. Create does it too; callers use it to know the name before.
func (m *Manager) WithProgram(s Site) (Site, error) {
	used := map[string]bool{}
	ss, err := m.List()
	if err != nil {
		return s, err
	}
	for _, e := range ss {
		if e.Managed {
			used[e.ProgramName()], used[e.queueName()] = true, true
		}
	}
	ps, err := m.Sup.List()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	for _, p := range ps {
		used[p.Name] = true
	}
	for _, v := range m.PHPVersions() {
		fs, _ := m.F.ReadDir(path.Join(m.PHPDir, v, "fpm", "pool.d"))
		for _, f := range fs {
			used[strings.TrimSuffix(f, ".conf")] = true
		}
	}
	return uniqueProgram(s, func(n string) bool { return used[n] }), nil
}

// portUser names what else is set up to use port (not what listens on it).
func (m *Manager) portUser(port int, domain string) string {
	ss, _ := m.List()
	for _, e := range ss {
		if e.Managed && e.Type == Proxy && e.Port == port && e.Domain != domain {
			return "the site " + e.Domain
		}
	}
	ps, _ := m.Sup.List()
	for _, p := range ps {
		if p.Port == port && p.Site != domain {
			return "the program " + p.Name
		}
	}
	return ""
}

// PHPVersions are the installed PHP-FPM versions, e.g. ["8.6"].
func (m *Manager) PHPVersions() []string {
	dirs, _ := m.F.ReadDir(m.PHPDir)
	var out []string
	for _, d := range dirs {
		if m.F.Exists(path.Join(m.PHPDir, d, "fpm", "pool.d")) {
			out = append(out, d)
		}
	}
	return out
}

// testAndReload checks nginx's config; on failure the transaction is undone.
func (m *Manager) testAndReload(ctx context.Context, tx *sys.Txn) error {
	if _, err := m.exec(ctx, "nginx", "-t"); err != nil {
		m.log("nginx -t failed, restoring the previous configuration")
		return errors.Join(err, tx.Rollback())
	}
	_, err := m.exec(ctx, "systemctl", "reload", "nginx")
	return err
}

func siteFile(s Site) string { return path.Base(s.Conf) }

// SetEnabled switches a site on or off (the link in sites-enabled).
func (m *Manager) SetEnabled(ctx context.Context, s Site, on bool) error {
	if s.Conf == "" {
		return errors.New("unknown site")
	}
	tx := sys.NewTxn(m.F)
	var err error
	if on {
		_, err = tx.Symlink(s.Conf, m.enabled(siteFile(s)))
	} else {
		_, err = tx.Remove(m.enabled(siteFile(s)))
	}
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if !tx.Changed() {
		return nil
	}
	return m.testAndReload(ctx, tx)
}
