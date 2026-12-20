// Package sites manages the nginx sites: reverse proxies to apps (usually
// Rust binaries run by Supervisor), static sites and PHP sites. Each site
// lives in /home/<user>/htdocs/<domain>/ and its user owns it.
package sites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/users"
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
	Auth       bool     `json:"auth,omitempty"`      // password protection (AuthFile)
	Allow      []string `json:"allow,omitempty"`     // only these addresses (IP or CIDR); with Auth: these without a password
	Target     string   `json:"target,omitempty"`    // redirect: where to, e.g. https://new.example.com
	DropPath   bool     `json:"drop_path,omitempty"` // redirect: don't append the requested path
	Temporary  bool     `json:"temporary,omitempty"` // redirect: 302 instead of 301
	Prog       string   `json:"program,omitempty"`   // ProgramName when the one made from the domain was taken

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

// Dir is the site's folder; Public, AppDir and EnvFile are in it.
func (s Site) Dir() string     { return "/home/" + s.User + "/htdocs/" + s.Domain }
func (s Site) Public() string  { return s.Dir() + "/public" }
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

// Validate checks everything that goes into files and commands.
// Upload is the largest upload in MB (64 unless set).
func (s Site) Upload() int {
	if s.UploadMB > 0 {
		return s.UploadMB
	}
	return 64
}

func (s Site) validLimits() error {
	if s.UploadMB != 0 && (s.UploadMB < 1 || s.UploadMB > 10240) {
		return errors.New("upload: 1 to 10240 MB")
	}
	if s.MemoryMB != 0 && (s.MemoryMB < 32 || s.MemoryMB > 8192) {
		return errors.New("PHP memory: 32 to 8192 MB")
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

var vhostTmpl = template.Must(template.New("vhost").Parse(`{{.Header}}{{.MetaLine}}{{.Meta}}
server {
    listen 80;
{{- if .IPv6}}
    listen [::]:80;
{{- end}}
    server_name {{.Names}};
{{- if .S.HasFiles}}
    # A symlink a site user planted must not serve another site's files;
    # checked from the home on, since htdocs and the site folder are theirs too.
    disable_symlinks if_not_owner from=/home/{{.S.User}};
{{- end}}
{{- if .S.HTTPS}}

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/acme;
        default_type text/plain;
    }

    location / {
        return 301 https://{{if .S.Canonical}}{{.S.Canonical}}{{else}}$host{{end}}$request_uri;
    }
}

server {
    listen 443 ssl{{if not .HTTP2On}} http2{{end}};
{{- if .IPv6}}
    listen [::]:443 ssl{{if not .HTTP2On}} http2{{end}};
{{- end}}
{{- if .HTTP2On}}
    http2 on;
{{- end}}
    server_name {{.Names}};
{{- if .S.HasFiles}}
    # A symlink a site user planted must not serve another site's files;
    # checked from the home on, since htdocs and the site folder are theirs too.
    disable_symlinks if_not_owner from=/home/{{.S.User}};
{{- end}}

    ssl_certificate     /etc/letsencrypt/live/{{.S.Domain}}/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/{{.S.Domain}}/privkey.pem;
{{- if .S.Canonical}}
    if ($host != {{.S.Canonical}}) {
        return 301 https://{{.S.Canonical}}$request_uri;
    }
{{- end}}
{{- if .S.HSTS}}
    add_header Strict-Transport-Security "max-age=31536000" always;
{{- end}}
{{- end}}

{{- if .S.UploadMB}}
    client_max_body_size {{.S.UploadMB}}m;
{{- end}}
    access_log /var/log/nginx/{{.S.Domain}}.access.log;
    error_log  /var/log/nginx/{{.S.Domain}}.error.log;
{{- if .S.Auth}}

    # Password protection: tuimgmt site auth {{.S.Domain}}
    auth_basic "{{.S.Domain}}";
    auth_basic_user_file {{.S.AuthFile}};
    # The site's app doesn't get to see the password.
    set $tm_authorization $http_authorization;
    if ($http_authorization ~* "^Basic ") {
        set $tm_authorization "";
    }
{{- end}}
{{- if .S.Allow}}

    # Only these addresses{{if .S.Auth}}; others need the password{{end}}: tuimgmt site edit {{.S.Domain}} --allow
{{- range .S.Allow}}
    allow {{.}};
{{- end}}
    deny all;
{{- if .S.Auth}}
    satisfy any;
{{- end}}
{{- end}}
{{- if not .S.HTTPS}}

{{- if .S.Canonical}}
    # The other names redirect to {{.S.Canonical}}, except certbot's challenges.
    set $tm_redirect "";
    if ($host != {{.S.Canonical}}) {
        set $tm_redirect 1;
    }
    if ($uri ~ "^/\.well-known/acme-challenge/") {
        set $tm_redirect "";
    }
    if ($tm_redirect) {
        return 301 http://{{.S.Canonical}}$request_uri;
    }
{{- end}}

    # Let's Encrypt (certbot --webroot)
    location ^~ /.well-known/acme-challenge/ {
        root /var/www/acme;
        default_type text/plain;
{{- if .S.Auth}}
        auth_basic off;
{{- end}}
{{- if .S.Allow}}
        allow all;
{{- end}}
    }
{{- end}}

    # Your own directives for this site: tuimgmt site nginx {{.S.Domain}}
    include /etc/nginx/tuimgmt/custom/{{.S.Domain}}/*.conf;

    location ~ /\.(?!well-known) {
        return 404;
    }
{{- if eq .Type "proxy"}}
{{- if .S.StaticPath}}

    location ^~ {{.S.StaticPath}} {
        alias {{.Public}}/;
        expires 7d;
        location ~ /\.(?!well-known) {
            return 404;
        }
    }
{{- end}}

    location / {
        proxy_pass http://127.0.0.1:{{.S.Port}};
        proxy_http_version 1.1;
        proxy_set_header Host $host;
{{- if .S.Auth}}
        proxy_set_header Authorization $tm_authorization;
{{- end}}
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_read_timeout 60s;
    }
{{- else if eq .Type "redirect"}}

{{- if or .S.Auth .S.Allow}}
    # "return" answers before nginx checks passwords and addresses, so it
    # comes one step later.
    location / {
        try_files /.tuimgmt-none @redirect;
    }
    location @redirect {
        return {{.S.RedirectCode}} {{.S.RedirectURL}};
    }
{{- else}}
    location / {
        return {{.S.RedirectCode}} {{.S.RedirectURL}};
    }
{{- end}}
{{- else if eq .Type "static"}}

    root {{.Public}};
    index index.html;

    location / {
        try_files $uri $uri/ =404;
    }
{{- else}}

    root {{.Public}};
    index index.php index.html;

    location / {
        try_files $uri $uri/ /index.php?$query_string;
    }

    location ~ \.php$ {
        include snippets/fastcgi-php.conf;
{{- if .S.Auth}}
        fastcgi_param HTTP_AUTHORIZATION $tm_authorization;
{{- end}}
        fastcgi_pass unix:{{.Socket}};
    }
{{- end}}
}
`))

// CustomDir holds a site's own nginx directives, included in its server block.
func (s Site) CustomDir() string  { return "/etc/nginx/tuimgmt/custom/" + s.Domain }
func (s Site) CustomFile() string { return s.CustomDir() + "/site.conf" }

// Custom returns the site's own nginx directives ("" when there are none).
func (m *Manager) Custom(s Site) (string, error) {
	b, err := m.F.ReadFile(s.CustomFile())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// SetCustom replaces the site's own nginx directives (empty: removes them).
// They go into the server block that serves the site; nginx -t must pass,
// otherwise the previous ones come back.
func (m *Manager) SetCustom(ctx context.Context, s Site, content string) error {
	if !s.Managed || s.Conf == "" {
		return errors.New("only sites made by tuimgmt have their own directives")
	}
	s, err := m.current(s)
	if err != nil {
		return err
	}
	if strings.ContainsRune(content, 0) {
		return errors.New("NUL in the configuration")
	}
	tx := sys.NewTxn(m.F)
	if strings.TrimSpace(content) == "" {
		_, err = tx.Remove(s.CustomFile())
	} else {
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		_, err = tx.WriteFile(s.CustomFile(), []byte(content), 0o644)
	}
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	// vhosts written before the include existed get it now
	if cur, _ := m.F.ReadFile(s.Conf); !strings.Contains(string(cur), s.CustomDir()) {
		conf, err := RenderVhost(s, m.vhostEnv(ctx))
		if err != nil {
			return errors.Join(err, tx.Rollback())
		}
		if _, err := tx.WriteFile(s.Conf, conf, 0o644); err != nil {
			return errors.Join(err, tx.Rollback())
		}
	}
	if !tx.Changed() {
		m.log("nothing changed")
		return nil
	}
	m.log("wrote %s", s.CustomFile())
	return m.testAndReload(ctx, tx)
}

// VhostEnv is what the vhost depends on besides the site.
type VhostEnv struct {
	IPv6    bool // listen on [::] too
	HTTP2On bool // nginx >= 1.25.1: `http2 on;` instead of `listen … http2`
}

// NginxHasHTTP2On reads `nginx -v` ("nginx version: nginx/1.26.3").
func NginxHasHTTP2On(v string) bool {
	_, ver, ok := strings.Cut(v, "nginx/")
	if !ok {
		return false
	}
	var maj, mn, patch int
	fmt.Sscanf(strings.TrimSpace(ver), "%d.%d.%d", &maj, &mn, &patch)
	return maj > 1 || (maj == 1 && (mn > 25 || (mn == 25 && patch >= 1)))
}

// RenderVhost builds the nginx config of a site.
func RenderVhost(s Site, env VhostEnv) ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	meta, _ := json.Marshal(s)
	var b bytes.Buffer
	err := vhostTmpl.Execute(&b, map[string]any{
		"Header": header, "MetaLine": metaLine, "Meta": string(meta),
		"S": s, "Type": string(s.Type), "IPv6": env.IPv6, "HTTP2On": env.HTTP2On,
		"Names": strings.Join(s.Names(), " "), "Public": s.Public(), "Socket": socket(s),
	})
	return b.Bytes(), err
}

func socket(s Site) string { return "/run/php/" + s.ProgramName() + ".sock" }

var poolTmpl = template.Must(template.New("pool").Parse(`; Managed by tuimgmt. Changes made by hand are overwritten.
[{{.Name}}]
user = {{.S.User}}
group = {{.S.User}}
listen = {{.Socket}}
listen.owner = www-data
listen.group = www-data
listen.mode = 0660
pm = ondemand
pm.max_children = 10
pm.process_idle_timeout = 30s
pm.max_requests = 500
php_admin_value[open_basedir] = {{.S.Dir}}/:/tmp/
php_admin_value[upload_max_filesize] = {{.S.Upload}}M
php_admin_value[post_max_size] = {{.S.Upload}}M
{{- if .S.MemoryMB}}
php_admin_value[memory_limit] = {{.S.MemoryMB}}M
{{- end}}
php_admin_value[error_log] = /var/log/php{{.S.PHPVersion}}-fpm-{{.Name}}.log
`))

// RenderPool builds the PHP-FPM pool of a PHP site.
func RenderPool(s Site) []byte {
	var b bytes.Buffer
	_ = poolTmpl.Execute(&b, map[string]any{"S": s, "Name": s.ProgramName(), "Socket": socket(s)})
	return b.Bytes()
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

// CreateOptions are the extras of a new site.
type CreateOptions struct {
	// App makes the Supervisor program of a proxy site. Binary is its file
	// name in app/ (default: the user name).
	App    bool
	Binary string
	// Node runs Binary (default server.js) in app/ with Node.js instead of
	// a binary; nodejs is installed when it isn't yet.
	Node   bool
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
	HSTS    bool // browsers keep to HTTPS for a year
	SkipDNS bool // don't check the DNS records first (NAT, proxies)
}

// Program is the Supervisor program of a proxy site.
func (s Site) Program(binary, health string) supervisor.Program {
	if binary == "" {
		binary = s.User
	}
	bin := s.AppDir() + "/" + binary
	return supervisor.Program{
		Name: s.ProgramName(), Command: bin, Directory: s.AppDir(), User: s.User,
		Site: s.Domain, Port: s.Port, Health: health, Binary: bin, EnvFile: s.EnvFile(), Managed: true,
	}
}

// ValidQueue checks queue names for QueueProgram (comma-separated).
func ValidQueue(q string) error {
	if q != "" && !regexp.MustCompile(`^[A-Za-z0-9_.-]+(,[A-Za-z0-9_.-]+)*$`).MatchString(q) {
		return fmt.Errorf("queue: names of letters, digits, . _ -, separated by commas")
	}
	return nil
}

// QueueProgram is a Laravel queue worker of a PHP site: `php artisan
// queue:work` in the site's folder, procs processes. It starts once artisan
// is there. Stop waits up to an hour so running jobs can finish.
func (s Site) QueueProgram(procs int, queue string) supervisor.Program {
	cmd := "/usr/bin/php" + s.PHPVersion + " artisan queue:work --sleep=3 --tries=3 --max-time=3600"
	if queue != "" && queue != "default" {
		cmd += " --queue=" + queue
	}
	return supervisor.Program{
		Name: s.queueName(), Command: cmd, Directory: s.Dir(), User: s.User, Numprocs: procs,
		Site: s.Domain, Requires: s.Dir() + "/artisan", StopWait: 3600, Managed: true, Kind: "queue",
	}
}

// NodeBin is Debian's Node.js (package nodejs).
const NodeBin = "/usr/bin/node"

// NodeProgram is the Supervisor program of a proxy site whose app is a
// Node.js script in app/ (entry, default server.js). It starts once the
// script is there; deploys are copying the files, then restart.
func (s Site) NodeProgram(entry, health string) supervisor.Program {
	if entry == "" {
		entry = "server.js"
	}
	script := s.AppDir() + "/" + entry
	return supervisor.Program{
		Name: s.ProgramName(), Command: NodeBin + " " + script, Directory: s.AppDir(), User: s.User,
		Site: s.Domain, Port: s.Port, Health: health, Requires: script, EnvFile: s.EnvFile(), Managed: true, Kind: "node",
	}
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
// new names first (they must point here already unless skipDNS).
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
	newNames := slices.ContainsFunc(s.Names(), func(n string) bool { return !slices.Contains(old.Names(), n) })
	if s.HTTPS && newNames {
		if m.Certs == nil {
			return errors.New("certbot isn't available")
		}
		if !skipDNS {
			if err := m.Certs.CheckDNS(ctx, s.Names()); err != nil {
				return err
			}
		}
		if err := m.Certs.Request(ctx, s.Domain, s.Names()); err != nil {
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
	gone := slices.ContainsFunc(old.Names(), func(n string) bool { return !slices.Contains(s.Names(), n) })
	if s.HTTPS && gone && !newNames && m.Certs != nil {
		if err := m.Certs.Request(ctx, s.Domain, s.Names()); err != nil {
			return fmt.Errorf("the site is changed, but its certificate still has the removed names; renew it (HTTPS) before it expires: %w", err)
		}
	}
	return nil
}

// SetLimits changes the upload size and PHP memory of a site (0: default).
func (m *Manager) SetLimits(ctx context.Context, s Site, uploadMB, memoryMB int) error {
	s, err := m.current(s)
	if err != nil {
		return err
	}
	s.UploadMB, s.MemoryMB = uploadMB, memoryMB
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
// program name get their own, the vhosts are written with the current
// template, and grants that also match other databases are narrowed. On an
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
	if m.DB != nil {
		gs, err := m.DB.FixGrants(ctx)
		for _, g := range gs {
			m.log("%s@%s: access narrowed to the database %s", g.User, g.Host, g.DB)
		}
		if n += len(gs); err != nil {
			return n, fmt.Errorf("database grants: %w", err)
		}
	}
	m.watchLogs(ctx)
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
	_, err = m.exec(ctx, "systemctl", "reload", "php"+s.PHPVersion+"-fpm")
	return err
}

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
		if err := m.Certs.Delete(ctx, s.Domain); err != nil {
			certErr = fmt.Errorf("the site is deleted, but not its certificate (try again: tuimgmt cert rm %s): %w", s.Domain, err)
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
