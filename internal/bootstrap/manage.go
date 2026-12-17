package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
)

// What can be changed after the setup (Settings): PHP versions, the email
// for Let's Encrypt, the app port range, automatic updates, upgrades.

// Default app port range.
const (
	DefaultPortMin = 8000
	DefaultPortMax = 8999
)

// Ports is the app port range of the state (the default when unset).
func (s State) Ports() (int, int) {
	if s.PortMin == 0 || s.PortMax == 0 {
		return DefaultPortMin, DefaultPortMax
	}
	return s.PortMin, s.PortMax
}

// SaveState writes state.json (mode 600).
func SaveState(f sys.Files, path string, s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	_, err = f.WriteFile(path, append(b, '\n'), 0o600)
	return err
}

// UpdateState loads state.json, applies fn and saves it.
func UpdateState(f sys.Files, path string, fn func(*State) error) error {
	s, err := LoadState(f, path)
	if err != nil {
		return fmt.Errorf("state: %w (was the setup run?)", err)
	}
	if err := fn(&s); err != nil {
		return err
	}
	return SaveState(f, path, s)
}

var phpVersionRe = regexp.MustCompile(`^\d+\.\d+$`)

// ValidPHPVersion checks the form of a version (8.6).
func ValidPHPVersion(v string) error {
	if !phpVersionRe.MatchString(v) {
		return fmt.Errorf("PHP version %q: like 8.6", v)
	}
	return nil
}

// ComparePHP orders versions numerically (8.10 > 8.9).
func ComparePHP(a, b string) int {
	pa, pb := strings.SplitN(a, ".", 2), strings.SplitN(b, ".", 2)
	for i := range 2 {
		x, _ := strconv.Atoi(pa[min(i, len(pa)-1)])
		y, _ := strconv.Atoi(pb[min(i, len(pb)-1)])
		if x != y {
			return x - y
		}
	}
	return 0
}

// AvailablePHP lists the phpX.Y-fpm versions the repositories have,
// newest first (needs the sury repo for more than Debian's own).
// Versions before MinPHP are left out.
func AvailablePHP(ctx context.Context, r sys.Runner) []string {
	res, err := r.Query(ctx, "apt-cache", "search", "--names-only", `^php[0-9]+\.[0-9]+-fpm$`)
	if err != nil {
		return nil
	}
	return supportedPHP(parsePHPList(res.Stdout))
}

// parsePHPList takes the versions out of `apt-cache search`, newest first.
func parsePHPList(aptCacheOut string) []string {
	var out []string
	for line := range strings.SplitSeq(aptCacheOut, "\n") {
		if m := phpFPMPkg.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			if v := m[1] + "." + m[2]; !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return ComparePHP(b, a) })
	return out
}

// InstallPHP adds the sury repository and installs a PHP version (empty:
// the latest) with the usual extensions, starts its FPM and records it.
func InstallPHP(ctx context.Context, e *Env, version string) (string, error) {
	if version != "" {
		if err := ValidPHPVersion(version); err != nil {
			return "", err
		}
	}
	e.WantPHP = version
	vs, err := installPHP(ctx, e, Options{})
	if len(vs) == 0 {
		return "", err
	}
	return vs[0], err
}

// InstallAllPHP installs every version from MinPHP on that the repository
// has (those installed already stay as they are).
func InstallAllPHP(ctx context.Context, e *Env) ([]string, error) {
	e.WantPHP = ""
	return installPHP(ctx, e, Options{PHPAll: true})
}

func installPHP(ctx context.Context, e *Env, o Options) ([]string, error) {
	if _, err := stepPHPRepo(ctx, e, o); err != nil {
		return nil, fmt.Errorf("PHP repository: %w", err)
	}
	if _, err := stepPHP(ctx, e, o); err != nil {
		return nil, err
	}
	vs := e.PHPVersions
	units := make([]string, len(vs))
	for i, v := range vs {
		units[i] = "php" + v + "-fpm"
	}
	if _, err := e.exec(ctx, "systemctl", append([]string{"enable", "--now"}, units...)...); err != nil {
		return vs, err
	}
	if e.DryRun {
		return vs, nil
	}
	return vs, UpdateState(e.Files, e.Paths.StateFile, func(s *State) error {
		if s.PHPVersion == "" || ComparePHP(vs[0], s.PHPVersion) > 0 {
			s.PHPVersion = vs[0]
		}
		return nil
	})
}

// RemovePHP purges the packages of a PHP version. The caller makes sure
// no site uses it. remaining are the versions still installed.
func RemovePHP(ctx context.Context, e *Env, version string, remaining []string) error {
	if err := ValidPHPVersion(version); err != nil {
		return err
	}
	users, err := tasks.NewManager(e.Runner, e.Files).PHPUsers(ctx, version)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return fmt.Errorf("PHP %s is used by the scheduled task %s: change it first (tuimgmt task add)", version, strings.Join(users, ", "))
	}
	ps, err := supervisor.NewManager(e.Runner, e.Files, e.DryRun).List()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, p := range ps {
		if strings.HasPrefix(p.Command, "/usr/bin/php"+version+" ") {
			return fmt.Errorf("PHP %s is used by the program %s: change it first (tuimgmt app edit)", version, p.Name)
		}
	}
	res, _ := e.Runner.Query(ctx, "dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n", "php"+version+"-*")
	var pkgs []string
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "installed" {
			pkgs = append(pkgs, f[0])
		}
	}
	if len(pkgs) == 0 {
		return fmt.Errorf("PHP %s isn't installed", version)
	}
	if err := e.stream(ctx, "apt-get", append(append([]string{"purge"}, aptOpts...), pkgs...)...); err != nil {
		return err
	}
	// The config folder stays when files in it weren't from a package.
	if _, err := e.exec(ctx, "rm", "-rf", "--", "/etc/php/"+version); err != nil {
		return err
	}
	if e.DryRun {
		return nil
	}
	return UpdateState(e.Files, e.Paths.StateFile, func(s *State) error {
		if s.PHPVersion == version {
			s.PHPVersion = ""
			for _, v := range remaining {
				if v != version && (s.PHPVersion == "" || ComparePHP(v, s.PHPVersion) > 0) {
					s.PHPVersion = v
				}
			}
		}
		return nil
	})
}

const autoUpgradesOff = `// Managed by tuimgmt.
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "0";
`

// AutoUpdatesOn tells whether unattended-upgrades runs (reads the apt config).
func AutoUpdatesOn(ctx context.Context, r sys.Runner) bool {
	res, err := r.Query(ctx, "apt-config", "dump", "APT::Periodic::Unattended-Upgrade")
	return err == nil && strings.Contains(res.Stdout, `"1"`)
}

// SetAutoUpdates turns automatic security updates on or off.
func SetAutoUpdates(ctx context.Context, e *Env, on bool) error {
	content := autoUpgradesOff
	if on {
		if _, err := installMissing(ctx, e, []string{"unattended-upgrades"}); err != nil {
			return err
		}
		content = autoUpgradesConf
	}
	e.log("write /etc/apt/apt.conf.d/20auto-upgrades (Unattended-Upgrade %v)", on)
	if _, err := e.Files.WriteFile("/etc/apt/apt.conf.d/20auto-upgrades", []byte(content), 0o644); err != nil {
		return err
	}
	if e.DryRun {
		return nil
	}
	return UpdateState(e.Files, e.Paths.StateFile, func(s *State) error { s.AutoUpdates = on; return nil })
}

// Upgrade installs all pending updates (apt-get update + dist-upgrade),
// keeping changed config files.
func Upgrade(ctx context.Context, e *Env) error {
	if err := e.stream(ctx, "apt-get", "update", "-o", "DPkg::Lock::Timeout=300"); err != nil {
		return err
	}
	return e.stream(ctx, "apt-get", append([]string{"dist-upgrade"}, aptOpts...)...)
}

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// ValidEmail checks an email address roughly; empty is allowed.
func ValidEmail(s string) error {
	if s != "" && !emailRe.MatchString(s) {
		return errors.New("not an email address")
	}
	return nil
}

// SetEmail stores the email for Let's Encrypt and updates the certbot
// account when there is one.
func SetEmail(ctx context.Context, e *Env, email string) error {
	if err := ValidEmail(email); err != nil {
		return err
	}
	if email != "" && e.Files.Exists("/etc/letsencrypt/accounts") {
		args := []string{"update_account", "--non-interactive", "--email", email, "--no-eff-email"}
		if s := os.Getenv("TUIMGMT_ACME_SERVER"); s != "" {
			args = append(args, "--server", s, "--no-verify-ssl")
		}
		if _, err := e.exec(ctx, "certbot", args...); err != nil {
			e.log("certbot didn't take the new address (is there an account for this server?): %v", err)
		}
	}
	if e.DryRun {
		return nil
	}
	return UpdateState(e.Files, e.Paths.StateFile, func(s *State) error { s.Email = email; return nil })
}

// SetPorts changes the range app ports are picked from.
func SetPorts(e *Env, lo, hi int) error {
	if lo < 1024 || hi > 65535 || lo > hi {
		return fmt.Errorf("ports: from 1024 to 65535, the first not above the last")
	}
	if hi-lo < 9 {
		return fmt.Errorf("ports: give a range of at least 10")
	}
	if e.DryRun {
		e.log("would set the app ports to %d–%d", lo, hi)
		return nil
	}
	return UpdateState(e.Files, e.Paths.StateFile, func(s *State) error { s.PortMin, s.PortMax = lo, hi; return nil })
}
