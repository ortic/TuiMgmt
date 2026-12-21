// Package backup backs up sites: the site's folder (as a tar.gz made by the
// site user, so root never reads through a symlink the user planted) and
// its MariaDB or PostgreSQL database, into Root/<domain>/<time>/. Old backups are pruned
// by count; a systemd timer runs them daily.
package backup

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

const (
	Root        = "/var/backups/tuimgmt/sites"
	DefaultKeep = 7
	ServiceFile = "/etc/systemd/system/tuimgmt-backup.service"
	TimerFile   = "/etc/systemd/system/tuimgmt-backup.timer"
	stampFormat = "20060102-150405"
	FilesName   = "files.tar.gz"
	DBName      = "db.sql.gz"
	PGName      = "pg.sql.gz" // PostgreSQL dump
)

// partial is added to the folder of a backup that isn't complete yet.
const partial = ".partial"

// tarScript: tar's exit code 1 (a file changed while read) is fine, but
// only tar's; runuser also exits 1 when it can't become the user at all.
const tarScript = `umask 077; runuser -u "$1" -- sh -c 'rc=0; tar -C "$1" -czf - --one-file-system -- "$2" || rc=$?; [ "$rc" -le 1 ]' sh "$2" "$3" > "$4" && [ -s "$4" ]`

var reStamp = regexp.MustCompile(`^\d{8}-\d{6}$`)

// Backup is one backup of a site.
type Backup struct {
	Site  string
	Stamp string
	Time  time.Time
	Dir   string
	Files string // path of files.tar.gz, "" if missing
	DB    string // path of db.sql.gz or pg.sql.gz, "" if none
	Size  int64  // bytes of both; -1 unknown
}

// Manager makes, lists and restores backups.
type Manager struct {
	R    sys.Runner
	F    sys.Files
	DB   *mariadb.Manager
	Root string
	Log  func(string)
	Now  func() time.Time
}

// NewManager uses Root.
func NewManager(r sys.Runner, f sys.Files, db *mariadb.Manager) *Manager {
	return &Manager{R: r, F: f, DB: db, Root: Root, Now: time.Now}
}

func (m *Manager) log(f string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(f, a...))
	}
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) error {
	m.log("$ %s", sys.CommandLine(name, args...))
	_, err := m.R.Exec(ctx, name, args...)
	return err
}

func (m *Manager) size(p string) int64 {
	if s, ok := m.F.(interface{ Size(string) int64 }); ok {
		return s.Size(p)
	}
	return -1
}

// List returns the backups of a site, newest first.
func (m *Manager) List(domain string) ([]Backup, error) {
	if strings.ContainsAny(domain, "/\x00") || domain == "" || domain[0] == '.' {
		return nil, errors.New("bad site name")
	}
	dir := path.Join(m.Root, domain)
	names, err := m.F.ReadDir(dir)
	if err != nil {
		if !m.F.Exists(dir) {
			return nil, nil
		}
		return nil, err
	}
	var out []Backup
	for _, n := range names {
		if !reStamp.MatchString(n) {
			continue
		}
		t, _ := time.ParseInLocation(stampFormat, n, time.Local)
		b := Backup{Site: domain, Stamp: n, Time: t, Dir: path.Join(dir, n), Size: 0}
		for _, f := range []struct {
			name string
			dst  *string
		}{{FilesName, &b.Files}, {DBName, &b.DB}, {PGName, &b.DB}} {
			p := path.Join(b.Dir, f.name)
			if m.F.Exists(p) {
				*f.dst = p
				if sz := m.size(p); sz >= 0 && b.Size >= 0 {
					b.Size += sz
				} else {
					b.Size = -1
				}
			}
		}
		out = append(out, b)
	}
	slices.Reverse(out) // ReadDir is sorted; stamps sort by time
	return out, nil
}

// Get finds one backup.
func (m *Manager) Get(domain, stamp string) (Backup, error) {
	bs, err := m.List(domain)
	if err != nil {
		return Backup{}, err
	}
	for _, b := range bs {
		if b.Stamp == stamp {
			return b, nil
		}
	}
	return Backup{}, fmt.Errorf("no backup %s of %s", stamp, domain)
}

// Run backs up a site (its folder and, if it has one, its database), then
// keeps only the newest keep backups of it.
func (m *Manager) Run(ctx context.Context, s sites.Site, keep int) (Backup, error) {
	if !s.Managed {
		return Backup{}, fmt.Errorf("%s wasn't made by tuimgmt", s.Domain)
	}
	if !s.HasFiles() {
		return Backup{}, fmt.Errorf("%s is a redirect: nothing to back up", s.Domain)
	}
	stamp := m.Now().Format(stampFormat)
	// one backup per second: never write into an existing one
	taken := func() bool {
		p := path.Join(m.Root, s.Domain, stamp)
		return m.F.Exists(p) || m.F.Exists(p+partial)
	}
	for i := 0; taken(); i++ {
		if i == 3 {
			return Backup{}, fmt.Errorf("a backup %s of %s exists already", stamp, s.Domain)
		}
		time.Sleep(time.Second)
		stamp = m.Now().Format(stampFormat)
	}
	b := Backup{Site: s.Domain, Stamp: stamp, Dir: path.Join(m.Root, s.Domain, stamp)}
	// Written into a folder List doesn't show, renamed when complete: a cut
	// off backup never looks like a good one (nor pushes one out).
	tmp := b.Dir + partial
	for _, d := range []string{path.Dir(m.Root), m.Root, path.Dir(b.Dir), tmp} {
		if err := m.exec(ctx, "install", "-d", "-m", "700", "-o", "root", "-g", "root", d); err != nil {
			return b, err
		}
	}
	fail := func(err error) (Backup, error) {
		// no half backups, also when ctx was cancelled (ctrl+c, shutdown)
		return b, errors.Join(err, m.exec(context.WithoutCancel(ctx), "rm", "-rf", "--", tmp))
	}
	// tar runs as the site user and writes to stdout; root's shell puts it
	// into the root-only backup folder.
	b.Files = path.Join(b.Dir, FilesName)
	m.log("$ as %s: tar -czf - %s > %s", s.User, s.Dir(), b.Files)
	if _, err := m.R.Exec(ctx, "sh", "-c", tarScript,
		"backup", s.User, path.Dir(s.Dir()), s.Domain, path.Join(tmp, FilesName)); err != nil {
		return fail(fmt.Errorf("files: %w", err))
	}
	if s.DB != "" && m.DB != nil {
		b.DB = path.Join(b.Dir, DBName)
		dump := m.DB.Fl().Dump
		m.log("$ %s %s | gzip > %s", dump, s.DB, b.DB)
		if _, err := m.R.Exec(ctx, "bash", "-c", `set -o pipefail; umask 077; "$3" --single-transaction --routines --triggers --events -- "$1" | gzip > "$2"`,
			"backup", s.DB, path.Join(tmp, DBName), dump); err != nil {
			return fail(fmt.Errorf("database %s: %w", s.DB, err))
		}
	}
	if s.PG != "" {
		b.DB = path.Join(b.Dir, PGName)
		m.log("$ pg_dump %s | gzip > %s", s.PG, path.Join(tmp, PGName))
		if _, err := m.R.Exec(ctx, "bash", "-c", postgres.DumpScript, "backup", s.PG, path.Join(tmp, PGName)); err != nil {
			return fail(fmt.Errorf("PostgreSQL database %s: %w", s.PG, err))
		}
	}
	if err := m.exec(ctx, "mv", "-T", "--", tmp, b.Dir); err != nil {
		return fail(err)
	}
	m.log("backup of %s written to %s", s.Domain, b.Dir)
	return b, m.Prune(ctx, s.Domain, keep)
}

// Prune removes all but the newest keep backups of a site.
func (m *Manager) Prune(ctx context.Context, domain string, keep int) error {
	if keep < 1 {
		keep = DefaultKeep
	}
	bs, err := m.List(domain)
	if err != nil {
		return err
	}
	// what a crash or power loss left behind
	names, _ := m.F.ReadDir(path.Join(m.Root, domain))
	for _, n := range names {
		st, ok := strings.CutSuffix(n, partial)
		if t, err := time.ParseInLocation(stampFormat, st, time.Local); ok && err == nil && m.Now().Sub(t) > 48*time.Hour {
			if err := m.exec(ctx, "rm", "-rf", "--", path.Join(m.Root, domain, n)); err != nil {
				return err
			}
		}
	}
	for _, b := range bs[min(keep, len(bs)):] {
		if err := m.exec(ctx, "rm", "-rf", "--", b.Dir); err != nil {
			return err
		}
	}
	return nil
}

// RestoreFiles unpacks a backup's folder as the site user, next to the site
// as <domain>.restored-<stamp>; with replace, the current folder becomes
// <domain>.before-restore-<now> and the restored one takes its place.
// The backup may be of another site (a copy to staging, say): then its
// .env is kept as .env.from-<other domain> and s's own .env takes its
// place, so the copy never talks to the other site's database.
// It returns the folder the files went to.
func (m *Manager) RestoreFiles(ctx context.Context, s sites.Site, b Backup, replace bool) (string, error) {
	if b.Files == "" {
		return "", errors.New("this backup has no files")
	}
	if !s.HasFiles() || s.User == "" {
		return "", fmt.Errorf("%s has no folder to restore into", s.Domain)
	}
	from := b.Site
	if from == "" {
		from = s.Domain
	}
	parent := path.Dir(s.Dir())
	dest := path.Join(parent, s.Domain+".restored-"+b.Stamp)
	m.log("$ as %s: tar -xzf %s into %s", s.User, b.Files, dest)
	// root opens the archive and gives it to tar on stdin; tar runs as the
	// user, so it can only write what the user may.
	if _, err := m.R.Exec(ctx, "sh", "-c", `runuser -u "$1" -- sh -c 'set -e; t=$(mktemp -d "$1.XXXXXX"); trap "rm -rf -- \"$t\"" EXIT; tar -xzf - -C "$t" --no-same-owner; [ ! -e "$1" ]; mv -T -- "$t/$2" "$1"' sh "$2" "$4" < "$3"`,
		"restore", s.User, dest, b.Files, from); err != nil {
		return "", err
	}
	if from != s.Domain {
		m.log("$ as %s: mv %s/.env %s/.env.from-%s; cp %s %s/.env", s.User, dest, dest, from, s.EnvFile(), dest)
		if _, err := sys.AsUser(ctx, m.R, s.User, "", `set -e
if [ -e "$1/.env" ] || [ -L "$1/.env" ]; then mv -T -- "$1/.env" "$1/.env.from-$2"; fi
if [ -f "$3/.env" ]; then cp -- "$3/.env" "$1/.env"; chmod 600 -- "$1/.env"; fi`, dest, from, s.Dir()); err != nil {
			return "", fmt.Errorf("keeping %s's .env: %w (the files are in %s)", s.Domain, err, dest)
		}
	}
	if !replace {
		return dest, nil
	}
	old := path.Join(parent, s.Domain+".before-restore-"+m.Now().Format(stampFormat))
	m.log("$ as %s: mv %s %s; mv %s %s", s.User, s.Dir(), old, dest, s.Dir())
	if _, err := sys.AsUser(ctx, m.R, s.User, "", `set -e; mv -T -- "$1" "$2"; mv -T -- "$3" "$1"`, s.Dir(), old, dest); err != nil {
		return "", err
	}
	m.log("the previous files are in %s; delete that folder when all is well", old)
	return s.Dir(), nil
}

// RestoreDB loads a backup's dump into the site's database (its tables are
// replaced by those of the backup). The backup may be of another site of
// the same database kind; a MariaDB/MySQL dump then gets s's user as the
// definer of its views, triggers and routines.
func (m *Manager) RestoreDB(ctx context.Context, s sites.Site, b Backup) error {
	other := b.Site != "" && b.Site != s.Domain
	switch {
	case b.DB == "":
		return errors.New("this backup has no database")
	case strings.HasSuffix(b.DB, "/"+PGName):
		if s.PG == "" {
			return fmt.Errorf("the backup has a PostgreSQL database, %s has none", s.Domain)
		}
		pg := postgres.NewManager(m.R, m.F)
		pg.Log = m.Log
		return pg.Restore(ctx, s.PG, b.DB)
	case s.DB == "":
		return fmt.Errorf("the backup has a MariaDB/MySQL database, %s has none", s.Domain)
	case m.DB == nil:
		return errors.New("neither MariaDB nor MySQL is installed (Settings M, tuimgmt settings mariadb|mysql on)")
	case other:
		return m.DB.ImportOwned(ctx, s.DB, b.DB)
	}
	return m.DB.Import(ctx, s.DB, b.DB)
}

func unit(exe string, keep int) string {
	return `# Managed by tuimgmt
[Unit]
Description=tuimgmt: back up all sites
After=mariadb.service mysql.service

[Service]
Type=oneshot
Nice=10
IOSchedulingClass=idle
ExecStart=` + exe + ` backup run --all --keep ` + strconv.Itoa(keep) + `
`
}

const timer = `# Managed by tuimgmt
[Unit]
Description=tuimgmt: back up all sites daily

[Timer]
OnCalendar=*-*-* 03:30
RandomizedDelaySec=30min
Persistent=true

[Install]
WantedBy=timers.target
`

// Schedule turns the daily backup on (keeping keep backups per site) or off.
func (m *Manager) Schedule(ctx context.Context, on bool, exe string, keep int) error {
	if !on {
		if m.F.Exists(TimerFile) {
			if err := m.exec(ctx, "systemctl", "disable", "--now", "--quiet", "tuimgmt-backup.timer"); err != nil {
				return err
			}
		}
		for _, f := range []string{TimerFile, ServiceFile} {
			if _, err := m.F.Remove(f); err != nil {
				return err
			}
		}
		return m.exec(ctx, "systemctl", "daemon-reload")
	}
	if keep < 1 {
		keep = DefaultKeep
	}
	if _, err := m.F.WriteFile(ServiceFile, []byte(unit(exe, keep)), 0o644); err != nil {
		return err
	}
	if _, err := m.F.WriteFile(TimerFile, []byte(timer), 0o644); err != nil {
		return err
	}
	if err := m.exec(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return m.exec(ctx, "systemctl", "enable", "--now", "--quiet", "tuimgmt-backup.timer")
}

// Scheduled tells whether the daily backup is on.
func (m *Manager) Scheduled() bool { return m.F.Exists(TimerFile) }

// LastRun is how the last scheduled backup went.
type LastRun struct {
	When string // empty: never ran
	OK   bool
}

// Summary is one line about it.
func (r LastRun) Summary() string {
	switch {
	case r.When == "":
		return "no scheduled backup has run yet"
	case r.OK:
		return "last scheduled backup " + r.When + ": ok"
	}
	return "last scheduled backup " + r.When + ": FAILED (journalctl -u tuimgmt-backup)"
}

// Last asks systemd about the last run of tuimgmt-backup.service.
func (m *Manager) Last(ctx context.Context) LastRun {
	res, err := m.R.Query(ctx, "systemctl", "show", "tuimgmt-backup.service", "--property=Result,ExecMainStatus,ExecMainExitTimestamp")
	if err != nil {
		return LastRun{}
	}
	b := sys.ParseSystemctlShow(res.Stdout)
	if len(b) == 0 || b[0]["ExecMainExitTimestamp"] == "" || b[0]["ExecMainExitTimestamp"] == "n/a" {
		return LastRun{}
	}
	p := b[0]
	return LastRun{When: p["ExecMainExitTimestamp"], OK: p["Result"] == "success" && (p["ExecMainStatus"] == "" || p["ExecMainStatus"] == "0")}
}
