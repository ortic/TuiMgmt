package sys

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Paths are the files tuimgmt keeps its own state in.
type Paths struct {
	ConfigDir string // /etc/tuimgmt
	StateFile string // /etc/tuimgmt/state.json; missing until the bootstrap ran
	LockFile  string // /run/tuimgmt.lock
	AuditLog  string // /var/log/tuimgmt.log
	BackupDir string // /var/backups/tuimgmt
}

// DefaultPaths are the paths on a real server.
func DefaultPaths() Paths {
	return Paths{
		ConfigDir: "/etc/tuimgmt",
		StateFile: "/etc/tuimgmt/state.json",
		LockFile:  "/run/tuimgmt.lock",
		AuditLog:  "/var/log/tuimgmt.log",
		BackupDir: "/var/backups/tuimgmt",
	}
}

// PathsUnder puts all paths below dir; for development and tests.
func PathsUnder(dir string) Paths {
	return Paths{
		ConfigDir: filepath.Join(dir, "etc"),
		StateFile: filepath.Join(dir, "etc", "state.json"),
		LockFile:  filepath.Join(dir, "tuimgmt.lock"),
		AuditLog:  filepath.Join(dir, "tuimgmt.log"),
		BackupDir: filepath.Join(dir, "backups"),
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

// SupportedDebian lists the Debian versions tuimgmt supports.
var SupportedDebian = map[string]string{"12": "bookworm", "13": "trixie"}

// Supported tells whether tuimgmt supports this OS.
func (o OSRelease) Supported() bool {
	_, ok := SupportedDebian[o.VersionID]
	return o.ID == "debian" && ok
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

// Lock makes sure only one tuimgmt session changes the server at a time.
type Lock struct{ f *os.File }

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
			return nil, fmt.Errorf("another tuimgmt session is running (pid %s)", strings.TrimSpace(string(b)))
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
