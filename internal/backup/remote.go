package backup

// Copying the backups to another host: rsync over SSH with a key of its
// own (/root/.ssh/tuimgmt_backup), into user@host:/path. The copy mirrors
// Root, so backups pruned here are pruned there too; files that changed on
// the other host are put back. The target only needs SSH and rsync.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	KeyFile   = "/root/.ssh/tuimgmt_backup"
	KnownFile = "/root/.ssh/tuimgmt_backup_known_hosts"
)

// Remote is where the backups are copied to.
type Remote struct {
	User, Host, Path string
	Port             int // 0: 22
}

var reRemote = regexp.MustCompile(`^([a-z_][a-z0-9_.-]{0,31})@([A-Za-z0-9][A-Za-z0-9.-]{0,252}|\[[0-9A-Fa-f:.]+\]):(/[A-Za-z0-9_./-]*)$`)

// ParseRemote reads user@host:/absolute/path.
func ParseRemote(s string, port int) (Remote, error) {
	m := reRemote.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || strings.Contains(m[3], "/../") || strings.HasSuffix(m[3], "/..") {
		return Remote{}, errors.New("target: user@host:/absolute/path (letters, digits, . _ - in the path)")
	}
	if port < 0 || port > 65535 {
		return Remote{}, errors.New("port: 1 to 65535")
	}
	return Remote{User: m[1], Host: strings.Trim(m[2], "[]"), Path: strings.TrimRight(m[3], "/"), Port: port}, nil
}

// String is user@host:/path.
func (r Remote) String() string {
	h := r.Host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	return r.User + "@" + h + ":" + r.Path
}

func (r Remote) port() int {
	if r.Port == 0 {
		return 22
	}
	return r.Port
}

// ssh is the ssh command line rsync uses (no password prompts, the host key
// is remembered on first use in a file of its own).
func (r Remote) ssh() string {
	return "ssh -i " + KeyFile + " -p " + strconv.Itoa(r.port()) +
		" -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=" + KnownFile +
		" -o ConnectTimeout=20"
}

// EnsureKey makes the SSH key if it isn't there and returns its public key.
func (m *Manager) EnsureKey(ctx context.Context) (string, error) {
	if !m.F.Exists(KeyFile) {
		if err := m.exec(ctx, "install", "-d", "-m", "700", "/root/.ssh"); err != nil {
			return "", err
		}
		host, _ := m.R.Query(ctx, "hostname")
		if err := m.exec(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "tuimgmt-backup@"+strings.TrimSpace(host.Stdout), "-f", KeyFile); err != nil {
			return "", err
		}
	}
	b, err := m.F.ReadFile(KeyFile + ".pub")
	return strings.TrimSpace(string(b)), err
}

// TestRemote logs in and makes the folder (and is rsync there?).
func (m *Manager) TestRemote(ctx context.Context, r Remote) error { return m.testRemote(ctx, r, true) }

func (m *Manager) testRemote(ctx context.Context, r Remote, rsync bool) error {
	if _, err := m.EnsureKey(ctx); err != nil {
		return err
	}
	check, what, need := "mkdir -p -- '"+r.Path+"' && test -w '"+r.Path+"'", "", ""
	if rsync {
		check, what, need = check+" && command -v rsync >/dev/null", " (and is rsync there?)", " or find rsync"
	}
	args := append(strings.Fields(r.ssh())[1:], "--", r.User+"@"+r.Host, check)
	m.log("$ ssh %s@%s: mkdir -p %s%s", r.User, r.Host, r.Path, what)
	if _, err := m.R.Exec(ctx, "ssh", args...); err != nil {
		return fmt.Errorf("can't log in to %s, write %s%s there: %w", r.Host, r.Path, need, err)
	}
	return nil
}

// Sync copies Root to the remote (a mirror: what was pruned here goes there too).
func (m *Manager) Sync(ctx context.Context, r Remote) error {
	if !m.F.Exists(m.Root) {
		m.log("no backups yet")
		return nil
	}
	if err := m.TestRemote(ctx, r); err != nil {
		return err
	}
	m.log("$ rsync -a --delete %s/ %s/", m.Root, r)
	_, err := m.R.Exec(ctx, "rsync", "-a", "--delete", "--protect-args", "-e", r.ssh(), "--", m.Root+"/", r.User+"@"+bracket(r.Host)+":"+r.Path+"/")
	return err
}

func bracket(h string) string {
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}
