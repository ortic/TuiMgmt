package backup

// restic as a second target: each site (folder and database, see
// resticStreamScript) goes into a restic repository (encrypted,
// deduplicated, incremental) in a local folder, over SFTP, in S3 or on a
// REST server. Versions before 2026-12-17 snapshotted the tar.gz files of
// Root instead (tag resticTag); ResticFiles and ResticFetch still read those. The repository, its password file and S3 keys live
// in ResticEnv (root only), so no secret is ever on a command line; restic
// runs through sh, which loads that file. Without the password nothing can
// be restored: ResticPassword shows it so it can be kept somewhere else.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sites"
)

const (
	ResticEnv  = "/etc/tuimgmt/restic.env"
	ResticPass = "/etc/tuimgmt/restic.pass"
	resticTag  = "tuimgmt"
)

// Restic is a restic repository.
type Restic struct {
	Repo   string // as restic takes it: /path, sftp:user@host:/path, s3:…, rest:…
	Port   int    // sftp: SSH port, 0: 22
	S3ID   string // s3: access key ID
	S3Key  string // s3: secret access key
	remote Remote // sftp: parsed
}

var (
	reS3   = regexp.MustCompile(`^s3:(https?://)?[A-Za-z0-9.-]+(:[0-9]{1,5})?/[A-Za-z0-9._-]+(/[A-Za-z0-9._/-]*)?$`)
	reKey  = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`) // printable, no space
	reSnap = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	rePath = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)
)

// ParseRestic checks a repository and its keys.
func ParseRestic(repo string, port int, s3id, s3key string) (Restic, error) {
	repo = strings.TrimSpace(repo)
	r := Restic{Repo: repo, Port: port}
	bad := errors.New("repository: /path, sftp:user@host:/path, s3:https://host/bucket[/prefix] or rest:https://host/path")
	if strings.ContainsAny(repo, "'\"\\` \t\n$") {
		return r, bad
	}
	switch {
	case strings.HasPrefix(repo, "/"):
		if !rePath.MatchString(repo) || path.Clean(repo) != strings.TrimRight(repo, "/") || strings.HasPrefix(path.Clean(repo)+"/", Root+"/") {
			return r, errors.New("repository: a clean absolute path outside the backups")
		}
	case strings.HasPrefix(repo, "sftp:"):
		rm, err := ParseRemote(strings.TrimPrefix(repo, "sftp:"), port)
		if err != nil {
			return r, err
		}
		r.remote, r.Repo = rm, "sftp:"+rm.String()
	case strings.HasPrefix(repo, "s3:"):
		if !reS3.MatchString(repo) {
			return r, bad
		}
		if !reKey.MatchString(s3id) || !reKey.MatchString(s3key) {
			return r, errors.New("s3 needs the access key ID and the secret key")
		}
		r.S3ID, r.S3Key = s3id, s3key
	case strings.HasPrefix(repo, "rest:"):
		u, err := url.Parse(strings.TrimPrefix(repo, "rest:"))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.HasPrefix(u.Host, "-") {
			return r, bad
		}
	default:
		return r, bad
	}
	if port < 0 || port > 65535 {
		return r, errors.New("port: 1 to 65535")
	}
	return r, nil
}

// Display is the repository without a password a rest: URL may hold.
func (r Restic) Display() string {
	if strings.HasPrefix(r.Repo, "rest:") {
		if u, err := url.Parse(strings.TrimPrefix(r.Repo, "rest:")); err == nil && u.User != nil {
			u.User = url.User(u.User.Username())
			return "rest:" + u.String()
		}
	}
	return r.Repo
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (r Restic) env() string {
	var b strings.Builder
	b.WriteString("# written by tuimgmt; root only\n")
	fmt.Fprintf(&b, "RESTIC_REPOSITORY=%s\nRESTIC_PASSWORD_FILE=%s\nRESTIC_CACHE_DIR=/var/cache/restic\n", shq(r.Repo), ResticPass)
	if r.S3ID != "" {
		fmt.Fprintf(&b, "AWS_ACCESS_KEY_ID=%s\nAWS_SECRET_ACCESS_KEY=%s\n", shq(r.S3ID), shq(r.S3Key))
	}
	if r.remote.Host != "" {
		// restic's sftp backend runs this instead of its own ssh line
		cmd := r.remote.ssh() + " " + r.remote.User + "@" + r.remote.Host + " -s sftp"
		fmt.Fprintf(&b, "TUIMGMT_SFTP=%s\n", shq(cmd))
	}
	return b.String()
}

// resticScript loads ResticEnv and runs restic with the arguments after it.
const resticScript = `set -a; . ` + ResticEnv + `; set +a; if [ -n "$TUIMGMT_SFTP" ]; then exec restic -o sftp.command="$TUIMGMT_SFTP" "$@"; fi; exec restic "$@"`

// restic runs restic with the settings of ResticEnv.
func (m *Manager) restic(ctx context.Context, query bool, args ...string) (string, error) {
	m.log("$ restic %s", strings.Join(args, " "))
	full := append([]string{"-c", resticScript, "restic"}, args...)
	if query {
		res, err := m.R.Query(ctx, "sh", full...)
		return res.Stdout, err
	}
	res, err := m.R.Exec(ctx, "sh", full...)
	return res.Stdout, err
}

// ResticOn tells whether a repository is set.
func (m *Manager) ResticOn() bool { return m.F.Exists(ResticEnv) }

// ResticSet installs restic if needed, makes the password (once), writes
// the settings and creates the repository if it isn't there yet.
func (m *Manager) ResticSet(ctx context.Context, r Restic) error {
	if _, err := m.R.Query(ctx, "sh", "-c", "command -v restic"); err != nil {
		if err := m.exec(ctx, "apt-get", "install", "-y", "-q", "restic"); err != nil {
			return fmt.Errorf("installing restic: %w", err)
		}
	}
	if r.remote.Host != "" {
		if err := m.testRemote(ctx, r.remote, false); err != nil {
			return err
		}
	}
	if !m.F.Exists(ResticPass) {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		if _, err := m.F.WriteFile(ResticPass, []byte(base64.RawURLEncoding.EncodeToString(b)+"\n"), 0o600); err != nil {
			return err
		}
	}
	old, oldErr := m.F.ReadFile(ResticEnv)
	if _, err := m.F.WriteFile(ResticEnv, []byte(r.env()), 0o600); err != nil {
		return err
	}
	if _, err := m.restic(ctx, true, "cat", "config"); err == nil {
		return nil
	}
	if _, err := m.restic(ctx, false, "init"); err != nil {
		// leave the former setting as it was
		if oldErr == nil {
			_, _ = m.F.WriteFile(ResticEnv, old, 0o600)
		} else {
			_, _ = m.F.Remove(ResticEnv)
		}
		return fmt.Errorf("can't open or create the repository (a repository made with another password can't be used): %w", err)
	}
	return nil
}

// ResticOff forgets the repository; the password file stays, so the
// repository can still be opened later.
func (m *Manager) ResticOff() error {
	_, err := m.F.Remove(ResticEnv)
	return err
}

// ResticPassword is the repository password.
func (m *Manager) ResticPassword() (string, error) {
	b, err := m.F.ReadFile(ResticPass)
	return strings.TrimSpace(string(b)), err
}

// Sites are snapshotted one stream at a time (restic backup --stdin): the
// folder as an uncompressed tar made by the site user (as for the local
// backups, so root never reads through a symlink the user planted) and the
// database dumps as plain SQL. Uncompressed, restic's content-defined chunks
// stay the same from day to day, so a snapshot only stores what changed.
// The streams of one site in one run share their time; the name a stream is
// stored under is <domain><suffix>.
const resticSiteTag = "tuimgmt-site"

var resticParts = []struct{ kind, suffix, local string }{
	{"files", ".files.tar", FilesName},
	{"mariadb", ".mariadb.sql", DBName},
	{"pg", ".pg.sql", PGName},
}

// resticBash is resticScript's start for bash scripts: restic's options are
// in "${o[@]}".
const resticBash = `set -a; . ` + ResticEnv + `; set +a; o=(); if [ -n "$TUIMGMT_SFTP" ]; then o=(-o sftp.command="$TUIMGMT_SFTP"); fi
`

// resticStreamScript: $1 kind, $2..$4 its arguments, $5 the name in the
// snapshot, $6 its time. A snapshot whose source failed (restic before 0.17
// can't tell) is forgotten again, so a cut-off stream never looks good.
const resticStreamScript = resticBash + `src() {
  case "$1" in
  files) runuser -u "$2" -- sh -c 'rc=0; tar -C "$1" -cf - --one-file-system -- "$2" || rc=$?; [ "$rc" -le 1 ]' sh "$3" "$4" ;;
  mariadb) "$3" --single-transaction --routines --triggers --events -- "$2" ;;
  pg) runuser -u postgres -- env -C / pg_dump --no-owner --no-privileges --clean --if-exists -- "$2" ;;
  *) return 2 ;;
  esac
}
out=$(src "$1" "$2" "$3" "$4" | restic "${o[@]}" backup --stdin --stdin-filename "$5" --time "$6" --tag ` + resticSiteTag + ` --host tuimgmt --json --quiet; echo "tuimgmt-rc ${PIPESTATUS[0]} ${PIPESTATUS[1]}")
name=$5
id=$(printf '%s\n' "$out" | sed -n 's/.*"snapshot_id":"\([0-9a-f]*\)".*/\1/p' | tail -n 1)
set -- $(printf '%s\n' "$out" | sed -n 's/^tuimgmt-rc //p')
if [ "$1" != 0 ]; then
  if [ -n "$id" ]; then restic "${o[@]}" forget --quiet "$id" >&2; fi
  echo "$name: the source failed (exit $1), no snapshot kept" >&2
  exit 1
fi
[ "$2" = 0 ]
`

// resticDumpScript writes stream $2 of snapshot $1 gzipped to $3.
const resticDumpScript = resticBash + `set -o pipefail; umask 077; restic "${o[@]}" dump "$1" "$2" | gzip > "$3" && [ -s "$3" ]`

// SiteTargets are the sites that can be backed up.
func SiteTargets(ss []sites.Site) []sites.Site {
	var out []sites.Site
	for _, s := range ss {
		if s.Managed && s.HasFiles() {
			out = append(out, s)
		}
	}
	return out
}

// ResticSync snapshots each site (its folder and database, see
// resticStreamScript) and forgets old snapshots: it keeps the last 3 (a run
// by hand doesn't push out the night's), one per day for keep days (at
// least 7), one per week for 8 weeks, one per month for 12 months. A site
// that fails doesn't stop the others.
func (m *Manager) ResticSync(ctx context.Context, ss []sites.Site, keep int) error {
	var errs []error
	for _, s := range ss {
		if err := m.resticSite(ctx, s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.Domain, err))
		}
	}
	// also the snapshots of Root older versions made, so they age out
	_, err := m.restic(ctx, false, "forget", "--tag", resticSiteTag, "--tag", resticTag, "--host", "tuimgmt",
		"--group-by", "host,paths", "--prune", "--quiet", "--keep-last", "3",
		"--keep-daily", strconv.Itoa(max(keep, 7)), "--keep-weekly", "8", "--keep-monthly", "12")
	return errors.Join(append(errs, err)...)
}

func (m *Manager) resticSite(ctx context.Context, s sites.Site) error {
	if !s.Managed || !s.HasFiles() {
		return errors.New("nothing to back up")
	}
	at := m.Now().Format("2006-01-02 15:04:05")
	streams := [][]string{{"files", s.User, path.Dir(s.Dir()), s.Domain}}
	if s.DB != "" {
		dump := mariadb.MariaDB.Dump
		if m.DB != nil {
			dump = m.DB.Fl().Dump // mysqldump on MySQL
		}
		streams = append(streams, []string{"mariadb", s.DB, dump, ""})
	}
	if s.PG != "" {
		streams = append(streams, []string{"pg", s.PG, "", ""})
	}
	for _, st := range streams {
		name := ""
		for _, p := range resticParts {
			if p.kind == st[0] {
				name = s.Domain + p.suffix
			}
		}
		m.log("$ %s %s | restic backup --stdin --stdin-filename %s", st[0], st[1], name)
		if _, err := m.R.Exec(ctx, "bash", append(append([]string{"-c", resticStreamScript, "restic"}, st...), name, at)...); err != nil {
			return fmt.Errorf("%s: %w", st[0], err)
		}
	}
	return nil
}

// Snapshot is a restic snapshot.
type Snapshot struct {
	ID    string    `json:"short_id"`
	Time  time.Time `json:"time"`
	Paths []string  `json:"paths"`
	Tags  []string  `json:"tags"`
}

// Site tells which site and part a snapshot of resticSync holds.
func (s Snapshot) Site() (domain, local string, ok bool) {
	if !slices.Contains(s.Tags, resticSiteTag) || len(s.Paths) != 1 {
		return "", "", false
	}
	name := strings.TrimPrefix(s.Paths[0], "/")
	for _, p := range resticParts {
		if d, ok := strings.CutSuffix(name, p.suffix); ok && d != "" && !strings.ContainsAny(d, "/ ") && d[0] != '.' {
			return d, p.local, true
		}
	}
	return "", "", false
}

// ResticBackup is one run of a site in the repository.
type ResticBackup struct {
	Site  string
	Stamp string
	Time  time.Time
	Parts map[string]string // FilesName, DBName or PGName → snapshot ID
}

// ResticBackups lists the site snapshots (of one site, or all with ""),
// newest first.
func (m *Manager) ResticBackups(ctx context.Context, domain string) ([]ResticBackup, error) {
	out, err := m.restic(ctx, true, "snapshots", "--json", "--tag", resticSiteTag)
	if err != nil {
		return nil, err
	}
	var ss []Snapshot
	if err := json.Unmarshal([]byte(out), &ss); err != nil {
		return nil, fmt.Errorf("restic snapshots: %w", err)
	}
	slices.SortFunc(ss, func(a, b Snapshot) int { return a.Time.Compare(b.Time) })
	idx := map[[2]string]int{}
	var list []ResticBackup
	for _, s := range ss {
		d, local, ok := s.Site()
		if !ok || (domain != "" && d != domain) {
			continue
		}
		t := s.Time.Local()
		k := [2]string{d, t.Format(stampFormat)}
		i, seen := idx[k]
		if !seen {
			i = len(list)
			idx[k] = i
			list = append(list, ResticBackup{Site: d, Stamp: k[1], Time: t, Parts: map[string]string{}})
		}
		list[i].Parts[local] = s.ID // the later one of a second wins
	}
	slices.SortStableFunc(list, func(a, b ResticBackup) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Site, b.Site)
	})
	return list, nil
}

// ResticFetchSite brings a site's snapshots of one run back into Root as a
// usual backup (files.tar.gz, db.sql.gz / pg.sql.gz), to be restored like
// any other. An existing backup of that time is left alone.
func (m *Manager) ResticFetchSite(ctx context.Context, domain, stamp string) (Backup, error) {
	if !reStamp.MatchString(stamp) || domain == "" || strings.ContainsAny(domain, "/ ") || strings.HasPrefix(domain, ".") {
		return Backup{}, errors.New("backup: <domain> <time> as restic list shows them")
	}
	if b, err := m.Get(domain, stamp); err == nil {
		m.log("%s is here already", b.Dir)
		return b, nil
	}
	list, err := m.ResticBackups(ctx, domain)
	if err != nil {
		return Backup{}, err
	}
	var rb *ResticBackup
	for i := range list {
		if list[i].Stamp == stamp {
			rb = &list[i]
		}
	}
	if rb == nil || rb.Parts[FilesName] == "" {
		return Backup{}, fmt.Errorf("the repository has no backup %s of %s", stamp, domain)
	}
	dir := path.Join(m.Root, domain, stamp)
	tmp := dir + partial
	for _, d := range []string{path.Dir(m.Root), m.Root, path.Dir(dir)} {
		if err := m.exec(ctx, "install", "-d", "-m", "700", "-o", "root", "-g", "root", d); err != nil {
			return Backup{}, err
		}
	}
	if err := m.exec(ctx, "rm", "-rf", "--", tmp); err != nil {
		return Backup{}, err
	}
	if err := m.exec(ctx, "install", "-d", "-m", "700", "-o", "root", "-g", "root", tmp); err != nil {
		return Backup{}, err
	}
	fail := func(err error) (Backup, error) {
		return Backup{}, errors.Join(err, m.exec(context.WithoutCancel(ctx), "rm", "-rf", "--", tmp))
	}
	for _, p := range resticParts {
		id := rb.Parts[p.local]
		if id == "" {
			continue
		}
		if !reSnap.MatchString(id) {
			return fail(fmt.Errorf("odd snapshot ID %q", id))
		}
		m.log("$ restic dump %s /%s%s | gzip > %s", id, domain, p.suffix, path.Join(dir, p.local))
		if _, err := m.R.Exec(ctx, "bash", "-c", resticDumpScript, "restic", id, "/"+domain+p.suffix, path.Join(tmp, p.local)); err != nil {
			return fail(fmt.Errorf("%s: %w", p.kind, err))
		}
	}
	if err := m.exec(ctx, "mv", "-T", "--", tmp, dir); err != nil {
		return fail(err)
	}
	return m.Get(domain, stamp)
}

// ResticSnapshots lists the snapshots, newest first.
func (m *Manager) ResticSnapshots(ctx context.Context) ([]Snapshot, error) {
	out, err := m.restic(ctx, true, "snapshots", "--json", "--tag", resticSiteTag, "--tag", resticTag)
	if err != nil {
		return nil, err
	}
	var ss []Snapshot
	if err := json.Unmarshal([]byte(out), &ss); err != nil {
		return nil, fmt.Errorf("restic snapshots: %w", err)
	}
	slices.SortFunc(ss, func(a, b Snapshot) int { return b.Time.Compare(a.Time) })
	return ss, nil
}

// ResticFiles lists the backups (<domain>/<time>) a snapshot of Root (made
// by versions before 2026-12-17) holds.
func (m *Manager) ResticFiles(ctx context.Context, snap string) ([]string, error) {
	if !reSnap.MatchString(snap) && snap != "latest" {
		return nil, errors.New("snapshot: its ID (restic snapshots) or latest")
	}
	out, err := m.restic(ctx, true, "ls", "--json", snap) // a path filter only lists one level
	if err != nil {
		return nil, err
	}
	var list []string
	for _, line := range strings.Split(out, "\n") {
		var n struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &n) != nil || n.Type != "dir" {
			continue
		}
		rel := strings.TrimPrefix(n.Path, m.Root+"/")
		if d, st, ok := strings.Cut(rel, "/"); ok && reStamp.MatchString(st) && !strings.Contains(st, "/") && d != "" {
			list = append(list, rel)
		}
	}
	slices.Sort(list)
	return list, nil
}

// ResticFetch brings one backup (domain, time) of a snapshot back into Root,
// where it can be restored like any other. An existing backup is left alone.
func (m *Manager) ResticFetch(ctx context.Context, snap, domain, stamp string) (Backup, error) {
	if !reSnap.MatchString(snap) && snap != "latest" {
		return Backup{}, errors.New("snapshot: its ID (restic snapshots) or latest")
	}
	if !reStamp.MatchString(stamp) || domain == "" || strings.ContainsAny(domain, "/ ") || strings.HasPrefix(domain, ".") {
		return Backup{}, errors.New("backup: <domain> <time> as in the snapshot")
	}
	if b, err := m.Get(domain, stamp); err == nil {
		m.log("%s is here already", b.Dir)
		return b, nil
	}
	dir := path.Join(m.Root, domain, stamp)
	for _, d := range []string{path.Dir(m.Root), m.Root, path.Dir(dir)} {
		if err := m.exec(ctx, "install", "-d", "-m", "700", "-o", "root", "-g", "root", d); err != nil {
			return Backup{}, err
		}
	}
	// into a temporary folder beside Root, then moved into place
	tmp := path.Join(path.Dir(m.Root), ".restic-fetch")
	if err := m.exec(ctx, "rm", "-rf", "--", tmp); err != nil {
		return Backup{}, err
	}
	defer func() { _ = m.exec(context.WithoutCancel(ctx), "rm", "-rf", "--", tmp) }()
	if _, err := m.restic(ctx, false, "restore", snap, "--target", tmp, "--include", dir); err != nil {
		return Backup{}, err
	}
	if !m.F.Exists(tmp + dir) {
		return Backup{}, fmt.Errorf("snapshot %s has no backup %s/%s", snap, domain, stamp)
	}
	if err := m.exec(ctx, "mv", "-T", "--", tmp+dir, dir); err != nil {
		return Backup{}, err
	}
	b, err := m.Get(domain, stamp)
	if err != nil {
		return b, fmt.Errorf("snapshot %s has no backup %s/%s", snap, domain, stamp)
	}
	return b, nil
}
