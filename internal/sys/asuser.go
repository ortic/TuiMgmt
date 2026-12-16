package sys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// AsUser runs a sh script as user (runuser), with stdin; args are $1, $2, ….
// Root must not create, copy or delete files in a folder a user controls:
// a symlink the user planted there would make root touch another file.
func AsUser(ctx context.Context, r Runner, user, stdin, script string, args ...string) (Result, error) {
	a := append([]string{"-u", user, "--", "sh", "-c", script, "sh"}, args...)
	return r.ExecStdin(ctx, stdin, "runuser", a...)
}

func owner(fi os.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// readUserFile reads a file of a user (at most 1 MiB) without following a
// symlink at its end, and only if the owner of home owns it; so a symlink
// in the user's folders can't make root read someone else's file.
func readUserFile(full, home string) ([]byte, error) {
	hs, err := os.Stat(home)
	if err != nil {
		return nil, err
	}
	fh, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%s is a symlink; refused", full)
		}
		return nil, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a regular file", full)
	}
	if owner(fi) != owner(hs) {
		return nil, fmt.Errorf("%s doesn't belong to the owner of %s; refused", full, home)
	}
	return io.ReadAll(io.LimitReader(fh, 1<<20))
}

// ReadUserFile reads path (in user's home) as described at readUserFile.
func (f *RealFiles) ReadUserFile(path, user string) ([]byte, error) {
	return readUserFile(f.p(path), f.p("/home/"+user))
}

// ReadUserFile: see RealFiles.
func (DryFiles) ReadUserFile(path, user string) ([]byte, error) {
	return readUserFile(path, "/home/"+user)
}

// openInHome opens path (below /home/user) without following any symlink
// after the home itself, which belongs to root's /home.
func openInHome(full, home string) (f *os.File, uid, gid int, err error) {
	hf, err := os.Open(home)
	if err != nil {
		return nil, 0, 0, err
	}
	defer hf.Close()
	hs, err := hf.Stat()
	if err != nil {
		return nil, 0, 0, err
	}
	st, ok := hs.Sys().(*syscall.Stat_t)
	rel, err := filepath.Rel(home, full)
	if err != nil || !ok || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, 0, 0, fmt.Errorf("%s isn't in %s", full, home)
	}
	fd, err := unix.Openat2(int(hf.Fd()), rel, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH,
	})
	if errors.Is(err, unix.ELOOP) {
		return nil, 0, 0, fmt.Errorf("%s: there is a symlink on the way; refused", full)
	} else if err != nil {
		return nil, 0, 0, &os.PathError{Op: "open", Path: full, Err: err}
	}
	return os.NewFile(uintptr(fd), full), int(st.Uid), int(st.Gid), nil
}

// giveToUser makes the owner of home the owner of a file root put there.
// Files of anyone else (reached through a planted link) are refused.
func giveToUser(full, home string) error {
	fh, uid, gid, err := openInHome(full, home)
	if err != nil {
		return err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !ok || !fi.Mode().IsRegular():
		return fmt.Errorf("%s isn't a regular file", full)
	case int(st.Uid) == uid:
		return nil
	case st.Uid != 0 || st.Nlink != 1:
		return fmt.Errorf("%s belongs to neither its user nor root alone; refused", full)
	}
	return fh.Chown(uid, gid)
}

// GiveToUser: see giveToUser.
func (f *RealFiles) GiveToUser(path, user string) error {
	return giveToUser(f.p(path), f.p("/home/"+user))
}

// GiveToUser only records the change.
func (d DryFiles) GiveToUser(path, user string) error {
	d.Rec.Note("chown " + user + " " + path)
	return nil
}

// UserFileReader is implemented by Files that can read a user's file safely.
type UserFileReader interface {
	ReadUserFile(path, user string) ([]byte, error)
}

// Mode is the permission bits of a file (for undoing changes).
// Size is the size of a file in bytes, -1 if it can't be read.
func (f *RealFiles) Size(path string) int64 {
	fi, err := os.Stat(f.p(path))
	if err != nil {
		return -1
	}
	return fi.Size()
}

func (f *RealFiles) Mode(path string) (os.FileMode, error) {
	fi, err := os.Lstat(f.p(path))
	if err != nil {
		return 0, err
	}
	return fi.Mode().Perm(), nil
}

// Mode: see RealFiles.
func (DryFiles) Mode(path string) (os.FileMode, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return fi.Mode().Perm(), nil
}

// sshConnection is $SSH_CONNECTION, also when sudo dropped it: then it is
// looked up in the environment of the parent processes (sshd's child shell).
func sshConnection() string {
	if v := os.Getenv("SSH_CONNECTION"); v != "" {
		return v
	}
	pid := os.Getppid()
	for range 12 {
		if pid <= 1 {
			return ""
		}
		if env, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ"); err == nil {
			for _, kv := range strings.Split(string(env), "\x00") {
				if v, ok := strings.CutPrefix(kv, "SSH_CONNECTION="); ok {
					return v
				}
			}
		}
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return ""
		}
		// pid (comm) state ppid …; comm may contain spaces and parentheses.
		rest := string(stat)
		if i := strings.LastIndexByte(rest, ')'); i >= 0 {
			rest = rest[i+1:]
		}
		f := strings.Fields(rest)
		if len(f) < 2 {
			return ""
		}
		pid, _ = strconv.Atoi(f[1])
	}
	return ""
}
