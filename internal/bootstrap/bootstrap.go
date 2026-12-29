// Package bootstrap installs and configures the web stack on the first start:
// nginx, Supervisor, MariaDB, certbot, ufw, fail2ban and optionally PHP,
// PostgreSQL and Redis.
// Every step can run again; on a server that is already set up it changes
// nothing.
package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/docker"
	"tuimgmt/internal/fail2ban"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

// Options are the choices of the setup wizard.
type Options struct {
	PHP         bool
	PHPVersions []string // with PHP: these versions; empty: the latest
	PHPAll      bool     // with PHP: every version from MinPHP on
	MariaDB     bool     // install MariaDB (Debian's); off: a server without it (it is never removed)
	MySQL       bool     // with MariaDB: Ubuntu's MySQL instead (Ubuntu only; a server keeps the one it has)
	Postgres    bool     // install PostgreSQL (Debian's)
	Redis       bool     // install Redis (Debian's), with ACL users per site
	RedisShared bool     // a Redis apps use already keeps letting them in without a site's user (RunCloud import)
	Firewall    bool
	AutoUpdates bool
	Email       string // for Let's Encrypt; may be empty
	// Staged prepares a server whose web server is still another one's
	// (a RunCloud import): nginx's configuration without the nginx package
	// (nginx-common only), nothing started on 80/443, no firewall, MariaDB,
	// Redis or fail2ban changes. A setup without it finishes the job.
	Staged bool
}

// DBFlavor is the database server the options install.
func (o Options) DBFlavor() *mariadb.Flavor {
	if o.MySQL {
		return mariadb.MySQL
	}
	return mariadb.MariaDB
}

// CheckDB refuses a database server the OS has no packages of, or the one
// that isn't installed while the other one is: they conflict.
func CheckDB(osr sys.OSRelease, f sys.Files, want *mariadb.Flavor) error {
	if want.UbuntuOnly && osr.ID != "ubuntu" {
		return fmt.Errorf("%s is only offered on Ubuntu; %s has MariaDB", want.Name, osr.PrettyName)
	}
	if have := mariadb.Detect(f); have != nil && have != want {
		return fmt.Errorf("%s is installed; %s can't be installed next to it (they share port 3306 and /etc/mysql)", have.Name, want.Name)
	}
	return nil
}

// DefaultOptions are what the wizard starts with.
func DefaultOptions() Options { return Options{MariaDB: true, Firewall: true, AutoUpdates: true} }

// Detected are the options for a server that may be set up already: what
// is installed (MariaDB unless an earlier setup left it out, PostgreSQL,
// Redis, PHP) and the settings of state.json; a setup with them keeps the
// server as it is.
func Detected(r sys.Runner, f sys.Files, statePath string) Options {
	o := DefaultOptions()
	if st, err := LoadState(f, statePath); err == nil {
		o.MariaDB = !st.NoMariaDB
		o.Firewall, o.AutoUpdates, o.Email = st.Firewall, st.AutoUpdates, st.Email
	}
	if fl := mariadb.Detect(f); fl != nil {
		o.MariaDB, o.MySQL = true, fl == mariadb.MySQL
	}
	o.Postgres = postgres.NewManager(r, f).Installed()
	o.Redis = redis.NewManager(r, f).Installed()
	return o
}

// State is written to /etc/tuimgmt/state.json when the bootstrap completes.
type State struct {
	SetupAt       time.Time `json:"setup_at"`
	ToolVersion   string    `json:"tool_version"`
	OS            string    `json:"os"`
	PHPVersion    string    `json:"php_version,omitempty"`
	Firewall      bool      `json:"firewall"`
	AutoUpdates   bool      `json:"auto_updates"`
	Email         string    `json:"email,omitempty"`
	SSHPorts      []int     `json:"ssh_ports"`
	PortMin       int       `json:"port_min,omitempty"` // app ports; 0: the default
	PortMax       int       `json:"port_max,omitempty"`
	BackupKeep    int       `json:"backup_keep,omitempty"`     // backups per site; 0: the default
	BackupRemote  string    `json:"backup_remote,omitempty"`   // user@host:/path the backups are copied to
	BackupNoLocal bool      `json:"backup_no_local,omitempty"` // run --all: only restic snapshots, no archives in /var/backups
	BackupPort    int       `json:"backup_port,omitempty"`     // its SSH port; 0: 22
	BackupRestic  string    `json:"backup_restic,omitempty"`   // restic repository (shown; the settings are in /etc/tuimgmt/restic.env)
	NoMariaDB     bool      `json:"no_mariadb,omitempty"`      // set up without MariaDB: a setup run again leaves it out too
}

// LoadState reads state.json.
func LoadState(f sys.Files, path string) (State, error) {
	var s State
	b, err := f.ReadFile(path)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// Env is what the steps work with.
type Env struct {
	Runner  sys.Runner
	Files   sys.Files
	Paths   sys.Paths
	OS      sys.OSRelease
	DryRun  bool
	Version string
	// SSHPorts is filled by PreChecks.
	SSHPorts []int
	// Log gets a line for every command and its output.
	Log func(string)

	// WantPHP is the PHP version to install; empty: the latest.
	WantPHP string

	// Found while running: the PHP versions installed, the newest first
	// (PHPVersion, the default for new sites).
	PHPVersion  string
	PHPVersions []string
}

func (e *Env) log(format string, a ...any) {
	if e.Log != nil {
		e.Log(fmt.Sprintf(format, a...))
	}
}

// exec runs a command that changes something and logs it.
func (e *Env) exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	e.log("$ %s", sys.CommandLine(name, args...))
	res, err := e.Runner.Exec(ctx, name, args...)
	if out := strings.TrimSpace(res.Stdout + res.Stderr); out != "" && !e.DryRun {
		for l := range strings.SplitSeq(out, "\n") {
			e.log("  %s", l)
		}
	}
	return res, err
}

// stream runs a long command and logs its output as it comes.
func (e *Env) stream(ctx context.Context, name string, args ...string) error {
	e.log("$ %s", sys.CommandLine(name, args...))
	_, err := e.Runner.Stream(ctx, func(l string) {
		if strings.TrimSpace(l) != "" {
			e.log("  %s", l)
		}
	}, name, args...)
	return err
}

// Step is one part of the bootstrap. Run tells whether it changed anything.
type Step struct {
	Name string
	Run  func(ctx context.Context, e *Env, o Options) (bool, error)
}

// Steps lists what the bootstrap does for these options, in order.
func Steps(o Options) []Step {
	s := []Step{
		{"Update package lists", stepAptUpdate},
		{"Install packages", stepPackages},
	}
	if o.PHP {
		s = append(s, Step{"Add PHP repository", stepPHPRepo}, Step{"Install PHP", stepPHP})
	}
	if o.Postgres {
		s = append(s, Step{"Install PostgreSQL", stepPostgres})
	}
	if o.Redis && !o.Staged {
		s = append(s, Step{"Install Redis", stepRedis})
	}
	s = append(s,
		Step{"Configure nginx", stepNginx},
	)
	if o.MariaDB && !o.Staged {
		s = append(s, Step{"Secure " + o.DBFlavor().Name, stepMariaDB})
	}
	if !o.Staged {
		s = append(s,
			Step{"Configure Supervisor", stepSupervisor},
			Step{"Configure fail2ban", stepFail2ban},
		)
	}
	if o.Firewall && !o.Staged {
		s = append(s, Step{"Enable firewall (ufw)", stepUFW})
	}
	s = append(s, Step{"Enable certificate renewal", stepCertbot})
	if o.AutoUpdates {
		s = append(s, Step{"Enable automatic security updates", stepAutoUpdates})
	}
	s = append(s,
		Step{"Rotate the audit log", stepAuditRotate},
		Step{"Login banner", stepMOTD},
		Step{"Start services", stepServices},
		Step{"Save state", stepState},
	)
	return s
}

// EventKind says what an Event reports.
type EventKind int

const (
	StepStarted EventKind = iota
	StepDone
	LogLine
	Finished
)

// Event reports progress to the UI.
type Event struct {
	Kind    EventKind
	Step    int
	Line    string
	Changed bool
	Err     error
}

// Run runs all steps, sends progress to events and closes it at the end.
// It stops at the first step that fails.
func Run(ctx context.Context, e *Env, o Options, events chan<- Event) error {
	defer close(events)
	e.Log = func(l string) { events <- Event{Kind: LogLine, Line: l} }
	err := run(ctx, e, o, func(i int, started bool, changed bool, err error) {
		if started {
			events <- Event{Kind: StepStarted, Step: i}
		} else {
			events <- Event{Kind: StepDone, Step: i, Changed: changed, Err: err}
		}
	})
	events <- Event{Kind: Finished, Err: err}
	return err
}

func run(ctx context.Context, e *Env, o Options, report func(i int, started, changed bool, err error)) error {
	if o.MariaDB && !o.Staged {
		if err := CheckDB(e.OS, e.Files, o.DBFlavor()); err != nil {
			return err
		}
	}
	if !e.DryRun {
		lock, err := sys.LockChanges(ctx, e.Paths.ChangeLock, func(l string) { e.log("%s", l) })
		if err != nil {
			return err
		}
		defer lock.Release()
		_ = sys.Audit(e.Paths.AuditLog, "bootstrap", fmt.Sprintf("started (%+v)", redact(o)))
	}
	for i, st := range Steps(o) {
		report(i, true, false, nil)
		changed, err := st.Run(ctx, e, o)
		report(i, false, changed, err)
		if err != nil {
			err = fmt.Errorf("%s: %w", st.Name, err)
			if !e.DryRun {
				_ = sys.Audit(e.Paths.AuditLog, "bootstrap", "failed: "+err.Error())
			}
			return err
		}
	}
	if !e.DryRun {
		_ = sys.Audit(e.Paths.AuditLog, "bootstrap", "completed")
	}
	return nil
}

func redact(o Options) Options {
	if o.Email != "" {
		o.Email = "(set)"
	}
	return o
}

// --- steps ---------------------------------------------------------------

var aptOpts = []string{
	"-y", "-o", "DPkg::Lock::Timeout=300",
	"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold",
}

func aptInstall(ctx context.Context, e *Env, pkgs []string) error {
	return e.stream(ctx, "apt-get", append(append([]string{"install"}, aptOpts...), pkgs...)...)
}

func stepAptUpdate(ctx context.Context, e *Env, _ Options) (bool, error) {
	// An earlier run that was cut off (SSH dropped) can leave dpkg half
	// done; apt refuses to install anything until it is finished.
	if res, err := e.Runner.Query(ctx, "dpkg", "--audit"); err == nil && strings.TrimSpace(res.Stdout) != "" {
		e.log("dpkg was interrupted earlier; finishing it")
		err := e.stream(ctx, "dpkg", "--configure", "-a", "--force-confdef", "--force-confold")
		// Cut off while it unpacked a package: that one must be installed
		// again before anything else works. dpkg may skip it without an error.
		broken := reinstall(ctx, e)
		if len(broken) == 0 && err != nil {
			return false, err
		}
		if len(broken) > 0 {
			e.log("installing again: %s", strings.Join(broken, " "))
			if err := e.stream(ctx, "apt-get", "update", "-o", "DPkg::Lock::Timeout=300"); err != nil {
				return false, err
			}
			args := append([]string{"install", "--reinstall", "--fix-broken"}, aptOpts...)
			if err := e.stream(ctx, "apt-get", append(args, broken...)...); err != nil {
				return false, err
			}
		}
	}
	return false, e.stream(ctx, "apt-get", "update", "-o", "DPkg::Lock::Timeout=300")
}

// reinstall lists the packages dpkg wants to have installed again.
func reinstall(ctx context.Context, e *Env) []string {
	res, _ := e.Runner.Query(ctx, "dpkg-query", "-W", "-f=${db:Status-Eflag} ${binary:Package}\n")
	var out []string
	for l := range strings.Lines(res.Stdout) {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "reinstreq" {
			out = append(out, f[1])
		}
	}
	return out
}

// BasePackages are installed on every server.
func BasePackages(o Options) []string {
	p := []string{
		"nginx", "supervisor",
		"certbot", "python3-certbot-nginx", "ufw", "fail2ban", "python3-systemd",
		"curl", "ca-certificates", "rsync", "openssh-client", "nano", "logrotate", "sudo",
	}
	if o.MariaDB {
		p = append(p, o.DBFlavor().Packages...)
	}
	if o.AutoUpdates {
		p = append(p, "unattended-upgrades")
	}
	if o.Staged { // nginx and ufw conflict with what still runs; certbot's nginx plugin needs nginx
		p = slices.DeleteFunc(p, func(x string) bool { return x == "nginx" || x == "ufw" || x == "python3-certbot-nginx" })
		p = append(p, "nginx-common")
	}
	return p
}

// StagedPackages are left out by a staged setup and installed at the cutover.
var StagedPackages = []string{"nginx", "ufw", "python3-certbot-nginx"}

// missingPackages asks dpkg which of pkgs aren't installed.
func missingPackages(ctx context.Context, e *Env, pkgs []string) []string {
	args := append([]string{"-W", "-f=${Package} ${db:Status-Status}\n"}, pkgs...)
	res, _ := e.Runner.Query(ctx, "dpkg-query", args...) // exit 1 when some are unknown
	installed := map[string]bool{}
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "installed" {
			installed[strings.Split(f[0], ":")[0]] = true
		}
	}
	var missing []string
	for _, p := range pkgs {
		if !installed[p] {
			missing = append(missing, p)
		}
	}
	return missing
}

// keepPackages marks installed packages as wanted. One that came as another
// package's dependency would otherwise go when that one does: apt autoremove
// and unattended-upgrades remove what nothing needs any more.
func keepPackages(ctx context.Context, e *Env, pkgs []string) (bool, error) {
	if len(pkgs) == 0 {
		return false, nil
	}
	res, err := e.Runner.Query(ctx, "apt-mark", append([]string{"showauto"}, pkgs...)...)
	if err != nil {
		return false, err
	}
	auto := strings.Fields(res.Stdout)
	if len(auto) == 0 {
		return false, nil
	}
	_, err = e.exec(ctx, "apt-mark", append([]string{"manual"}, auto...)...)
	return err == nil, err
}

func installMissing(ctx context.Context, e *Env, pkgs []string) (bool, error) {
	missing := missingPackages(ctx, e, pkgs)
	kept, err := keepPackages(ctx, e, slices.DeleteFunc(slices.Clone(pkgs), func(p string) bool { return slices.Contains(missing, p) }))
	if err != nil {
		return kept, err
	}
	if len(missing) == 0 {
		e.log("all %d packages are installed", len(pkgs))
		return kept, nil
	}
	e.log("installing %d packages: %s", len(missing), strings.Join(missing, " "))
	return true, aptInstall(ctx, e, missing)
}

func stepPackages(ctx context.Context, e *Env, o Options) (bool, error) {
	return installMissing(ctx, e, BasePackages(o))
}

const (
	suryKeyring = "/usr/share/keyrings/debsuryorg-archive-keyring.gpg"
	suryList    = "/etc/apt/sources.list.d/php-sury.list"
	suryKeyDeb  = "https://packages.sury.org/debsuryorg-archive-keyring.deb"
)

// What a3bf574 (the first Ubuntu version) wrote: the ondrej/php PPA. It has
// no packages for 26.04, while packages.sury.org builds for Ubuntu 24.04 and
// 26.04 too, so sury.org is used everywhere and these are taken away.
const (
	ondrejKeyring = "/etc/apt/keyrings/ondrej-php.asc"
	ondrejList    = "/etc/apt/sources.list.d/php-ondrej.list"
)

// stepPHPRepo adds the repository PHP comes from: packages.sury.org, which
// builds for Debian 12/13 and Ubuntu 24.04/26.04.
func stepPHPRepo(ctx context.Context, e *Env, o Options) (bool, error) {
	changed := false
	if b, err := e.Files.ReadFile(ondrejList); err == nil && strings.HasPrefix(string(b), Header) {
		e.log("replacing the ondrej/php PPA by packages.sury.org")
		if _, err := e.Files.Remove(ondrejList); err != nil {
			return false, err
		}
		if _, err := e.Files.Remove(ondrejKeyring); err != nil {
			return true, err
		}
		changed = true
	}
	ch, err := stepSuryRepo(ctx, e, o)
	if changed && !ch && err == nil {
		// the sury list was there already: apt must forget the PPA
		err = e.stream(ctx, "apt-get", "update", "-o", "DPkg::Lock::Timeout=300")
	}
	return changed || ch, err
}

func stepSuryRepo(ctx context.Context, e *Env, _ Options) (bool, error) {
	changed := false
	if !e.Files.Exists(suryKeyring) {
		// Not in /tmp: another user could have made a file of that name.
		const dir = "/var/cache/tuimgmt"
		if _, err := e.exec(ctx, "install", "-d", "-m", "700", "-o", "root", "-g", "root", dir); err != nil {
			return false, err
		}
		tmp := dir + "/debsuryorg-archive-keyring.deb"
		if _, err := e.exec(ctx, "curl", "-fsSLo", tmp, suryKeyDeb); err != nil {
			return false, err
		}
		if _, err := e.exec(ctx, "dpkg", "-i", tmp); err != nil {
			return false, err
		}
		_, _ = e.Files.Remove(tmp)
		changed = true
	}
	codename := e.OS.VersionCodename
	if codename == "" {
		return changed, errors.New("unknown codename of the OS release")
	}
	ch, err := e.Files.WriteFile(suryList, suryListContent(codename), 0o644)
	if err != nil {
		return changed, err
	}
	if ch {
		changed = true
		if err := e.stream(ctx, "apt-get", "update", "-o", "DPkg::Lock::Timeout=300"); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

var phpFPMPkg = regexp.MustCompile(`^php(\d+)\.(\d+)-fpm\b`)

// LatestPHP picks the highest version out of `apt-cache search --names-only`.
func LatestPHP(aptCacheOut string) string {
	best, bestMaj, bestMin := "", -1, -1
	for line := range strings.SplitSeq(aptCacheOut, "\n") {
		m := phpFPMPkg.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		maj, _ := strconv.Atoi(m[1])
		mn, _ := strconv.Atoi(m[2])
		if maj > bestMaj || (maj == bestMaj && mn > bestMin) {
			best, bestMaj, bestMin = m[1]+"."+m[2], maj, mn
		}
	}
	return best
}

// PHPExtensions are installed with PHP when the repository has them
// (opcache is built in from PHP 8.5 on, for example).
var PHPExtensions = []string{"fpm", "cli", "mysql", "curl", "gd", "intl", "mbstring", "xml", "zip", "bcmath", "opcache"}

// MinPHP is the oldest PHP version tuimgmt installs.
const MinPHP = "8.3"

// supportedPHP keeps the versions from MinPHP on.
func supportedPHP(vs []string) []string {
	return slices.DeleteFunc(slices.Clone(vs), func(v string) bool { return ComparePHP(v, MinPHP) < 0 })
}

// phpWanted is what stepPHP installs: e.WantPHP, the versions of the
// options, all supported ones, or the latest.
func phpWanted(e *Env, o Options, avail []string) ([]string, error) {
	want := o.PHPVersions
	if e.WantPHP != "" {
		want = []string{e.WantPHP}
	}
	latest := "X.Y" // the sury repo isn't really added in a dry run
	if len(avail) > 0 {
		latest = avail[0]
	} else if !e.DryRun {
		return nil, fmt.Errorf("no php%s-fpm or newer found in the repositories", MinPHP)
	}
	switch {
	case o.PHPAll && e.WantPHP == "":
		if len(avail) == 0 {
			return []string{latest}, nil
		}
		return avail, nil
	case len(want) == 0:
		return []string{latest}, nil
	}
	for _, v := range want {
		if err := ValidPHPVersion(v); err != nil {
			return nil, err
		}
		if ComparePHP(v, MinPHP) < 0 {
			return nil, fmt.Errorf("PHP %s is too old: %s or newer", v, MinPHP)
		}
		if !slices.Contains(avail, v) && !e.DryRun {
			return nil, fmt.Errorf("the repositories have no php%s-fpm (available: %s)", v, strings.Join(avail, ", "))
		}
	}
	return want, nil
}

func stepPHP(ctx context.Context, e *Env, o Options) (bool, error) {
	res, err := e.Runner.Query(ctx, "apt-cache", "search", "--names-only", `^php[0-9]+\.[0-9]+-fpm$`)
	if err != nil {
		return false, err
	}
	vs, err := phpWanted(e, o, supportedPHP(parsePHPList(res.Stdout)))
	if err != nil {
		return false, err
	}
	slices.SortFunc(vs, func(a, b string) int { return ComparePHP(b, a) })
	e.PHPVersion, e.PHPVersions = vs[0], vs
	e.log("PHP: %s", strings.Join(vs, ", "))
	var pkgs []string
	for _, v := range vs {
		pkgs = append(pkgs, phpPackages(ctx, e, v)...)
	}
	pkgs = append(pkgs, "composer")
	return installMissing(ctx, e, pkgs)
}

// phpPackages are the packages of one PHP version that the repositories have.
func phpPackages(ctx context.Context, e *Env, v string) []string {
	avail := map[string]bool{}
	if res, err := e.Runner.Query(ctx, "apt-cache", "pkgnames", "php"+v+"-"); err == nil {
		for l := range strings.SplitSeq(res.Stdout, "\n") {
			avail[strings.TrimSpace(l)] = true
		}
	}
	var pkgs []string
	for _, ext := range PHPExtensions {
		p := "php" + v + "-" + ext
		if avail[p] || ext == "fpm" || e.DryRun {
			pkgs = append(pkgs, p)
		}
	}
	return pkgs
}

const (
	nginxConfPath    = "/etc/nginx/conf.d/tuimgmt.conf"
	nginxDefaultPath = "/etc/nginx/sites-available/000-tuimgmt-default"
	nginxDefaultLink = "/etc/nginx/sites-enabled/000-tuimgmt-default"
	nginxDebianLink  = "/etc/nginx/sites-enabled/default"
)

func stepNginx(ctx context.Context, e *Env, o Options) (bool, error) {
	mainConf, _ := e.Files.ReadFile("/etc/nginx/nginx.conf")
	tx := sys.NewTxn(e.Files)
	steps := []func() (bool, error){
		func() (bool, error) { return tx.WriteFile(nginxConfPath, nginxConf(string(mainConf)), 0o644) },
		func() (bool, error) { return tx.WriteFile(nginxDefaultPath, nginxDefault(sys.HasIPv6()), 0o644) },
		func() (bool, error) { return tx.Symlink(nginxDefaultPath, nginxDefaultLink) },
		func() (bool, error) { return tx.Remove(nginxDebianLink) },
	}
	for _, s := range steps {
		if _, err := s(); err != nil {
			return tx.Changed(), errors.Join(err, tx.Rollback())
		}
	}
	if !tx.Changed() {
		e.log("nginx configuration is up to date")
		return false, nil
	}
	if _, err := e.exec(ctx, "nginx", "-t"); err != nil {
		e.log("nginx -t failed, restoring the previous configuration")
		return true, errors.Join(err, tx.Rollback())
	}
	if o.Staged {
		e.log("nginx isn't started yet: another web server has ports 80 and 443")
		return true, nil
	}
	_, err := e.exec(ctx, "systemctl", "reload-or-restart", "nginx")
	return true, err
}

var mariadbConfPath = mariadb.MariaDB.ConfPath

var safeHost = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)

func stepMariaDB(ctx context.Context, e *Env, o Options) (bool, error) {
	fl := mariadb.Detect(e.Files) // what got installed; a dry run: what would be
	if fl == nil {
		fl = o.DBFlavor()
	}
	changed, err := e.Files.WriteFile(fl.ConfPath, []byte(fl.Conf(Header)), 0o644)
	if err != nil {
		return false, err
	}
	if fl == mariadb.MySQL {
		moved, err := ownMySQLConf(ctx, e)
		if err != nil {
			return changed, err
		}
		changed = changed || moved
	}
	verb := "start"
	if changed {
		verb = "restart"
	}
	if _, err := e.exec(ctx, "systemctl", verb, fl.Service); err != nil {
		return changed, err
	}
	// What mysql_secure_installation does. root keeps unix_socket login
	// (auth_socket on MySQL), which is Debian's and Ubuntu's default.
	stmts := []string{
		"DROP USER IF EXISTS ''@'localhost'",
		"DROP USER IF EXISTS ''@'%'",
	}
	if h, _ := os.Hostname(); h != "" && safeHost.MatchString(h) {
		stmts = append(stmts, "DROP USER IF EXISTS ''@'"+h+"'")
	}
	stmts = append(stmts,
		"DROP DATABASE IF EXISTS test",
		`DELETE FROM mysql.db WHERE Db='test' OR Db='test\\_%'`,
		"FLUSH PRIVILEGES",
	)
	_, err = e.exec(ctx, fl.Client, "--batch", "-e", strings.Join(stmts, ";\n")+";")
	return changed, err
}

const (
	mysqlCnf   = "/etc/mysql/mysql.cnf"
	mariadbCnf = "/etc/mysql/mariadb.cnf"
	myCnfLink  = "/etc/alternatives/my.cnf"
)

// ownMySQLConf makes MySQL read its own mysql.cnf when my.cnf leads to
// MariaDB's. The package mariadb-common (a dependency of RunCloud's PHP)
// takes my.cnf over; mysql.conf.d, with tuimgmt's settings, isn't read then.
// And once apt removes the package as unused, next to Oracle's mysql-common
// my.cnf still leads to its file, whose mariadb.conf.d is gone: MySQL doesn't
// come up at the next start.
func ownMySQLConf(ctx context.Context, e *Env) (bool, error) {
	if to, err := e.Files.Readlink(myCnfLink); err != nil || to != mariadbCnf || !e.Files.Exists(mysqlCnf) {
		return false, nil
	}
	if _, err := e.exec(ctx, "runuser", "-u", "mysql", "--", mariadb.MySQL.Server, "--defaults-file="+mysqlCnf, "--validate-config"); err != nil {
		return false, fmt.Errorf("MySQL reads MariaDB's settings (%s) and doesn't accept its own (%s): %w", mariadbCnf, mysqlCnf, err)
	}
	if _, err := e.exec(ctx, "update-alternatives", "--set", "my.cnf", mysqlCnf); err != nil {
		return false, err
	}
	// After failed starts in a row systemd refuses the next one for a while.
	_, _ = e.exec(ctx, "systemctl", "reset-failed", mariadb.MySQL.Service)
	return true, nil
}

func stepSupervisor(ctx context.Context, e *Env, _ Options) (bool, error) {
	b, err := e.Files.ReadFile("/etc/supervisor/supervisord.conf")
	if err == nil && !strings.Contains(string(b), "conf.d/*.conf") {
		e.log("warning: supervisord.conf doesn't include /etc/supervisor/conf.d/*.conf")
	}
	_, err = e.exec(ctx, "systemctl", "enable", "--now", "supervisor")
	return false, err
}

const fail2banJailPath = fail2ban.ConfPath

func stepFail2ban(ctx context.Context, e *Env, _ Options) (bool, error) {
	tx := sys.NewTxn(e.Files)
	// Settings changed since (Fail2ban screen) stay; only the SSH ports follow sshd.
	c := fail2ban.DefaultConfig(e.SSHPorts)
	if b, err := e.Files.ReadFile(fail2banJailPath); err == nil {
		if old, ok := fail2ban.ParseConfig(string(b)); ok {
			c = old
			c.SSHPorts = e.SSHPorts
		}
	}
	changed, err := fail2ban.Write(tx, c)
	if err != nil {
		return false, errors.Join(err, tx.Rollback())
	}
	fm := &fail2ban.Manager{R: e.Runner, F: e.Files, Log: func(s string) { e.log("%s", s) }}
	if !changed {
		e.log("fail2ban configuration is up to date")
		if _, err := e.exec(ctx, "systemctl", "enable", "--now", "fail2ban"); err != nil {
			return false, err
		}
		return fm.SyncAttacks(ctx, c.Enabled[fail2ban.AttacksJail])
	}
	if _, err := e.exec(ctx, "fail2ban-client", "--test"); err != nil {
		e.log("fail2ban configuration test failed, restoring the previous one")
		return true, errors.Join(err, tx.Rollback())
	}
	if _, err := e.exec(ctx, "systemctl", "enable", "fail2ban"); err != nil {
		return true, err
	}
	if _, err = e.exec(ctx, "systemctl", "restart", "fail2ban"); err != nil {
		return true, err
	}
	_, err = fm.SyncAttacks(ctx, c.Enabled[fail2ban.AttacksJail])
	return true, err
}

func stepUFW(ctx context.Context, e *Env, _ Options) (bool, error) {
	wasActive := sys.FirewallStatus(ctx, e.Runner) == "active"
	cmds := [][]string{}
	for _, p := range e.SSHPorts {
		cmds = append(cmds, []string{"allow", fmt.Sprintf("%d/tcp", p), "comment", "SSH"})
	}
	cmds = append(cmds,
		[]string{"allow", "80/tcp", "comment", "HTTP"},
		[]string{"allow", "443/tcp", "comment", "HTTPS"},
		[]string{"default", "deny", "incoming"},
		[]string{"default", "allow", "outgoing"},
		[]string{"--force", "enable"},
	)
	for _, c := range cmds {
		if _, err := e.exec(ctx, "ufw", c...); err != nil {
			return !wasActive, err
		}
	}
	return !wasActive, nil
}

func stepCertbot(ctx context.Context, e *Env, _ Options) (bool, error) {
	// After a renewal nginx must reload to use the new certificate.
	changed, err := e.Files.WriteFile(certs.HookPath, []byte(certs.HookScript), 0o755)
	if err != nil {
		return false, err
	}
	// HTTP challenges come from a root-owned folder (older versions used
	// each site's public/): rewrite the vhosts, then the renewal configs.
	// Repair also fixes what older versions did wrong.
	cm := certs.NewManager(e.Runner, e.Files, "")
	cm.Log = e.Log
	if err := cm.EnsureACMERoot(ctx); err != nil { // install -d: idempotent
		return changed, err
	}
	sm := sites.NewManager(e.Runner, e.Files, supervisor.NewManager(e.Runner, e.Files, e.DryRun))
	sm.Log = e.Log
	if sm.DB = mariadb.NewIfInstalled(e.Runner, e.Files); sm.DB != nil {
		sm.DB.Log = e.Log
	}
	if n, err := sm.Repair(ctx); err != nil {
		return changed, err
	} else if n > 0 {
		changed = true
	}
	if names, err := cm.MigrateWebroots(); err != nil {
		return changed, err
	} else if len(names) > 0 {
		changed = true
	}
	_, err = e.exec(ctx, "systemctl", "enable", "--now", "certbot.timer")
	return changed, err
}

// MariaDBPackages are installed with MariaDB.
var MariaDBPackages = mariadb.MariaDB.Packages

// InstallMariaDB installs and secures MariaDB on a server set up without it
// (Settings); run again, it puts tuimgmt's settings back.
func InstallMariaDB(ctx context.Context, e *Env) error { return InstallDB(ctx, e, mariadb.MariaDB) }

// InstallDB is InstallMariaDB for MariaDB or MySQL.
func InstallDB(ctx context.Context, e *Env, fl *mariadb.Flavor) error {
	if err := CheckDB(e.OS, e.Files, fl); err != nil {
		return err
	}
	if _, err := installMissing(ctx, e, fl.Packages); err != nil {
		return err
	}
	if _, err := stepMariaDB(ctx, e, Options{MySQL: fl == mariadb.MySQL}); err != nil {
		return err
	}
	if _, err := e.exec(ctx, "systemctl", "enable", fl.Service); err != nil {
		return err
	}
	if e.DryRun || !e.Files.Exists(e.Paths.StateFile) {
		return nil
	}
	return UpdateState(e.Files, e.Paths.StateFile, func(s *State) error {
		s.NoMariaDB = false
		return nil
	})
}

// InstallPostgres installs PostgreSQL (Settings).
func InstallPostgres(ctx context.Context, e *Env) error {
	_, err := stepPostgres(ctx, e, Options{})
	return err
}

// InstallRedis installs Redis and sets up its ACL file (Settings); run
// again, it puts tuimgmt's settings back.
func InstallRedis(ctx context.Context, e *Env) error {
	rd := redis.NewManager(e.Runner, e.Files)
	rd.Log = e.Log
	return rd.Install(ctx, false)
}

// SetRedisShared turns Redis's access without a site's user on or off.
func SetRedisShared(ctx context.Context, e *Env, on bool) error {
	rd := redis.NewManager(e.Runner, e.Files)
	rd.Log = e.Log
	return rd.SetShared(ctx, on)
}

// InstallDocker installs Docker for container apps (Settings, `tuimgmt
// settings docker on`); it isn't a setup step.
func InstallDocker(ctx context.Context, e *Env) error {
	dk := docker.NewManager(e.Runner, e.Files)
	dk.Log = e.Log
	return dk.Install(ctx)
}

func stepPostgres(ctx context.Context, e *Env, _ Options) (bool, error) {
	pg := postgres.NewManager(e.Runner, e.Files)
	pg.Log = e.Log
	if pg.Installed() {
		return false, nil
	}
	return true, pg.Install(ctx)
}

func stepRedis(ctx context.Context, e *Env, o Options) (bool, error) {
	rd := redis.NewManager(e.Runner, e.Files)
	rd.Log = e.Log
	if rd.Installed() && e.Files.Exists(redis.ACLFile) {
		return rd.Refresh(ctx) // newer rules from an update of tuimgmt
	}
	return true, rd.Install(ctx, o.RedisShared)
}

func stepAutoUpdates(ctx context.Context, e *Env, _ Options) (bool, error) {
	return e.Files.WriteFile("/etc/apt/apt.conf.d/20auto-upgrades", []byte(autoUpgradesConf), 0o644)
}

// MOTDPath adds a line to the login banner (Debian and Ubuntu both run
// /etc/update-motd.d at login): people and AI assistants on the server learn
// that tuimgmt manages it and where its guide is.
const MOTDPath = "/etc/update-motd.d/90-tuimgmt"

const motdScript = `#!/bin/sh
# Managed by tuimgmt. Changes made by hand are overwritten.
echo
echo "This server is managed by tuimgmt: sudo tuimgmt (TUI) · sudo tuimgmt help guide (how it works)"
`

// WriteMOTD writes the login banner line; it tells whether it changed.
func WriteMOTD(f sys.Files) (bool, error) { return f.WriteFile(MOTDPath, []byte(motdScript), 0o755) }

func stepMOTD(_ context.Context, e *Env, _ Options) (bool, error) { return WriteMOTD(e.Files) }

// AuditRotatePath is the logrotate configuration of the audit log.
const AuditRotatePath = "/etc/logrotate.d/tuimgmt"

// auditRotateConf keeps a year of the audit log. tuimgmt opens the file for
// each record, so nothing has to be told about a rotation.
func auditRotateConf(log string) []byte {
	return []byte(Header + log + ` {
	monthly
	rotate 12
	compress
	delaycompress
	missingok
	notifempty
	create 0600 root root
}
`)
}

func stepAuditRotate(ctx context.Context, e *Env, _ Options) (bool, error) {
	return e.Files.WriteFile(AuditRotatePath, auditRotateConf(e.Paths.AuditLog), 0o644)
}

// Services are started and enabled at the end of the bootstrap.
func Services(o Options, phpVersions ...string) []string {
	s := []string{"nginx", "supervisor"}
	if o.MariaDB {
		s = append(s, o.DBFlavor().Service)
	}
	s = append(s, "fail2ban")
	for _, v := range phpVersions {
		s = append(s, "php"+v+"-fpm")
	}
	return s
}

func stepServices(ctx context.Context, e *Env, o Options) (bool, error) {
	units := Services(o, e.PHPVersions...)
	if o.Staged { // only what doesn't touch what still serves the sites
		units = slices.DeleteFunc(units, func(u string) bool { return u == "nginx" || u == "mariadb" || u == "fail2ban" })
	}
	if _, err := e.exec(ctx, "systemctl", append([]string{"enable", "--now"}, units...)...); err != nil {
		return false, err
	}
	if e.DryRun {
		return false, nil
	}
	res, _ := e.Runner.Query(ctx, "systemctl", append([]string{"is-active"}, units...)...)
	states := strings.Fields(res.Stdout)
	var bad []string
	for i, u := range units {
		if i >= len(states) || states[i] != "active" {
			bad = append(bad, u)
		}
	}
	if len(bad) > 0 {
		return false, fmt.Errorf("not running: %s (see journalctl -u %s)", strings.Join(bad, ", "), bad[0])
	}
	e.log("running: %s", strings.Join(units, ", "))
	return false, nil
}

func stepState(_ context.Context, e *Env, o Options) (bool, error) {
	s := State{
		ToolVersion: e.Version,
		OS:          e.OS.PrettyName,
		PHPVersion:  e.PHPVersion,
		Firewall:    o.Firewall,
		AutoUpdates: o.AutoUpdates,
		Email:       o.Email,
		SSHPorts:    slices.Clone(e.SSHPorts),
		// A MariaDB that is there anyway (installed by hand, or by an
		// earlier setup) counts as chosen.
		NoMariaDB: !o.MariaDB && !mariadb.NewManager(e.Runner, e.Files).Installed(),
	}
	// Keep the date of the first setup.
	if old, err := LoadState(e.Files, e.Paths.StateFile); err == nil {
		s.SetupAt = old.SetupAt
		if s.PHPVersion == "" {
			s.PHPVersion = old.PHPVersion
		}
		if s.Email == "" {
			s.Email = old.Email
		}
		s.PortMin, s.PortMax, s.BackupKeep = old.PortMin, old.PortMax, old.BackupKeep
		s.BackupRemote, s.BackupPort, s.BackupNoLocal = old.BackupRemote, old.BackupPort, old.BackupNoLocal
		s.BackupRestic = old.BackupRestic
	}
	if s.SetupAt.IsZero() {
		s.SetupAt = time.Now().UTC().Truncate(time.Second)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return false, err
	}
	return e.Files.WriteFile(e.Paths.StateFile, append(b, '\n'), 0o600)
}
