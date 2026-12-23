// Package runcloud reads a server set up by RunCloud (nginx-rc, apache2-rc,
// php*rc) and plans how its web apps become tuimgmt sites.
//
// RunCloud keeps a web app in /home/<user>/webapps/<app>/ and its
// configuration in files named after the app:
//
//	/etc/nginx-rc/conf.d/<app>.conf            includes the domains
//	/etc/nginx-rc/conf.d/<app>.domains.d/*.conf one server block per domain (+ TLS)
//	/etc/nginx-rc/conf.d/<app>.d/main.conf     root, limits, where requests go
//	/etc/php<XY>rc/fpm.d/<app>.conf            the PHP-FPM pool
//	/etc/apache2-rc/conf.d/<app>.conf          hybrid stack: nginx → Apache → FPM
//
// Scanning only reads; nothing on the server is changed.
package runcloud

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

const (
	NginxDir = "/etc/nginx-rc"
	confDir  = NginxDir + "/conf.d"
	extraDir = NginxDir + "/extra.d"
)

// Stack is how RunCloud serves a web app.
type Stack string

const (
	Hybrid Stack = "hybrid" // nginx → Apache → PHP-FPM (.htaccess is read)
	Native Stack = "native" // nginx → PHP-FPM
	Proxy  Stack = "proxy"  // nginx → an app on 127.0.0.1:<port>
	Static Stack = "static" // nginx only
)

// App is one RunCloud web app as found on the server.
type App struct {
	Name       string
	Merged     []string // other apps with the same folder, joined into this one (Merge)
	User       string
	Root       string   // the app's folder, /home/<user>/webapps/<app>
	PublicPath string   // web root relative to Root: "public", another folder (dist) or "" (Root itself)
	Domains    []string // without RunCloud's preview names
	Preview    []string // *.runcloud.link, *.temp-site.link
	HTTPS      []string // domains with a certificate
	Stack      Stack
	ProxyPort  int
	PHPVersion string // e.g. "8.2"; empty without a pool
	UploadMB   int    // client_max_body_size / upload_max_filesize, the smaller
	MemoryMB   int    // memory_limit of the pool
	Env        map[string]string
	DeployKey  string   // target of ~/.ssh/id_* links that point outside the home
	Notes      []string // what the import doesn't carry over by itself
}

// Present tells whether the server is managed by RunCloud.
func Present(f sys.Files) bool { return f.Exists(confDir) }

var (
	poolDir  = regexp.MustCompile(`^php(\d)(\d+)rc$`)
	homeRoot = regexp.MustCompile(`^/home/([^/]+)/webapps/([^/]+)(?:/(.*?))?/?$`)
)

// directives returns name → values of the directives at the top level of
// an nginx file (not those inside a block such as location { … }).
func directives(conf string) map[string][]string {
	out := map[string][]string{}
	depth, stmt, quote := 0, strings.Builder{}, byte(0)
	emit := func() {
		f := strings.Fields(stmt.String())
		stmt.Reset()
		if depth == 0 && len(f) > 0 {
			out[f[0]] = append(out[f[0]], strings.Join(f[1:], " "))
		}
	}
	for i := 0; i < len(conf); i++ {
		c := conf[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
			stmt.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
			stmt.WriteByte(c)
		case c == '#':
			for i < len(conf) && conf[i] != '\n' {
				i++
			}
			stmt.WriteByte(' ')
		case c == ';':
			emit()
		case c == '{':
			stmt.Reset()
			depth++
		case c == '}':
			stmt.Reset()
			depth = max(0, depth-1)
		default:
			stmt.WriteByte(c)
		}
	}
	return out
}

// iniValues returns key → values of a PHP-FPM pool ("key = value").
func iniValues(conf string) map[string][]string {
	out := map[string][]string{}
	for _, l := range strings.Split(conf, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == ';' || l[0] == '#' {
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			k = strings.TrimSpace(k)
			out[k] = append(out[k], strings.TrimSpace(v))
		}
	}
	return out
}

// sizeMB turns 256m, 512M, 1g or 1024k into MB (0 if it can't).
func sizeMB(s string) int {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0
	}
	mul := 1.0 / (1 << 20)
	switch s[len(s)-1] {
	case 'k':
		mul, s = 1.0/1024, s[:len(s)-1]
	case 'm':
		mul, s = 1, s[:len(s)-1]
	case 'g':
		mul, s = 1024, s[:len(s)-1]
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return max(1, int(n*mul+0.5))
}

// Scan reads the web apps RunCloud set up. Apps it can't make sense of come
// back with a note instead of an error.
func Scan(f sys.Files) ([]App, error) {
	names, err := f.ReadDir(confDir)
	if err != nil {
		return nil, fmt.Errorf("no RunCloud configuration in %s: %w", confDir, err)
	}
	var apps []App
	for _, n := range names {
		if !strings.HasSuffix(n, ".conf") || n == "default_server.conf" {
			continue
		}
		name := strings.TrimSuffix(n, ".conf")
		if !f.Exists(path.Join(confDir, name+".domains.d")) {
			continue
		}
		apps = append(apps, scanApp(f, name))
	}
	return apps, nil
}

func scanApp(f sys.Files, name string) App {
	a := App{Name: name, Stack: Static}
	note := func(format string, args ...any) { a.Notes = append(a.Notes, fmt.Sprintf(format, args...)) }

	main, _ := f.ReadFile(path.Join(confDir, name+".d", "main.conf"))
	// Where requests go can be in any file of <app>.d (proxy.conf, php.conf …).
	all := ""
	inc, _ := f.ReadDir(path.Join(confDir, name+".d"))
	for _, n := range inc {
		b, _ := f.ReadFile(path.Join(confDir, name+".d", n))
		all += string(b) + "\n"
	}
	// RunCloud's "custom" web apps have no target of their own: the user's
	// file for location / in extra.d says where requests go.
	ext, _ := f.ReadDir(extraDir)
	for _, n := range ext {
		if strings.HasPrefix(n, name+".location.root.") && strings.HasSuffix(n, ".conf") {
			b, _ := f.ReadFile(path.Join(extraDir, n))
			all += string(b) + "\n"
		}
	}
	d := directives(string(main))
	if r := last(d["root"]); r != "" {
		m := homeRoot.FindStringSubmatch(r)
		if m == nil {
			note("web root %s isn't in /home/<user>/webapps/; not imported", r)
		} else {
			a.User, a.Root, a.PublicPath = m[1], "/home/"+m[1]+"/webapps/"+m[2], m[3]
			if a.PublicPath != "" && a.PublicPath != "public" {
				note("web root is %s/%s: the site serves <site>/%s", a.Root, a.PublicPath, a.PublicPath)
			}
		}
	} else {
		note("no root in %s.d/main.conf", name)
	}
	upload := sizeMB(last(d["client_max_body_size"]))

	switch {
	case strings.Contains(all, "fastcgi_pass"):
		a.Stack = Native
	case regexp.MustCompile(`proxy_pass\s+http://backend\b`).MatchString(all):
		a.Stack = Hybrid
	default:
		if m := regexp.MustCompile(`proxy_pass\s+https?://(?:127\.0\.0\.1|localhost):(\d+)`).FindStringSubmatch(all); m != nil {
			a.Stack, a.ProxyPort = Proxy, atoi(m[1])
		} else if strings.Contains(all, "proxy_pass") {
			note("requests go to a proxy_pass target tuimgmt doesn't know; check %s.d/", name)
		}
	}

	scanDomains(f, &a)
	scanPool(f, &a, upload)
	if a.User != "" {
		scanHome(f, &a)
	}
	scanExtras(f, &a)
	return a
}

func scanDomains(f sys.Files, a *App) {
	dir := path.Join(confDir, a.Name+".domains.d")
	files, _ := f.ReadDir(dir)
	for _, n := range files {
		if !strings.HasSuffix(n, ".conf") {
			continue
		}
		b, _ := f.ReadFile(path.Join(dir, n))
		// One file per domain; each server block names it.
		for _, block := range strings.Split(string(b), "server {")[1:] {
			d := directives(block)
			tls := len(d["ssl_certificate"]) > 0
			for _, sn := range d["server_name"] {
				for _, dom := range strings.Fields(sn) {
					dom = strings.ToLower(dom)
					switch {
					case strings.HasSuffix(dom, ".runcloud.link") || strings.HasSuffix(dom, ".temp-site.link"):
						if !slices.Contains(a.Preview, dom) {
							a.Preview = append(a.Preview, dom)
						}
						continue
					case !slices.Contains(a.Domains, dom):
						a.Domains = append(a.Domains, dom)
					}
					if tls && !slices.Contains(a.HTTPS, dom) {
						a.HTTPS = append(a.HTTPS, dom)
					}
				}
			}
		}
	}
}

func scanPool(f sys.Files, a *App, upload int) {
	dirs, _ := f.ReadDir("/etc")
	for _, d := range dirs {
		m := poolDir.FindStringSubmatch(d)
		if m == nil {
			continue
		}
		b, err := f.ReadFile(path.Join("/etc", d, "fpm.d", a.Name+".conf"))
		if err != nil {
			continue
		}
		a.PHPVersion = m[1] + "." + m[2]
		if a.Stack == Static {
			a.Stack = Native
		}
		p := iniValues(string(b))
		if u := last(p["user"]); u != "" && a.User != "" && u != a.User {
			a.Notes = append(a.Notes, fmt.Sprintf("the PHP pool runs as %s, the files belong to %s", u, a.User))
		}
		val := func(k string) string { return cmp.Or(last(p["php_admin_value["+k+"]"]), last(p["php_value["+k+"]"])) }
		a.MemoryMB = sizeMB(val("memory_limit"))
		for _, k := range []string{"upload_max_filesize", "post_max_size"} {
			if n := sizeMB(val(k)); n > 0 && (upload == 0 || n < upload) {
				upload = n
			}
		}
		break
	}
	a.UploadMB = upload
}

func scanHome(f sys.Files, a *App) {
	home := "/home/" + a.User
	if ur, ok := f.(interface {
		ReadUserFile(path, user string) ([]byte, error)
	}); ok && a.Root != "" {
		if b, err := ur.ReadUserFile(a.Root+"/.env", a.User); err == nil {
			a.Env = parseEnv(string(b))
		} else if i := strings.LastIndex(a.PublicPath, "/"); i > 0 { // web/public: the app is in web/
			if b, err := ur.ReadUserFile(a.Root+"/"+a.PublicPath[:i]+"/.env", a.User); err == nil {
				a.Env = parseEnv(string(b))
			}
		}
	}
	for _, k := range []string{"id_rsa", "id_ed25519", "id_ecdsa"} {
		t, err := f.Readlink(home + "/.ssh/" + k)
		if err == nil && !path.IsAbs(t) {
			t = path.Join(home, ".ssh", t)
		}
		if err == nil && !strings.HasPrefix(t, home+"/") {
			a.DeployKey = t
			a.Notes = append(a.Notes, fmt.Sprintf("~/.ssh/%s links to %s (RunCloud's deploy key): it's copied into ~/.ssh as a file", k, t))
		}
	}
	if f.Exists("/var/spool/cron/crontabs/" + a.User) {
		a.Notes = append(a.Notes, "the user has a crontab; it keeps working, or move its jobs to tuimgmt tasks")
	}
	if a.Stack == Hybrid {
		pub := a.Root
		if a.PublicPath != "" {
			pub += "/" + a.PublicPath
		}
		if ur, ok := f.(interface {
			ReadUserFile(path, user string) ([]byte, error)
		}); ok {
			if b, err := ur.ReadUserFile(pub+"/.htaccess", a.User); err == nil {
				if rest := unusualHtaccess(string(b)); len(rest) > 0 {
					a.Notes = append(a.Notes, "nginx doesn't read .htaccess; these lines need an nginx equivalent (tuimgmt site nginx): "+strings.Join(rest, " · "))
				}
			}
		}
	}
}

// redisKeys are the .env settings of Laravel that can say "redis".
var redisKeys = []string{"QUEUE_CONNECTION", "QUEUE_DRIVER", "CACHE_STORE", "CACHE_DRIVER", "SESSION_DRIVER", "BROADCAST_CONNECTION", "BROADCAST_DRIVER"}

func scanExtras(f sys.Files, a *App) {
	var rk []string
	for _, k := range redisKeys {
		if a.Env[k] == "redis" {
			rk = append(rk, k)
		}
	}
	if a.Env["REDIS_URL"] != "" {
		rk = append(rk, "REDIS_URL")
	}
	if len(rk) > 0 {
		a.Notes = append(a.Notes, "uses Redis ("+strings.Join(rk, ", ")+"): it keeps its access; after the cutover give it its own account with tuimgmt site attach (README: Moving a server off RunCloud)")
	}
	files, _ := f.ReadDir(extraDir)
	for _, n := range files {
		if strings.HasPrefix(n, a.Name+".") {
			a.Notes = append(a.Notes, "own nginx directives in "+path.Join(extraDir, n)+": move them to tuimgmt site nginx")
		}
	}
	sup, _ := f.ReadDir("/etc/supervisor/conf.d")
	for _, n := range sup {
		b, _ := f.ReadFile("/etc/supervisor/conf.d/" + n)
		if a.User != "" && (strings.Contains(string(b), "user="+a.User) || strings.Contains(string(b), a.Root)) {
			a.Notes = append(a.Notes, "Supervisor program /etc/supervisor/conf.d/"+n+" belongs to the app: set it up again with tuimgmt app")
		}
	}
}

// laravelHtaccess are the lines of Laravel's public/.htaccess, which tuimgmt's
// PHP vhost does already (front controller, Authorization header).
var laravelHtaccess = []string{
	"Options -MultiViews", "RewriteEngine On",
	"RewriteCond %{REQUEST_FILENAME} !-d", "RewriteCond %{REQUEST_FILENAME} !-f",
	"RewriteRule ^ index.php [L]", "RewriteCond %{HTTP:Authorization} .",
	"RewriteRule .* - [E=HTTP_AUTHORIZATION:%{HTTP:Authorization}]",
	"Options -MultiViews -Indexes",
}

// unusualHtaccess returns the directives beyond Laravel's standard ones.
func unusualHtaccess(s string) []string {
	var out []string
	lines := strings.Split(s, "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.Join(strings.Fields(lines[i]), " ")
		if l == "" || l[0] == '#' || l[0] == '<' || slices.Contains(laravelHtaccess, l) {
			continue
		}
		// Laravel's trailing slash redirect is two lines and a rule.
		if l == "RewriteCond %{REQUEST_URI} (.+)/$" {
			out = append(out, "trailing slash redirect")
			if i+1 < len(lines) && strings.Contains(lines[i+1], "%1 [L,R=301]") {
				i++
			}
			continue
		}
		out = append(out, l)
	}
	return out
}

func parseEnv(s string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		k, v, ok := strings.Cut(l, "=")
		if !ok || l[0] == '#' {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

func last(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

// appURLHost is the host of a URL such as Laravel's APP_URL, lowercase.
func appURLHost(u string) string {
	_, rest, ok := strings.Cut(u, "://")
	if !ok {
		return ""
	}
	h, _, _ := strings.Cut(rest, "/")
	h, _, _ = strings.Cut(h, ":")
	return strings.ToLower(h)
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// Site is the tuimgmt site an app becomes. installed are the PHP versions
// tuimgmt can run (newest last); a version it doesn't have becomes the
// nearest newer one. The notes tell what changes.
func (a App) Site(installed []string) (sites.Site, []string, error) {
	var notes []string
	if a.User == "" || a.Root == "" {
		return sites.Site{}, nil, fmt.Errorf("%s: no web root in /home/<user>/webapps/", a.Name)
	}
	if a.User == "runcloud" {
		return sites.Site{}, nil, fmt.Errorf("%s belongs to RunCloud's own user runcloud, which the cleanup removes; move it to another user in RunCloud first", a.Name)
	}
	if len(a.Domains) == 0 {
		return sites.Site{}, nil, fmt.Errorf("%s has only RunCloud's preview name; add a domain to it in RunCloud first", a.Name)
	}
	if err := validate.User(a.User); err != nil {
		return sites.Site{}, nil, fmt.Errorf("%s: user %s: %w", a.Name, a.User, err)
	}
	// The primary name: the app's own (APP_URL), else the first one with
	// a certificate, else the first.
	domains := slices.Clone(a.Domains)
	if i := slices.Index(domains, appURLHost(a.Env["APP_URL"])); i >= 0 {
		domains[0], domains[i] = domains[i], domains[0]
	} else if len(a.HTTPS) > 0 {
		i := slices.Index(domains, a.HTTPS[0])
		domains[0], domains[i] = domains[i], domains[0]
	}
	s := sites.Site{Domain: domains[0], Aliases: domains[1:], User: a.User, UploadMB: a.UploadMB, MemoryMB: a.MemoryMB}
	if a.PublicPath != "" && a.PublicPath != "public" {
		s.WebRoot = a.PublicPath
	}
	switch a.Stack {
	case Hybrid, Native:
		s.Type = sites.PHP
		v, ok := pickPHP(a.PHPVersion, installed)
		if !ok {
			return sites.Site{}, nil, fmt.Errorf("%s needs PHP %s; install PHP first (tuimgmt php add)", a.Name, a.PHPVersion)
		}
		if v != a.PHPVersion {
			notes = append(notes, fmt.Sprintf("PHP %s → %s", a.PHPVersion, v))
		}
		s.PHPVersion = v
		if a.Stack == Hybrid {
			notes = append(notes, "Apache is left out: nginx talks to PHP-FPM directly")
		}
	case Proxy:
		s.Type, s.Port = sites.Proxy, a.ProxyPort
		notes = append(notes, "the app keeps port "+strconv.Itoa(a.ProxyPort)+"; set up its Supervisor program with tuimgmt app")
	default:
		s.Type = sites.Static
	}
	if a.PublicPath == "" && s.Type != sites.Proxy {
		notes = append(notes, "the web root is the app's folder itself; its files go into public/")
	}
	if len(a.Preview) > 0 {
		notes = append(notes, "dropped RunCloud's preview name "+strings.Join(a.Preview, ", "))
	}
	if len(a.HTTPS) > 0 {
		s.HTTPS = true
		if s.CertPerName = len(a.Merged) > 0; s.CertPerName {
			notes = append(notes, "a new Let's Encrypt certificate for each of the domains")
		} else {
			notes = append(notes, "new Let's Encrypt certificate for "+strings.Join(s.Names(), ", "))
		}
	}
	if err := s.Validate(); err != nil {
		return sites.Site{}, nil, fmt.Errorf("%s: %w", a.Name, err)
	}
	return s, notes, nil
}

// pickPHP returns want if installed, else the oldest installed newer one.
func pickPHP(want string, installed []string) (string, bool) {
	if want == "" {
		return "", false
	}
	vs := slices.Clone(installed)
	slices.SortFunc(vs, cmpVersion)
	for _, v := range vs {
		if cmpVersion(v, want) >= 0 {
			return v, true
		}
	}
	return "", false
}

func cmpVersion(a, b string) int {
	ap, bp := strings.SplitN(a, ".", 2), strings.SplitN(b, ".", 2)
	for i := range 2 {
		x, y := 0, 0
		if i < len(ap) {
			x = atoi(ap[i])
		}
		if i < len(bp) {
			y = atoi(bp[i])
		}
		if x != y {
			return cmp.Compare(x, y)
		}
	}
	return 0
}

// Database is the MariaDB database the app's .env names, if any.
func (a App) Database() (db, user, host string) {
	if a.Env["DB_CONNECTION"] != "" && a.Env["DB_CONNECTION"] != "mysql" && a.Env["DB_CONNECTION"] != "mariadb" {
		return "", "", ""
	}
	return a.Env["DB_DATABASE"], a.Env["DB_USERNAME"], a.Env["DB_HOST"]
}
