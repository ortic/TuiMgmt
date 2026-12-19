package runcloud

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/sys"
)

// ACMEWebroot is the folder RunCloud's vhosts serve /.well-known/acme-challenge
// from; certificates got before the cutover use it, so HTTPS has no gap.
const ACMEWebroot = "/opt/RunCloud/letsencrypt"

// NewDebs and RollbackDebs are WorkDir's package folders; Nginx is where
// nginx is unpacked for tests before the cutover.
const (
	NewDebs      = WorkDir + "/debs-new"
	RollbackDebs = WorkDir + "/debs-rollback"
	NginxRoot    = WorkDir + "/nginx"
	NginxBin     = NginxRoot + "/usr/sbin/nginx"
)

// StageRunner runs tuimgmt's code on a server RunCloud still serves: nginx
// is the unpacked binary (the package can't be installed next to nginx-rc),
// nginx isn't reloaded or started, home folders keep their mode (RunCloud's
// web servers read them as "other") and certbot puts its challenges where
// RunCloud's vhosts serve them.
type StageRunner struct {
	sys.Runner
	Nginx string // NginxBin
	Log   func(string)
}

func (r StageRunner) rewrite(name string, args []string) (string, []string, bool) {
	switch {
	case name == "nginx":
		return r.Nginx, args, true
	case name == "systemctl" && slices.Contains(args, "nginx") && !slices.Contains(args, "is-active"):
		r.say("skipped while RunCloud serves: %s", sys.CommandLine(name, args...))
		return "", nil, false
	case name == "chmod" && len(args) == 2 && args[0] == "750" && regexp.MustCompile(`^/home/[^/]+$`).MatchString(args[1]):
		r.say("skipped while RunCloud serves (its web servers read the home): chmod 750 %s", args[1])
		return "", nil, false
	case name == "certbot" && slices.Contains(args, "--webroot"):
		a := slices.Clone(args)
		for i := 0; i+1 < len(a); i++ {
			if (a[i] == "-w" || a[i] == "--webroot-path") && a[i+1] == certs.ACMERoot {
				a[i+1] = ACMEWebroot
			}
		}
		return name, a, true
	}
	return name, args, true
}

func (r StageRunner) say(format string, a ...any) {
	if r.Log != nil {
		r.Log(fmt.Sprintf(format, a...))
	}
}

func (r StageRunner) Query(ctx context.Context, name string, args ...string) (sys.Result, error) {
	if n, a, ok := r.rewrite(name, args); ok {
		return r.Runner.Query(ctx, n, a...)
	}
	return sys.Result{}, nil
}

func (r StageRunner) Exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	if n, a, ok := r.rewrite(name, args); ok {
		return r.Runner.Exec(ctx, n, a...)
	}
	return sys.Result{}, nil
}

func (r StageRunner) ExecStdin(ctx context.Context, stdin, name string, args ...string) (sys.Result, error) {
	if n, a, ok := r.rewrite(name, args); ok {
		return r.Runner.ExecStdin(ctx, stdin, n, a...)
	}
	return sys.Result{}, nil
}

func (r StageRunner) Stream(ctx context.Context, out func(string), name string, args ...string) (sys.Result, error) {
	if n, a, ok := r.rewrite(name, args); ok {
		return r.Runner.Stream(ctx, out, n, a...)
	}
	return sys.Result{}, nil
}

// rcExtensions maps RunCloud's PHP packages (php82rc-<x>) to sury.org's
// extension packages (php8.3-<y>). What tuimgmt installs anyway, what is
// built in and what changes how PHP runs (swoole) isn't listed.
var rcExtensions = map[string]string{
	"pecl-imagick": "imagick", "pecl-redis": "redis", "pecl-igbinary": "igbinary",
	"pecl-memcached": "memcached", "pecl-memcache": "memcache", "pecl-msgpack": "msgpack",
	"soap": "soap", "sqlite": "sqlite3", "tidy": "tidy", "imap": "imap", "pspell": "pspell",
	"gmp": "gmp", "ldap": "ldap",
}

// PHPExtras are the sury.org packages for PHP version to (e.g. 8.3) that
// stand for the extensions RunCloud's PHP from (8.2) has, among avail.
// rcPkgs are the installed package names (php82rc-…).
func PHPExtras(from, to string, rcPkgs, avail []string) []string {
	prefix := "php" + strings.ReplaceAll(from, ".", "") + "rc-"
	var out []string
	for _, p := range rcPkgs {
		ext, ok := rcExtensions[strings.TrimPrefix(p, prefix)]
		if !ok || !strings.HasPrefix(p, prefix) {
			continue
		}
		if want := "php" + to + "-" + ext; slices.Contains(avail, want) && !slices.Contains(out, want) {
			out = append(out, want)
		}
	}
	return out
}

var (
	pdfAllowed = regexp.MustCompile(`<policy\s+domain="coder"\s+rights="read\|write"\s+pattern="PDF"\s*/>`)
	pdfDenied  = regexp.MustCompile(`(<policy\s+domain="coder"\s+rights=")none("\s+pattern="PDF"\s*/>)`)
)

// KeepPDFPolicy lets ImageMagick read and write PDFs in every installed
// version when RunCloud allowed it in one (Debian's policy forbids it; apps
// that make images of PDFs need it). It returns the files it changed.
func KeepPDFPolicy(f sys.Files) ([]string, error) {
	etc, _ := f.ReadDir("/etc")
	var files []string
	allowed := false
	for _, d := range etc {
		if !strings.HasPrefix(d, "ImageMagick") {
			continue
		}
		p := path.Join("/etc", d, "policy.xml")
		if b, err := f.ReadFile(p); err == nil {
			files = append(files, p)
			allowed = allowed || pdfAllowed.Match(b)
		}
	}
	if !allowed {
		return nil, nil
	}
	var changed []string
	for _, p := range files {
		b, _ := f.ReadFile(p)
		if out := pdfDenied.ReplaceAll(b, []byte("${1}read|write${2}")); string(out) != string(b) {
			if _, err := f.WriteFile(p, out, 0o644); err != nil {
				return changed, err
			}
			changed = append(changed, p)
		}
	}
	return changed, nil
}
