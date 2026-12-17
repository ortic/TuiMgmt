package sys

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Paths are the files tuimgmt keeps its own state in.
type Paths struct {
	ConfigDir  string // /etc/tuimgmt
	StateFile  string // /etc/tuimgmt/state.json; missing until the bootstrap ran
	LockFile   string // /run/tuimgmt.lock: one TUI (or setup) at a time
	ChangeLock string // /run/tuimgmt-change.lock: held while something is changed, TUI or CLI
	AuditLog   string // /var/log/tuimgmt.log
	BackupDir  string // /var/backups/tuimgmt
}

// DefaultPaths are the paths on a real server.
func DefaultPaths() Paths {
	return Paths{
		ConfigDir:  "/etc/tuimgmt",
		StateFile:  "/etc/tuimgmt/state.json",
		LockFile:   "/run/tuimgmt.lock",
		ChangeLock: "/run/tuimgmt-change.lock",
		AuditLog:   "/var/log/tuimgmt.log",
		BackupDir:  "/var/backups/tuimgmt",
	}
}

// PathsUnder puts all paths below dir; for development and tests.
func PathsUnder(dir string) Paths {
	return Paths{
		ConfigDir:  filepath.Join(dir, "etc"),
		StateFile:  filepath.Join(dir, "etc", "state.json"),
		LockFile:   filepath.Join(dir, "tuimgmt.lock"),
		ChangeLock: filepath.Join(dir, "tuimgmt-change.lock"),
		AuditLog:   filepath.Join(dir, "tuimgmt.log"),
		BackupDir:  filepath.Join(dir, "backups"),
	}
}

// Bootstrapped tells whether the first-start installer has completed.
func (p Paths) Bootstrapped() bool {
	_, err := os.Stat(p.StateFile)
	return err == nil
}

// IsRoot tells whether the process runs as root.
func IsRoot() bool { return os.Geteuid() == 0 }

// OSRelease is the content of /etc/os-release.
type OSRelease struct {
	ID              string
	VersionID       string
	VersionCodename string
	PrettyName      string
}

// SupportedOS lists the versions tuimgmt supports, by os-release ID and
// VERSION_ID, with their codenames. Ubuntu 22.04 is missing on purpose: its
// nginx 1.18 lacks ssl_reject_handshake, which the catch-all server needs.
var SupportedOS = map[string]map[string]string{
	"debian": {"12": "bookworm", "13": "trixie"},
	"ubuntu": {"24.04": "noble", "26.04": "resolute"},
}

// SupportedNames is SupportedOS for people, as in "Debian 12/13 or Ubuntu 24.04/26.04".
const SupportedNames = "Debian 12/13 or Ubuntu 24.04/26.04"

// Supported tells whether tuimgmt supports this OS.
func (o OSRelease) Supported() bool {
	_, ok := SupportedOS[o.ID][o.VersionID]
	return ok
}

// IsUbuntu tells whether the OS is Ubuntu (PHP comes from the ondrej PPA
// instead of packages.sury.org, which builds for Debian only).
func (o OSRelease) IsUbuntu() bool { return o.ID == "ubuntu" }

// Mirror is a host of the OS's package archive, to check the connection.
func (o OSRelease) Mirror() string {
	if o.IsUbuntu() {
		return "archive.ubuntu.com"
	}
	return "deb.debian.org"
}

// ParseOSRelease parses the os-release format (KEY=value, values may be quoted).
func ParseOSRelease(s string) OSRelease {
	vals := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if uq, err := strconv.Unquote(v); err == nil {
			v = uq
		} else {
			v = strings.Trim(v, `'"`)
		}
		vals[k] = v
	}
	return OSRelease{
		ID:              vals["ID"],
		VersionID:       vals["VERSION_ID"],
		VersionCodename: vals["VERSION_CODENAME"],
		PrettyName:      vals["PRETTY_NAME"],
	}
}

// ReadOSRelease reads /etc/os-release (or /usr/lib/os-release).
func ReadOSRelease() (OSRelease, error) {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		b, err := os.ReadFile(p)
		if err == nil {
			return ParseOSRelease(string(b)), nil
		}
	}
	return OSRelease{}, errors.New("cannot read /etc/os-release")
}

// lockedErr adds ErrLocked to a message without changing its text.
type lockedErr struct{}

func (lockedErr) Error() string        { return "" }
func (lockedErr) Is(target error) bool { return target == ErrLocked }

// Lock makes sure only one tuimgmt session changes the server at a time.
type Lock struct{ f *os.File }

// ErrLocked: another process holds the lock.
var ErrLocked = errors.New("locked")

// ChangeWait is how long a change waits for another one to end.
var ChangeWait = 2 * time.Minute

// LockChanges waits (at most ChangeWait) until no other tuimgmt changes the
// server, so that a TUI and the CLI never write the same files at once.
// waiting, if set, is called once when it has to wait. An empty path locks
// nothing (tests).
func LockChanges(ctx context.Context, path string, waiting func(string)) (*Lock, error) {
	if path == "" {
		return nil, nil
	}
	deadline := time.Now().Add(ChangeWait)
	for first := true; ; first = false {
		l, err := AcquireLock(path)
		if err == nil || !errors.Is(err, ErrLocked) {
			return l, err
		}
		if first && waiting != nil {
			waiting("waiting for another change: " + err.Error())
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another change is still going on; try again later: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// AcquireLock takes the lock file or says which process holds it.
func AcquireLock(path string) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		b, _ := os.ReadFile(path)
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another tuimgmt session is running (pid %s)%w", strings.TrimSpace(string(b)), lockedErr{})
		}
		return nil, err
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return &Lock{f: f}, nil
}

// Release frees the lock.
func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}
