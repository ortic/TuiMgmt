package backup

// restic as a second target: the backups in Root go into a restic
// repository (encrypted, deduplicated) in a local folder, over SFTP, in S3
// or on a REST server. The repository, its password file and S3 keys live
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

// ResticSync puts Root into the repository as a new snapshot and forgets
// old snapshots: one per day for keep days (at least 7), one per week for
// 8 weeks, one per month for 12 months.
func (m *Manager) ResticSync(ctx context.Context, keep int) error {
	if !m.F.Exists(m.Root) {
		m.log("no backups yet")
		return nil
	}
	if _, err := m.restic(ctx, false, "backup", "--tag", resticTag, "--host", "tuimgmt", "--quiet", m.Root); err != nil {
		return err
	}
	_, err := m.restic(ctx, false, "forget", "--tag", resticTag, "--host", "tuimgmt", "--prune", "--quiet",
		"--keep-daily", strconv.Itoa(max(keep, 7)), "--keep-weekly", "8", "--keep-monthly", "12")
	return err
}

// Snapshot is a restic snapshot.
type Snapshot struct {
	ID   string    `json:"short_id"`
	Time time.Time `json:"time"`
}

// ResticSnapshots lists the snapshots, newest first.
func (m *Manager) ResticSnapshots(ctx context.Context) ([]Snapshot, error) {
	out, err := m.restic(ctx, true, "snapshots", "--json", "--tag", resticTag)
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

// ResticFiles lists the backups (<domain>/<time>) a snapshot holds.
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
