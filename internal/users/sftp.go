package users

// SFTP-only users: members of the group SFTPGroup may log in over SSH, but
// only for SFTP, locked into SFTPRoot/<user>. sshd wants every folder of a
// chroot owned by root, so the chroot is a root-owned folder of its own and
// the user's htdocs is bind-mounted into it; files keep their owner, PHP and
// apps go on working.
//
// The mount never follows a symlink: tuimgmt opens htdocs with O_NOFOLLOW,
// checks its owner and mounts /proc/<pid>/fd/<n> without canonicalizing, so
// a user who replaces htdocs by a link to someone else's folder gets nothing
// mounted. fstab can't do that, so a systemd unit runs `tuimgmt sftp mount`
// at boot.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"tuimgmt/internal/sys"
)

const (
	SFTPGroup   = "tuimgmt-sftp"
	SFTPRoot    = "/srv/sftp"
	SFTPSSHConf = "/etc/ssh/sshd_config.d/tuimgmt-sftp.conf"
	SFTPUnit    = "/etc/systemd/system/tuimgmt-sftp.service"
)

const sftpSSHConf = `# Managed by tuimgmt: members of ` + SFTPGroup + ` may only use SFTP, locked
# into ` + SFTPRoot + `/<user>, where their htdocs is mounted.
Match Group ` + SFTPGroup + `
	ChrootDirectory ` + SFTPRoot + `/%u
	ForceCommand internal-sftp -d /htdocs
	AllowTcpForwarding no
	AllowAgentForwarding no
	AllowStreamLocalForwarding no
	X11Forwarding no
	PermitTunnel no
	PermitTTY no
`

func sftpUnit(exe string) string {
	return `# Managed by tuimgmt
[Unit]
Description=tuimgmt: mount the htdocs of SFTP-only users
After=local-fs.target
Before=ssh.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=` + exe + ` sftp mount

[Install]
WantedBy=multi-user.target
`
}

// SFTPMount is where a user's htdocs is mounted.
func SFTPMount(user string) string { return SFTPRoot + "/" + user + "/htdocs" }

// openDir opens a user's folder without following a symlink and checks that
// it is a folder of that user. Tests replace it.
var openDir = func(path string, uid int) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (a symlink isn't allowed)", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, err
	}
	if int(st.Uid) != uid {
		f.Close()
		return nil, fmt.Errorf("%s doesn't belong to its user", path)
	}
	return f, nil
}

// SFTPUsers lists the members of SFTPGroup.
func (m *Manager) SFTPUsers(ctx context.Context) ([]string, error) {
	out, err := m.R.Query(ctx, "getent", "group", SFTPGroup)
	if err != nil {
		return nil, nil // no group, no members
	}
	f := strings.Split(strings.TrimSpace(out.Stdout), ":")
	if len(f) < 4 || f[3] == "" {
		return nil, nil
	}
	return strings.Split(f[3], ","), nil
}

// SFTPOnly tells whether u is an SFTP-only user.
func (u User) SFTPOnly() bool { return slices.Contains(u.Groups, SFTPGroup) }

// ensureSFTP puts the group, the sshd config and the boot unit in place.
func (m *Manager) ensureSFTP(ctx context.Context, exe string) error {
	if _, err := m.R.Query(ctx, "getent", "group", SFTPGroup); err != nil {
		if err := m.exec(ctx, "groupadd", "--system", SFTPGroup); err != nil {
			return err
		}
	}
	tx := sys.NewTxn(m.F)
	ch, err := tx.WriteFile(SFTPSSHConf, []byte(sftpSSHConf), 0o644)
	if err != nil {
		return err
	}
	if ch {
		m.log("wrote %s", SFTPSSHConf)
		if _, err := m.R.Query(ctx, "sshd", "-t"); err != nil {
			return errors.Join(fmt.Errorf("sshd -t: %w", err), tx.Rollback())
		}
		if err := m.exec(ctx, "systemctl", "try-reload-or-restart", "ssh"); err != nil {
			return err
		}
	}
	ch, err = m.F.WriteFile(SFTPUnit, []byte(sftpUnit(exe)), 0o644)
	if err != nil {
		return err
	}
	if ch {
		m.log("wrote %s", SFTPUnit)
		if err := m.exec(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	return m.exec(ctx, "systemctl", "enable", "--quiet", "tuimgmt-sftp.service")
}

// mounted tells whether the user's htdocs is mounted in the chroot.
func (m *Manager) mounted(ctx context.Context, user string) bool {
	_, err := m.R.Query(ctx, "mountpoint", "-q", SFTPMount(user))
	return err == nil
}

// mountSFTP makes the chroot and mounts htdocs into it (if it isn't yet).
func (m *Manager) mountSFTP(ctx context.Context, u User) error {
	dir := filepath.Join(SFTPRoot, u.Name)
	for _, d := range []string{SFTPRoot, dir, SFTPMount(u.Name)} {
		if err := m.exec(ctx, "install", "-d", "-m", "755", "-o", "root", "-g", "root", d); err != nil {
			return err
		}
	}
	if m.mounted(ctx, u.Name) {
		return nil
	}
	f, err := openDir(strings.TrimRight(u.Home, "/")+"/htdocs", u.UID)
	if err != nil {
		return err
	}
	defer f.Close()
	src := "/proc/" + strconv.Itoa(os.Getpid()) + "/fd/" + strconv.Itoa(int(f.Fd()))
	if err := m.exec(ctx, "mount", "--no-canonicalize", "--bind", src, SFTPMount(u.Name)); err != nil {
		return err
	}
	return m.exec(ctx, "mount", "--no-canonicalize", "-o", "remount,bind,nosuid,nodev", SFTPMount(u.Name))
}

// SFTPOn makes u an SFTP-only user: SSH logins only give SFTP, inside its
// htdocs. exe is the path of tuimgmt for the boot unit.
func (m *Manager) SFTPOn(ctx context.Context, u User, exe string) error {
	if err := guard(u, "make SFTP-only"); err != nil {
		return err
	}
	if u.Sudo() {
		return fmt.Errorf("%s is in sudo: an admin can't be SFTP-only", u.Name)
	}
	if err := m.ensureSFTP(ctx, exe); err != nil {
		return err
	}
	if err := m.mountSFTP(ctx, u); err != nil {
		return err
	}
	if u.SFTPOnly() {
		return nil
	}
	return m.exec(ctx, "gpasswd", "--add", u.Name, SFTPGroup)
}

// SFTPOff ends SFTP-only for a user: out of the group, htdocs unmounted,
// the chroot removed. It does nothing for a user that isn't SFTP-only.
func (m *Manager) SFTPOff(ctx context.Context, name string) error {
	members, _ := m.SFTPUsers(ctx)
	if slices.Contains(members, name) {
		if err := m.exec(ctx, "gpasswd", "--delete", name, SFTPGroup); err != nil {
			return err
		}
	}
	if m.mounted(ctx, name) {
		// lazy: an open SFTP session doesn't block it
		if err := m.exec(ctx, "umount", "--lazy", SFTPMount(name)); err != nil {
			return err
		}
	}
	dir := filepath.Join(SFTPRoot, name)
	if m.F.Exists(dir) {
		// rmdir, not rm -r: whatever is left is not removed
		_ = m.exec(ctx, "rmdir", SFTPMount(name), dir)
	}
	return nil
}

// SFTPMountAll mounts the htdocs of every SFTP-only user (at boot).
func (m *Manager) SFTPMountAll(ctx context.Context) error {
	names, err := m.SFTPUsers(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range names {
		u, err := m.Get(ctx, n)
		if err == nil {
			err = m.mountSFTP(ctx, u)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n, err))
		}
	}
	return errors.Join(errs...)
}
