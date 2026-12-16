package sys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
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
