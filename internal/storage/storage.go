// Package storage moves the folders that grow (the site users' homes, the
// database files, the backups) to another disk, e.g. a volume mounted at
// /mnt/data. The data is copied to <disk>/<key> and bind-mounted back at the
// old path (an fstab entry), so every path tuimgmt and the sites use stays the
// same: /home/<user>/htdocs, /var/lib/mysql (or /var/lib/mariadb), /var/backups/tuimgmt.
//
// The old content is kept beside the mount point (<path>.tuimgmt-old) until
// Clean removes it. The mount point itself stays empty, so a service bound to
// it (RequiresMountsFor) doesn't start on stale data when the disk is missing;
// only the admins' ~/.ssh is put there, so they can still log in then.
package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/users"
)

const (
	// Option marks tuimgmt's entries in fstab (mount ignores x- options).
	Option = "x-tuimgmt"
	// OldSuffix names where the old content stays until Clean.
	OldSuffix = ".tuimgmt-old"
	// DropIn is the name of the drop-ins that bind services to the mount.
	DropIn = "tuimgmt-storage.conf"
	fstab  = "/etc/fstab"
)

var sftpUnit = filepath.Base(users.SFTPUnit)

// Dir is a folder that can move to another disk.
type Dir struct {
	Key   string // its folder on the disk: home, mysql, postgresql, backups
	Path  string
	Label string
	// Stop are the units stopped while it is copied the last time; Bind get
	// RequiresMountsFor= its path, so they don't start without the disk.
	Stop, Bind []string
}

// Status is where a Dir is now.
type Status struct {
	Dir
	Target  string // the folder on the disk (from fstab); "": not moved
	Mounted bool
	Old     bool  // the old content is still there (Clean removes it)
	Size    int64 // bytes; -1: unknown
}

// Manager moves folders.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Log func(string)
}

func NewManager(r sys.Runner, f sys.Files) *Manager { return &Manager{R: r, F: f} }

func (m *Manager) log(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) error {
	m.log("$ %s", sys.CommandLine(name, args...))
	res, err := m.R.Exec(ctx, name, args...)
	for _, l := range strings.Split(strings.TrimSpace(res.Stdout+"\n"+res.Stderr), "\n") {
		if l != "" {
			m.log("  %s", l)
		}
	}
	return err
}

// DataDir is where MariaDB or MySQL keeps its files: /var/lib/mysql, but
// MariaDB's packages from 1:11.8.6-5 on (Debian, Ubuntu 26.04) use
// /var/lib/mariadb so that MySQL can be installed next to it.
func DataDir(f sys.Files, fl *mariadb.Flavor) string {
	if fl.Key == "mariadb" && f.Exists("/var/lib/mariadb") && !f.Exists("/var/lib/mysql") {
		return "/var/lib/mariadb"
	}
	return "/var/lib/mysql"
}

// Dirs are the folders that can move; databases only when installed.
func (m *Manager) Dirs(ctx context.Context) []Dir {
	home := Dir{Key: "home", Path: "/home", Label: "site homes", Stop: []string{"supervisor.service"}, Bind: []string{"supervisor.service"}}
	home.Stop = append(home.Stop, m.activeUnits(ctx, "php*-fpm.service")...)
	if m.F.Exists("/etc/systemd/system/" + sftpUnit) {
		home.Bind = append(home.Bind, sftpUnit)
	}
	ds := []Dir{home}
	if fl := mariadb.Detect(m.F); fl != nil {
		u := fl.Service + ".service"
		ds = append(ds, Dir{Key: "mysql", Path: DataDir(m.F, fl), Label: fl.Name, Stop: []string{u}, Bind: []string{u}})
	}
	if m.F.Exists("/var/lib/postgresql") {
		ds = append(ds, Dir{Key: "postgresql", Path: "/var/lib/postgresql", Label: "PostgreSQL",
			Stop: []string{"postgresql.service"}, Bind: []string{"postgresql@.service"}})
	}
	return append(ds, Dir{Key: "backups", Path: "/var/backups/tuimgmt", Label: "backups and dumps"})
}

func (m *Manager) activeUnits(ctx context.Context, pattern string) []string {
	res, err := m.R.Query(ctx, "systemctl", "list-units", "--type=service", "--state=active", "--plain", "--no-legend", pattern)
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(res.Stdout, "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			out = append(out, f[0])
		}
	}
	return out
}

// Find is the Dir of a key or a path.
func (m *Manager) Find(ctx context.Context, name string) (Dir, error) {
	var keys []string
	for _, d := range m.Dirs(ctx) {
		if d.Key == name || d.Path == strings.TrimRight(name, "/") {
			return d, nil
		}
		keys = append(keys, d.Key)
	}
	return Dir{}, fmt.Errorf("%q: one of %s", name, strings.Join(keys, ", "))
}

// List tells where each Dir is. size measures them (du: slow on big folders).
func (m *Manager) List(ctx context.Context, size bool) ([]Status, error) {
	entries, err := m.entries()
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, d := range m.Dirs(ctx) {
		s := Status{Dir: d, Target: entries[d.Path], Size: -1}
		s.Mounted = m.mountpoint(ctx, d.Path)
		s.Old = m.F.Exists(d.Path + OldSuffix)
		if size {
			s.Size = m.du(ctx, d.Path)
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *Manager) mountpoint(ctx context.Context, path string) bool {
	_, err := m.R.Query(ctx, "mountpoint", "-q", path)
	return err == nil
}

func (m *Manager) du(ctx context.Context, path string) int64 {
	res, err := m.R.Query(ctx, "du", "-sxB1", "--", path)
	if err != nil {
		return -1
	}
	f := strings.Fields(res.Stdout)
	if len(f) == 0 {
		return -1
	}
	n, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// entries are tuimgmt's bind mounts in fstab: mount point → source.
func (m *Manager) entries() (map[string]string, error) {
	b, err := m.F.ReadFile(fstab)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if src, dst, ok := parseEntry(l); ok {
			out[dst] = src
		}
	}
	return out, nil
}

func parseEntry(l string) (src, dst string, ok bool) {
	f := strings.Fields(l)
	if len(f) < 4 || strings.HasPrefix(f[0], "#") || !slices.Contains(strings.Split(f[3], ","), Option) {
		return "", "", false
	}
	return f[0], f[1], true
}

// Entry is the fstab line that mounts src at dst. nofail: a missing disk
// doesn't stop the boot (the server stays reachable over SSH).
func Entry(src, dst, disk string) string {
	return fmt.Sprintf("%s %s none bind,nofail,x-systemd.requires-mounts-for=%s,%s 0 0", src, dst, disk, Option)
}

// withEntry is fstab with the entry for dst replaced by line ("": removed).
func withEntry(fs, dst, line string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(fs, "\n"), "\n") {
		if _, d, ok := parseEntry(l); ok && d == dst {
			continue
		}
		out = append(out, l)
	}
	if line != "" {
		out = append(out, line)
	}
	return strings.Join(out, "\n") + "\n"
}

// Target is where d goes on disk.
func Target(d Dir, disk string) string { return filepath.Join(disk, d.Key) }

// ValidDisk checks the folder of the other disk as typed.
func ValidDisk(disk string) error {
	switch {
	case !filepath.IsAbs(disk) || filepath.Clean(disk) != strings.TrimRight(disk, "/") || disk == "/":
		return fmt.Errorf("%q: an absolute path such as /mnt/data", disk)
	case strings.ContainsAny(disk, " \t\n\\,"):
		return fmt.Errorf("%q: no spaces, commas or backslashes", disk)
	}
	return nil
}

func devOf(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil //nolint:unconvert // uint32 on some platforms
}

func within(a, b string) bool {
	a, b = strings.TrimRight(a, "/"), strings.TrimRight(b, "/")
	return a == b || strings.HasPrefix(a, b+"/")
}

// Check tells why d can't move to disk now ("" when it can), with the size
// to copy and the free space there.
func (m *Manager) Check(ctx context.Context, d Dir, disk string) (size, free int64, err error) {
	disk = strings.TrimRight(disk, "/")
	if err := ValidDisk(disk); err != nil {
		return 0, 0, err
	}
	if within(disk, d.Path) || within(d.Path, disk) {
		return 0, 0, fmt.Errorf("%s and %s are inside each other", disk, d.Path)
	}
	if fi, err := os.Stat(disk); err != nil || !fi.IsDir() {
		return 0, 0, fmt.Errorf("%s isn't a folder (is the disk mounted?)", disk)
	}
	entries, err := m.entries()
	if err != nil {
		return 0, 0, err
	}
	if src := entries[d.Path]; src != "" {
		return 0, 0, fmt.Errorf("%s is on %s already", d.Path, src)
	}
	if m.mountpoint(ctx, d.Path) {
		return 0, 0, fmt.Errorf("%s is a mount point already: leave it where it is", d.Path)
	}
	if m.F.Exists(d.Path + OldSuffix) {
		return 0, 0, fmt.Errorf("%s exists (from an earlier move): remove it first", d.Path+OldSuffix)
	}
	if !m.F.Exists(d.Path) {
		return 0, 0, fmt.Errorf("%s doesn't exist", d.Path)
	}
	a, err1 := devOf(disk)
	b, err2 := devOf(d.Path)
	if err := errors.Join(err1, err2); err != nil {
		return 0, 0, err
	}
	if a == b {
		return 0, 0, fmt.Errorf("%s is on the same disk as %s: mount the other disk there first", disk, d.Path)
	}
	if names, err := m.F.ReadDir(Target(d, disk)); err == nil && len(names) > 0 {
		return 0, 0, fmt.Errorf("%s isn't empty", Target(d, disk))
	}
	if size = m.du(ctx, d.Path); size < 0 {
		return 0, 0, fmt.Errorf("can't measure %s", d.Path)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(disk, &st); err != nil {
		return 0, 0, err
	}
	free = int64(st.Bavail) * int64(st.Bsize) //nolint:unconvert
	if size+size/20+64<<20 > free {
		return size, free, fmt.Errorf("%s needs %s, %s has %s free", d.Path, Human(size), disk, Human(free))
	}
	return size, free, nil
}

// Move copies d to disk and mounts it back at its path. Services keep
// running during the first copy; Stop units are stopped for the second one
// (only what changed) and started again. Anything that fails after they
// were stopped is undone.
func (m *Manager) Move(ctx context.Context, d Dir, disk string) (err error) {
	disk = strings.TrimRight(disk, "/")
	if _, _, err := m.Check(ctx, d, disk); err != nil {
		return err
	}
	dst, old := Target(d, disk), d.Path+OldSuffix
	rsync := func(extra ...string) error {
		args := append([]string{"-aHAXx", "--numeric-ids"}, extra...)
		return m.exec(ctx, "rsync", append(args, "--", d.Path+"/", dst+"/")...)
	}
	m.log("copying %s to %s while it is in use …", d.Path, dst)
	if err := m.exec(ctx, "install", "-d", "-m", "700", dst); err != nil {
		return err
	}
	if err := rsync(); err != nil {
		return fmt.Errorf("copy: %w (%s can be removed)", err, dst)
	}

	var stopped []string
	for _, u := range d.Stop {
		if _, e := m.R.Query(ctx, "systemctl", "is-active", "--quiet", u); e != nil {
			continue
		}
		if err := m.exec(ctx, "systemctl", "stop", u); err != nil {
			m.start(ctx, stopped)
			return err
		}
		stopped = append(stopped, u)
	}
	sftp := d.Key == "home" && slices.Contains(d.Bind, sftpUnit)
	origFstab, _ := m.F.ReadFile(fstab)
	renamed, mounted := false, false
	defer func() {
		if err == nil {
			return
		}
		m.log("undoing: %v", err)
		if mounted {
			_ = m.exec(ctx, "umount", d.Path)
		}
		if renamed && !m.mountpoint(ctx, d.Path) {
			_ = m.exec(ctx, "rm", "-rf", "--one-file-system", "--", d.Path)
			_ = m.exec(ctx, "mv", "-T", "--", old, d.Path)
		}
		_, _ = m.F.WriteFile(fstab, origFstab, 0o644)
		m.dropIns(ctx, d, false)
		_ = m.exec(ctx, "systemctl", "daemon-reload")
		m.start(ctx, stopped)
		if sftp {
			m.remountSFTP(ctx)
		}
	}()

	if len(stopped) > 0 {
		m.log("copying what changed since, with %s stopped …", strings.Join(stopped, ", "))
	} else {
		m.log("copying what changed since …")
	}
	if err := rsync("--delete"); err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if err := m.exec(ctx, "mv", "-T", "--", d.Path, old); err != nil {
		return err
	}
	renamed = true
	if err := m.exec(ctx, "mkdir", "--", d.Path); err != nil {
		return err
	}
	for _, a := range [][]string{{"chown", "--reference=" + old, "--", d.Path}, {"chmod", "--reference=" + old, "--", d.Path}} {
		if err := m.exec(ctx, a[0], a[1:]...); err != nil {
			return err
		}
	}
	if d.Key == "home" {
		m.adminKeys(ctx, old)
	}
	if _, err := m.F.WriteFile(fstab, []byte(withEntry(string(origFstab), d.Path, Entry(dst, d.Path, disk))), 0o644); err != nil {
		return err
	}
	m.log("wrote %s", fstab)
	m.dropIns(ctx, d, true)
	if err := m.exec(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := m.exec(ctx, "mount", d.Path); err != nil {
		return err
	}
	mounted = true
	if !m.mountpoint(ctx, d.Path) {
		return fmt.Errorf("%s isn't mounted after mount", d.Path)
	}
	if err := m.startErr(ctx, stopped); err != nil {
		return err
	}
	if sftp {
		m.remountSFTP(ctx)
	}
	m.log("%s is on %s now; the old content is in %s until it is removed (tuimgmt storage clean %s)", d.Path, dst, old, d.Key)
	return nil
}

func (m *Manager) startErr(ctx context.Context, units []string) error {
	var errs []error
	for _, u := range units {
		errs = append(errs, m.exec(ctx, "systemctl", "start", u))
	}
	return errors.Join(errs...)
}

func (m *Manager) start(ctx context.Context, units []string) { _ = m.startErr(ctx, units) }

// dropIns binds d's Bind units to its mount (on) or not (off).
func (m *Manager) dropIns(ctx context.Context, d Dir, on bool) {
	for _, u := range d.Bind {
		p := "/etc/systemd/system/" + u + ".d/" + DropIn
		if !on {
			if ch, err := m.F.Remove(p); err == nil && ch {
				m.log("removed %s", p)
			}
			continue
		}
		body := "# Managed by tuimgmt: " + d.Path + " is on another disk; don't start without it\n[Unit]\nRequiresMountsFor=" + d.Path + "\n"
		if ch, err := m.F.WriteFile(p, []byte(body), 0o644); err != nil {
			m.log("%s: %v", p, err)
		} else if ch {
			m.log("wrote %s", p)
		}
	}
}

// adminKeys copies the ~/.ssh of the sudo users into the (empty) mount point,
// so they can still log in if the disk is missing at boot.
func (m *Manager) adminKeys(ctx context.Context, old string) {
	us, err := (&users.Manager{R: m.R, F: m.F}).List(ctx, false)
	if err != nil {
		m.log("admins' SSH keys: %v", err)
		return
	}
	for _, u := range us {
		if !u.Sudo() || filepath.Dir(u.Home) != "/home" {
			continue
		}
		src := old + "/" + filepath.Base(u.Home)
		if fi, err := os.Lstat(src + "/.ssh"); err != nil || !fi.IsDir() {
			continue
		}
		fi, err := os.Lstat(src)
		if err != nil || !fi.IsDir() {
			continue
		}
		mode := strconv.FormatUint(uint64(fi.Mode().Perm()), 8)
		id := strconv.Itoa(u.UID)
		gid := strconv.Itoa(u.GID)
		if err := m.exec(ctx, "install", "-d", "-m", mode, "-o", id, "-g", gid, u.Home); err == nil {
			// cp -a never follows a symlink inside .ssh
			_ = m.exec(ctx, "cp", "-a", "--", src+"/.ssh", u.Home+"/.ssh")
		}
	}
}

// remountSFTP mounts the htdocs of SFTP-only users again from the new /home.
func (m *Manager) remountSFTP(ctx context.Context) {
	res, _ := m.R.Query(ctx, "findmnt", "-rn", "-o", "TARGET")
	for _, t := range strings.Split(res.Stdout, "\n") {
		if strings.HasPrefix(t, users.SFTPRoot+"/") && strings.HasSuffix(t, "/htdocs") {
			_ = m.exec(ctx, "umount", "--lazy", t)
		}
	}
	_ = m.exec(ctx, "systemctl", "restart", sftpUnit)
}

// Clean removes the old content of a Dir that was moved.
func (m *Manager) Clean(ctx context.Context, d Dir) error {
	old := d.Path + OldSuffix
	if !m.F.Exists(old) {
		return fmt.Errorf("%s doesn't exist: nothing to remove", old)
	}
	if !m.mountpoint(ctx, d.Path) {
		return fmt.Errorf("%s isn't mounted from the other disk: %s is kept", d.Path, old)
	}
	return m.exec(ctx, "rm", "-rf", "--one-file-system", "--", old)
}

// Human is a size like 1.2 GB.
func Human(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}
