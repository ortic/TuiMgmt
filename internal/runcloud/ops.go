package runcloud

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/fail2ban"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

// Planned is an app with the site it becomes (or why it can't).
type Planned struct {
	App   App
	Site  sites.Site
	Notes []string
	Err   error
}

// Importer runs the import's stages. Sites builds a site manager on a
// runner; Setup runs tuimgmt's setup with a runner and options.
type Importer struct {
	R     sys.Runner
	F     sys.Files
	Log   func(string)
	Plan  []Planned
	Sites func(r sys.Runner) *sites.Manager
	Setup func(ctx context.Context, r sys.Runner, o bootstrap.Options) error
	// Options of the setup (MariaDB, Email, …); PHP and Staged are set here.
	Options bootstrap.Options
}

func (im *Importer) log(format string, a ...any) {
	if im.Log != nil {
		im.Log(fmt.Sprintf(format, a...))
	}
}

func (im *Importer) exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	im.log("$ %s", sys.CommandLine(name, args...))
	res, err := im.R.Exec(ctx, name, args...)
	if err != nil {
		return res, fmt.Errorf("%s: %w %s", name, err, strings.TrimSpace(res.Stderr))
	}
	return res, nil
}

// apt runs apt-get without questions, keeping changed config files.
func (im *Importer) apt(ctx context.Context, args ...string) error {
	a := append([]string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "-y", "-o", "DPkg::Lock::Timeout=300",
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}, args...)
	_, err := im.exec(ctx, "env", a...)
	return err
}

func (im *Importer) ready() []Planned {
	var out []Planned
	for _, p := range im.Plan {
		if p.Err == nil {
			out = append(out, p)
		}
	}
	return out
}

func (im *Importer) options(staged bool) bootstrap.Options {
	o := im.Options
	o.Staged, o.Firewall = staged, true
	o.RedisShared = true // the apps don't have their own Redis users yet
	// the server keeps the database server RunCloud installed: never
	// MariaDB next to a MySQL (or the reverse), whatever the caller chose
	if fl := mariadb.Detect(im.F); fl != nil {
		o.MariaDB, o.MySQL = true, fl == mariadb.MySQL
	}
	for _, p := range im.ready() {
		if v := p.Site.PHPVersion; v != "" && !slices.Contains(o.PHPVersions, v) {
			o.PHP, o.PHPVersions = true, append(o.PHPVersions, v)
		}
	}
	return o
}

// policyRC keeps dpkg from starting nginx (nginx-common has its unit)
// while nginx-rc has the ports.
const policyRC = "/usr/sbin/policy-rc.d"

const policyRCScript = "#!/bin/sh\n# tuimgmt: RunCloud import, staged\n[ \"$1\" = nginx ] && exit 101\nexit 0\n"

// Stage gets the server ready while RunCloud keeps serving: the packages
// for the cutover and for a rollback, tuimgmt's setup without nginx's
// package, PHP with the extensions RunCloud's had, the apps' files, the
// sites and their certificates. Run again, it syncs and adds what's missing.
func (im *Importer) Stage(ctx context.Context) error {
	st := LoadState(im.F)
	if st.Phase == PhaseCutover || st.Phase == PhaseCleaned {
		return fmt.Errorf("the cutover is done already")
	}
	plan := im.ready()
	if len(plan) == 0 {
		return errors.New("no app can be imported (see tuimgmt import runcloud)")
	}

	im.log("== packages for the cutover and a rollback")
	if err := im.download(ctx); err != nil {
		return err
	}

	im.log("== tuimgmt's setup, without nginx's package")
	sr := StageRunner{Runner: im.R, Nginx: NginxBin, Log: im.Log}
	if old, err := im.F.ReadFile(policyRC); err == nil && !strings.Contains(string(old), "tuimgmt") {
		return fmt.Errorf("%s exists; remove it or run the setup by hand", policyRC)
	}
	if _, err := im.F.WriteFile(policyRC, []byte(policyRCScript), 0o755); err != nil {
		return err
	}
	err := im.Setup(ctx, sr, im.options(true))
	if _, rerr := im.F.Remove(policyRC); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if err := im.phpExtras(ctx, plan); err != nil {
		return err
	}

	im.log("== apps")
	c := &Copier{R: im.R, F: im.F, Log: im.Log}
	sm := im.Sites(sr)
	var errs []error
	for _, p := range plan {
		s := p.Site
		im.log("-- %s → %s", p.App.Name, s.Dir())
		if err := c.Copy(ctx, p.App, s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.App.Name, err))
			continue
		}
		st = LoadState(im.F) // Copy wrote it
		st.Users = addOnce(st.Users, s.User)
		if _, u, _ := p.App.Database(); u != "" && c.LocalUserMade {
			st.DBUsers = addOnce(st.DBUsers, u)
		}
		c.LocalUserMade = false
		if _, ok := sm.Get(s.Domain); ok {
			im.log("site %s exists", s.Domain)
		} else {
			if db, u, _ := p.App.Database(); db != "" && db == u {
				s.DB = db // so backups take it, and deleting the site asks about it
			}
			https := s.HTTPS
			s.HTTPS = false
			err := sm.Create(ctx, s, sites.CreateOptions{HTTPS: https})
			if _, ok := sm.Get(s.Domain); !ok {
				errs = append(errs, fmt.Errorf("%s: %w", s.Domain, err))
				continue
			}
			if err != nil {
				im.log("warning: %s: %v; tuimgmt site https %s gets what is missing (before the cutover, or it serves HTTP only)", s.Domain, err, s.Domain)
			}
		}
		st.Sites = addOnce(st.Sites, s.Domain)
		if err := st.Save(im.F); err != nil {
			return err
		}
	}
	st = LoadState(im.F)
	if len(st.Sites) > 0 {
		st.Phase = PhaseStaged
		if err := st.Save(im.F); err != nil {
			return err
		}
	}
	return errors.Join(errs...)
}

// download puts the packages the cutover installs into NewDebs, the
// RunCloud packages it removes into RollbackDebs, and unpacks nginx.
func (im *Importer) download(ctx context.Context) error {
	if _, err := im.exec(ctx, "install", "-d", "-m", "755", NewDebs+"/partial", RollbackDebs); err != nil {
		return err
	}
	if err := im.apt(ctx, "update"); err != nil {
		return err
	}
	cache := "Dir::Cache::archives=" + NewDebs
	if err := im.apt(ctx, append([]string{"install", "--download-only", "-o", cache}, bootstrap.StagedPackages...)...); err != nil {
		return err
	}
	// What installing them removes (nginx-rc conflicts with nginx, and
	// runcloud-agent needs nginx-rc) is downloaded for a rollback.
	sim, err := im.R.Query(ctx, "apt-get", append([]string{"install", "-s", "-o", cache}, bootstrap.StagedPackages...)...)
	if err != nil {
		return fmt.Errorf("apt-get install -s: %w", err)
	}
	var removed []string
	for _, l := range strings.Split(sim.Stdout, "\n") {
		if f := strings.Fields(l); len(f) >= 3 && f[0] == "Remv" {
			removed = append(removed, f[1]+"="+strings.Trim(f[2], "[]"))
		}
	}
	if len(removed) > 0 {
		im.log("the cutover removes %s; downloading them for a rollback", strings.Join(removed, " "))
		if _, err := im.exec(ctx, "sh", append([]string{"-c", `cd "$1" && shift && exec apt-get download "$@"`, "sh", RollbackDebs}, removed...)...); err != nil {
			return fmt.Errorf("RunCloud's packages for a rollback: %w", err)
		}
	}
	debs, _ := im.F.ReadDir(NewDebs)
	n := 0
	for _, d := range debs {
		if strings.HasPrefix(d, "nginx") && strings.HasSuffix(d, ".deb") && !strings.HasPrefix(d, "nginx-common_") {
			if _, err := im.exec(ctx, "dpkg-deb", "-x", path.Join(NewDebs, d), NginxRoot); err != nil {
				return err
			}
			n++
		}
	}
	if n == 0 || !im.F.Exists(NginxBin) {
		return fmt.Errorf("no nginx binary in the packages in %s", NewDebs)
	}
	return nil
}

// phpExtras installs the sury.org packages of the extensions RunCloud's
// PHP had, and keeps ImageMagick's PDF policy.
func (im *Importer) phpExtras(ctx context.Context, plan []Planned) error {
	var pkgs []string
	for _, p := range plan {
		from, to := p.App.PHPVersion, p.Site.PHPVersion
		if from == "" || to == "" {
			continue
		}
		rc, _ := im.R.Query(ctx, "dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n", "php"+strings.ReplaceAll(from, ".", "")+"rc-*")
		var installed []string
		for _, l := range strings.Split(rc.Stdout, "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[1] == "installed" {
				installed = append(installed, f[0])
			}
		}
		avail, _ := im.R.Query(ctx, "apt-cache", "pkgnames", "php"+to+"-")
		for _, x := range PHPExtras(from, to, installed, strings.Fields(avail.Stdout)) {
			pkgs = addOnce(pkgs, x)
		}
	}
	if len(pkgs) > 0 {
		im.log("== PHP extensions RunCloud's PHP had: %s", strings.Join(pkgs, " "))
		if err := im.apt(ctx, append([]string{"install"}, pkgs...)...); err != nil {
			return err
		}
		vs := map[string]bool{}
		for _, p := range plan {
			if v := p.Site.PHPVersion; v != "" && !vs[v] {
				vs[v] = true
				if _, err := im.exec(ctx, "systemctl", "restart", "php"+v+"-fpm"); err != nil {
					return err
				}
			}
		}
	}
	changed, err := KeepPDFPolicy(im.F)
	for _, f := range changed {
		im.log("%s: PDFs allowed, as RunCloud had it", f)
	}
	return err
}

// Staging ports of Check.
const (
	stagingDir   = "/run/tuimgmt-staging"
	stagingHTTP  = "18080"
	stagingHTTPS = "18443"
)

var (
	pidLine     = regexp.MustCompile(`(?m)^\s*pid\s+[^;]*;`)
	listenV6    = regexp.MustCompile(`(?m)^\s*listen\s+\[::\]:\d+[^;]*;\s*\n`)
	listenPlain = regexp.MustCompile(`(?m)^(\s*listen\s+)(?:0\.0\.0\.0:)?(80|443)\b`)
)

// StagingConf rewrites a vhost of tuimgmt to listen on 127.0.0.1's staging
// ports instead of 80 and 443 (IPv6 left out).
func StagingConf(conf string) string {
	conf = listenV6.ReplaceAllString(conf, "")
	return listenPlain.ReplaceAllStringFunc(conf, func(m string) string {
		p := listenPlain.FindStringSubmatch(m)
		port := stagingHTTP
		if p[2] == "443" {
			port = stagingHTTPS
		}
		return p[1] + "127.0.0.1:" + port
	})
}

// Check runs tuimgmt's nginx configuration on staging ports next to
// RunCloud's nginx and asks both for every name of the imported sites.
func (im *Importer) Check(ctx context.Context) error {
	st := LoadState(im.F)
	if st.Phase != PhaseStaged {
		return fmt.Errorf("nothing staged (run tuimgmt import runcloud stage)")
	}
	main, err := im.F.ReadFile("/etc/nginx/nginx.conf")
	if err != nil {
		return err
	}
	conf := pidLine.ReplaceAllString(string(main), "pid "+stagingDir+"/nginx.pid;")
	conf = strings.ReplaceAll(conf, "/etc/nginx/sites-enabled/", stagingDir+"/sites/")
	if _, err := im.exec(ctx, "install", "-d", "-m", "700", stagingDir, stagingDir+"/sites"); err != nil {
		return err
	}
	// In /etc/nginx: relative includes (snippets/…) are relative to it.
	const mainConf = "/etc/nginx/tuimgmt-staging.conf"
	if _, err := im.F.WriteFile(mainConf, []byte(conf), 0o644); err != nil {
		return err
	}
	defer func() { _, _ = im.F.Remove(mainConf) }()
	enabled, _ := im.F.ReadDir("/etc/nginx/sites-enabled")
	for _, n := range enabled {
		b, err := im.F.ReadFile("/etc/nginx/sites-enabled/" + n)
		if err != nil {
			return err
		}
		if _, err := im.F.WriteFile(stagingDir+"/sites/"+n, []byte(StagingConf(string(b))), 0o644); err != nil {
			return err
		}
	}
	nginx := []string{"-c", mainConf}
	if _, err := im.exec(ctx, NginxBin, append(nginx, "-t")...); err != nil {
		return err
	}
	if _, err := im.exec(ctx, NginxBin, nginx...); err != nil {
		return err
	}
	defer func() { _, _ = im.R.Exec(context.Background(), NginxBin, append(nginx, "-s", "quit")...) }()

	sm := im.Sites(StageRunner{Runner: im.R, Nginx: NginxBin})
	var bad []string
	for _, d := range st.Sites {
		s, ok := sm.Get(d)
		if !ok {
			bad = append(bad, d+": no such site")
			continue
		}
		for _, n := range s.Names() {
			scheme, live, staged := "http", "80", stagingHTTP
			if s.HasCert(n) {
				scheme, live, staged = "https", "443", stagingHTTPS
			}
			old := im.probe(ctx, scheme, n, live)
			now := im.probe(ctx, scheme, n, staged)
			im.log("%s://%s/  RunCloud: %s  ·  tuimgmt: %s", scheme, n, old, now)
			if !strings.HasPrefix(now, "2") && !strings.HasPrefix(now, "3") && !strings.HasPrefix(now, "4") {
				bad = append(bad, n+": "+now)
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("tuimgmt's configuration doesn't answer as it should: %s", strings.Join(bad, "; "))
	}
	return nil
}

// probe asks 127.0.0.1:port for name's home page: "200 (1234 bytes)".
func (im *Importer) probe(ctx context.Context, scheme, name, port string) string {
	res, err := im.R.Query(ctx, "curl", "-sS", "-k", "-o", "/dev/null", "--max-time", "30",
		"-w", "%{http_code} (%{size_download} bytes)", "--resolve", name+":"+port+":127.0.0.1", scheme+"://"+name+":"+port+"/")
	if err != nil && strings.HasPrefix(res.Stdout, "000") {
		return "no answer: " + strings.TrimSpace(res.Stderr)
	}
	return strings.TrimSpace(res.Stdout)
}

var rcUnit = regexp.MustCompile(`^(runcloud-agent|nginx-rc|apache2-rc|php\d+rc-fpm)\.service$`)

// runcloudUnits are RunCloud's services.
func (im *Importer) runcloudUnits(ctx context.Context) []string {
	res, _ := im.R.Query(ctx, "systemctl", "list-unit-files", "--type=service", "--no-legend", "--no-pager")
	var out []string
	for _, l := range strings.Split(res.Stdout, "\n") {
		if f := strings.Fields(l); len(f) > 0 && rcUnit.MatchString(f[0]) {
			out = append(out, f[0])
		}
	}
	return out
}

func (im *Importer) unitIs(ctx context.Context, verb, unit string) bool {
	res, _ := im.R.Query(ctx, "systemctl", verb, unit)
	s := strings.TrimSpace(res.Stdout)
	return s == "active" || s == "enabled"
}

// asideFiles are RunCloud's settings that clash with tuimgmt's: MariaDB (or
// MySQL) on every address, fail2ban jails for RunCloud's agent with
// iptables. Only those that exist are moved.
var asideFiles = []string{
	path.Join(path.Dir(mariadb.MariaDB.ConfPath), "99-server.cnf"),
	path.Join(path.Dir(mariadb.MySQL.ConfPath), "99-server.cnf"),
	"/etc/fail2ban/jail.local",
}

const asideSuffix = ".runcloud-import"

// Cutover switches from RunCloud to tuimgmt: RunCloud's services stop, the
// files are synced a last time, nginx and ufw are installed (apt removes
// nginx-rc and runcloud-agent), the setup runs, firewalld goes. If
// something fails after RunCloud stopped, it is rolled back.
func (im *Importer) Cutover(ctx context.Context) (err error) {
	st := LoadState(im.F)
	if st.Phase != PhaseStaged {
		return fmt.Errorf("nothing staged (run tuimgmt import runcloud stage first)")
	}
	if !im.F.Exists(NginxBin) {
		return fmt.Errorf("%s is missing; run tuimgmt import runcloud stage again", NginxBin)
	}
	units := im.runcloudUnits(ctx)
	st.Enabled, st.Active = nil, nil
	for _, u := range units {
		if im.unitIs(ctx, "is-enabled", u) {
			st.Enabled = append(st.Enabled, u)
		}
		if im.unitIs(ctx, "is-active", u) {
			st.Active = append(st.Active, u)
		}
	}
	st.Firewalld = im.unitIs(ctx, "is-active", "firewalld.service")
	for _, u := range st.Users {
		res, err := im.R.Query(ctx, "stat", "-c", "%a", "/home/"+u)
		if err != nil {
			return fmt.Errorf("home of %s: %w", u, err)
		}
		st.HomeModes[u] = strings.TrimSpace(res.Stdout)
	}
	if err := st.Save(im.F); err != nil {
		return err
	}

	defer func() {
		if err != nil {
			im.log("== the cutover failed (%v); rolling back", err)
			if rerr := im.Rollback(context.WithoutCancel(ctx)); rerr != nil {
				err = errors.Join(err, fmt.Errorf("rollback: %w", rerr))
			} else {
				err = fmt.Errorf("%w (rolled back: RunCloud serves again)", err)
			}
		}
	}()

	im.log("== RunCloud stops")
	if len(units) > 0 {
		if _, err := im.exec(ctx, "systemctl", append([]string{"disable", "--now"}, units...)...); err != nil {
			return err
		}
	}
	im.log("== last sync of the files")
	c := &Copier{R: im.R, F: im.F, Log: im.Log}
	for _, p := range im.ready() {
		if _, ok := st.Copied[p.Site.Dir()]; ok {
			if err := c.CopyFiles(ctx, p.App, p.Site); err != nil {
				return err
			}
		}
	}
	for _, f := range asideFiles {
		if im.F.Exists(f) {
			if _, err := im.exec(ctx, "mv", "-f", "--", f, f+asideSuffix); err != nil {
				return err
			}
			st.SetAside = addOnce(st.SetAside, f)
		}
	}
	if err := st.Save(im.F); err != nil {
		return err
	}

	im.log("== nginx and ufw")
	_, _ = im.R.Exec(ctx, "systemctl", "unmask", "ufw.service") // RunCloud masks it
	if err := im.apt(ctx, append([]string{"install", "-o", "Dir::Cache::archives=" + NewDebs}, bootstrap.StagedPackages...)...); err != nil {
		return err
	}
	for _, u := range st.Users {
		if _, err := im.exec(ctx, "chmod", "750", "/home/"+u); err != nil {
			return err
		}
	}
	im.log("== tuimgmt's setup")
	if err := im.Setup(ctx, im.R, im.options(false)); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	if st.Firewalld {
		if _, err := im.exec(ctx, "systemctl", "disable", "--now", "firewalld.service"); err != nil {
			return err
		}
		// Stopping firewalld takes fail2ban along (PartOf=firewalld.service
		// on Ubuntu) and ufw's rules: start both again.
		for _, u := range []string{"ufw", "fail2ban"} {
			if _, err := im.exec(ctx, "systemctl", "restart", u); err != nil {
				return err
			}
		}
	}
	if res, err := im.R.Query(ctx, "ufw", "status"); err != nil || !strings.Contains(res.Stdout, "Status: active") {
		return fmt.Errorf("ufw isn't active after the setup: %s", strings.TrimSpace(res.Stdout))
	}
	if !im.unitIs(ctx, "is-active", "fail2ban.service") {
		return fmt.Errorf("fail2ban isn't running after the setup")
	}
	var bad []string
	sm := im.Sites(im.R)
	for _, d := range st.Sites {
		s, ok := sm.Get(d)
		if !ok {
			continue
		}
		for _, n := range s.Names() {
			scheme, port := "http", "80"
			if s.HasCert(n) {
				scheme, port = "https", "443"
			}
			r := im.probe(ctx, scheme, n, port)
			im.log("%s://%s/  %s", scheme, n, r)
			if !strings.HasPrefix(r, "2") && !strings.HasPrefix(r, "3") && !strings.HasPrefix(r, "4") {
				bad = append(bad, n+": "+r)
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("sites don't answer: %s", strings.Join(bad, "; "))
	}
	if redis.NewManager(im.R, im.F).Shared() {
		im.log("Redis still lets every app in without an account, as before. Give the apps their own (tuimgmt site attach <domain> redis), then: tuimgmt settings redis shared off")
	}
	st.Phase = PhaseCutover
	return st.Save(im.F)
}

// Rollback brings RunCloud back after a cutover: the files written since go
// back into the apps' folders, RunCloud's packages are installed again,
// its settings and services come back, firewalld replaces ufw.
func (im *Importer) Rollback(ctx context.Context) error {
	st := LoadState(im.F)
	if st.Phase != PhaseCutover && len(st.Enabled) == 0 {
		return fmt.Errorf("there is no cutover to undo")
	}
	if st.Phase == PhaseCutover {
		im.log("== files written since the cutover go back to RunCloud's folders")
		for dir, root := range st.Copied {
			src := dir
			if p := im.planFor(dir); p != nil && p.App.PublicPath == "" {
				src = p.Site.Public()
			}
			user := strings.Split(strings.TrimPrefix(dir, "/home/"), "/")[0]
			im.log("$ as %s: sync %s/ → %s/", user, src, root)
			if res, err := sys.AsUser(ctx, im.R, user, "", `rsync -aH --delete --link-dest="$1/" -- "$1/" "$2/"`, src, root); err != nil {
				return fmt.Errorf("sync back %s: %w %s", src, err, strings.TrimSpace(res.Stderr))
			}
		}
	}
	im.log("== tuimgmt's nginx and ufw stop")
	_, _ = im.R.Exec(ctx, "systemctl", "disable", "--now", "nginx.service")
	if r, err := im.R.Query(ctx, "sh", "-c", "command -v ufw"); err == nil && r.Stdout != "" {
		_, _ = im.R.Exec(ctx, "ufw", "--force", "disable")
	}
	im.log("== RunCloud's packages")
	debs, _ := im.F.ReadDir(RollbackDebs)
	var files []string
	for _, d := range debs {
		if strings.HasSuffix(d, ".deb") {
			files = append(files, path.Join(RollbackDebs, d))
		}
	}
	if len(files) > 0 {
		if err := im.apt(ctx, append([]string{"install"}, files...)...); err != nil {
			return err
		}
	}
	im.log("== RunCloud's settings")
	for _, f := range []string{mariadb.MariaDB.ConfPath, mariadb.MySQL.ConfPath, fail2ban.ConfPath} {
		if im.F.Exists(f) {
			if _, err := im.exec(ctx, "mv", "-f", "--", f, f+".tuimgmt-off"); err != nil {
				return err
			}
		}
	}
	for _, f := range st.SetAside {
		if im.F.Exists(f + asideSuffix) {
			if _, err := im.exec(ctx, "mv", "-f", "--", f+asideSuffix, f); err != nil {
				return err
			}
		}
	}
	st.SetAside = nil
	for u, mode := range st.HomeModes {
		if regexp.MustCompile(`^[0-7]{3,4}$`).MatchString(mode) {
			if _, err := im.exec(ctx, "chmod", mode, "/home/"+u); err != nil {
				return err
			}
		}
	}
	st.HomeModes = nil
	if err := st.Save(im.F); err != nil {
		return err
	}
	var errs []error
	for _, u := range []string{dbFlavor(im.F).Service, "fail2ban"} {
		if im.unitIs(ctx, "is-enabled", u) {
			if _, err := im.exec(ctx, "systemctl", "restart", u); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if st.Firewalld {
		if _, err := im.exec(ctx, "systemctl", "enable", "--now", "firewalld.service"); err != nil {
			errs = append(errs, err)
		}
	}
	im.log("== RunCloud's services")
	if len(st.Enabled) > 0 {
		if _, err := im.exec(ctx, "systemctl", append([]string{"enable"}, st.Enabled...)...); err != nil {
			errs = append(errs, err)
		}
	}
	if len(st.Active) > 0 {
		if _, err := im.exec(ctx, "systemctl", append([]string{"start"}, st.Active...)...); err != nil {
			errs = append(errs, err)
		}
	}
	st.Phase, st.Enabled, st.Active = PhaseStaged, nil, nil
	return errors.Join(append(errs, st.Save(im.F))...)
}

func (im *Importer) planFor(dir string) *Planned {
	for i, p := range im.Plan {
		if p.Err == nil && p.Site.Dir() == dir {
			return &im.Plan[i]
		}
	}
	return nil
}

var rcPackage = regexp.MustCompile(`^(runcloud-.+|nginx-rc|apache2-rc|php\d+rc(-.+)?|goaccess-rc|mydumper-rc|restic-rc|firewalld)$`)

// BackupDir keeps what the clean-up takes away but someone may want.
const BackupDir = "/var/backups/tuimgmt/runcloud"

// Cleanup removes RunCloud after a cutover: its packages, apt sources and
// folders, the apps' old folders, logs and ACLs, the users' group, the
// database accounts for other hosts. Logs and /opt/RunCloud go to BackupDir.
func (im *Importer) Cleanup(ctx context.Context) error {
	st := LoadState(im.F)
	if st.Phase != PhaseCutover {
		return fmt.Errorf("clean-up comes after the cutover (phase now: %q)", st.Phase)
	}
	res, _ := im.R.Query(ctx, "dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n")
	var pkgs []string
	for _, l := range strings.Split(res.Stdout, "\n") {
		if f := strings.Fields(l); len(f) == 2 && (f[1] == "installed" || f[1] == "config-files") && rcPackage.MatchString(f[0]) {
			pkgs = append(pkgs, f[0])
		}
	}
	if len(pkgs) > 0 {
		im.log("== purge %s", strings.Join(pkgs, " "))
		if err := im.apt(ctx, append([]string{"purge"}, pkgs...)...); err != nil {
			return err
		}
	}
	if _, err := im.exec(ctx, "install", "-d", "-m", "700", BackupDir); err != nil {
		return err
	}
	srcs, _ := im.F.ReadDir("/etc/apt/sources.list.d")
	for _, n := range srcs {
		if strings.HasPrefix(n, "runcloud") {
			if _, err := im.F.Remove("/etc/apt/sources.list.d/" + n); err != nil {
				return err
			}
		}
	}
	for _, f := range st.SetAside {
		if _, err := im.F.Remove(f + asideSuffix); err != nil {
			return err
		}
	}
	st.SetAside = nil
	moveAway := func(from, name string) error {
		if !im.F.Exists(from) {
			return nil
		}
		_, err := im.exec(ctx, "mv", "-T", "--", from, BackupDir+"/"+name)
		return err
	}
	if err := moveAway("/opt/RunCloud", "opt-RunCloud"); err != nil {
		return err
	}
	// RunCloud's login banner and its PATH addition (Apache's bin folder)
	// belong to no package, so the purge leaves them.
	if err := moveAway("/etc/profile.d/runcloudpath.sh", "runcloudpath.sh"); err != nil {
		return err
	}
	if b, _ := im.F.ReadFile("/etc/motd"); strings.Contains(string(b), "RunCloud") {
		if err := moveAway("/etc/motd", "motd"); err != nil {
			return err
		}
	}
	var errs []error
	for _, root := range st.Copied {
		m := homeRoot.FindStringSubmatch(root)
		if m == nil {
			continue
		}
		user := m[1]
		// webapps/ is root's: the user empties the app's folder, root
		// removes the empty folders (rmdir doesn't follow a symlink).
		im.log("$ as %s: empty %s", user, root)
		if res, err := sys.AsUser(ctx, im.R, user, "", `[ -L "$1" ] || [ ! -d "$1" ] || find "$1" -mindepth 1 -delete`, root); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w %s", root, err, strings.TrimSpace(res.Stderr)))
			continue
		}
		if _, err := im.exec(ctx, "rmdir", "--", root); err != nil {
			errs = append(errs, err)
		}
		_, _ = im.R.Exec(ctx, "rmdir", "--", "/home/"+user+"/webapps") // once the last app is gone
	}
	for _, u := range st.Users {
		if err := validate.User(u); err != nil {
			continue
		}
		if err := moveAway("/home/"+u+"/logs", u+"-logs"); err != nil {
			errs = append(errs, err)
		}
		im.log("$ as %s: setfacl -R -b ~ (RunCloud's ACLs)", u)
		if res, err := sys.AsUser(ctx, im.R, u, "", `command -v setfacl >/dev/null || exit 0; setfacl -R -b -P -- "$HOME"`); err != nil {
			errs = append(errs, fmt.Errorf("ACLs of %s: %w %s", u, err, strings.TrimSpace(res.Stderr)))
		}
		_, _ = im.R.Exec(ctx, "gpasswd", "-d", u, "users-rc")
	}
	cl := dbFlavor(im.F).Client
	for _, u := range st.DBUsers {
		if !sqlName.MatchString(u) {
			continue
		}
		im.log("$ %s: DROP USER %s@'%%'", cl, u)
		if _, err := im.R.ExecStdin(ctx, "DROP USER IF EXISTS '"+u+"'@'%';\n", cl, "--batch"); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := im.R.Query(ctx, "getent", "passwd", "runcloud"); err == nil {
		if _, err := im.exec(ctx, "userdel", "runcloud"); err != nil {
			errs = append(errs, err)
		} else if err := moveAway("/home/runcloud", "home-runcloud"); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := im.R.Query(ctx, "getent", "group", "users-rc"); err == nil {
		if _, err := im.exec(ctx, "groupdel", "users-rc"); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := im.exec(ctx, "rm", "-rf", "--", WorkDir); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	st.Phase, st.DBUsers = PhaseCleaned, nil
	return st.Save(im.F)
}
