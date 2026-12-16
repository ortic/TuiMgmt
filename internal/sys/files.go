package sys

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Files changes files on the server. Like Runner, it has a real and a dry-run
// implementation. Writes only happen when the content differs, and every
// file that is replaced or removed is copied to the backup folder first.
type Files interface {
	ReadFile(path string) ([]byte, error)
	// ReadDir lists the names in a folder, sorted.
	ReadDir(path string) ([]string, error)
	Readlink(path string) (string, error)
	Exists(path string) bool
	// WriteFile writes atomically (temp file + rename) and tells whether anything changed.
	WriteFile(path string, data []byte, mode fs.FileMode) (bool, error)
	Remove(path string) (bool, error)
	// GiveToUser makes user the owner of a file root put into their home,
	// never following a symlink.
	GiveToUser(path, user string) error
	// Symlink makes link point to target.
	Symlink(target, link string) (bool, error)
}

// RealFiles changes files for real. Root is put in front of every path
// (empty on a server, a temp folder in tests).
type RealFiles struct {
	Root      string
	BackupDir string
	stamp     string
}

// NewRealFiles keeps the backups of this session in BackupDir/<timestamp>/.
func NewRealFiles(root, backupDir string) *RealFiles {
	return &RealFiles{Root: root, BackupDir: backupDir, stamp: time.Now().Format("20060102-150405")}
}

func (f *RealFiles) p(path string) string { return filepath.Join(f.Root, path) }

func (f *RealFiles) ReadFile(path string) ([]byte, error)  { return os.ReadFile(f.p(path)) }
func (f *RealFiles) Readlink(path string) (string, error)  { return os.Readlink(f.p(path)) }
func (f *RealFiles) ReadDir(path string) ([]string, error) { return readDir(f.p(path)) }

func readDir(p string) ([]string, error) {
	es, err := os.ReadDir(p)
	names := make([]string, 0, len(es))
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names, err
}

func (f *RealFiles) Exists(path string) bool {
	_, err := os.Lstat(f.p(path))
	return err == nil
}

func (f *RealFiles) backup(path string, data []byte, mode fs.FileMode) error {
	if f.BackupDir == "" {
		return nil
	}
	dst := filepath.Join(f.BackupDir, f.stamp, path)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, data, mode&0o600|0o400)
}

func (f *RealFiles) WriteFile(path string, data []byte, mode fs.FileMode) (bool, error) {
	full := f.p(path)
	if old, err := os.ReadFile(full); err == nil {
		st, _ := os.Stat(full)
		if bytes.Equal(old, data) {
			if st != nil && st.Mode().Perm() != mode.Perm() {
				return true, os.Chmod(full, mode)
			}
			return false, nil
		}
		if err := f.backup(path, old, st.Mode()); err != nil {
			return false, fmt.Errorf("backup of %s: %w", path, err)
		}
	}
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(full)+".tuimgmt-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), full)
}

func (f *RealFiles) Remove(path string) (bool, error) {
	full := f.p(path)
	st, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if st.Mode().IsRegular() {
		data, err := os.ReadFile(full)
		if err != nil {
			return false, err
		}
		if err := f.backup(path, data, st.Mode()); err != nil {
			return false, fmt.Errorf("backup of %s: %w", path, err)
		}
	}
	return true, os.Remove(full)
}

func (f *RealFiles) Symlink(target, link string) (bool, error) {
	if cur, err := f.Readlink(link); err == nil && cur == target {
		return false, nil
	}
	if _, err := f.Remove(link); err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(f.p(link)), 0o755); err != nil {
		return false, err
	}
	return true, os.Symlink(target, f.p(link))
}

// DryFiles reads the real files but only records changes in Rec.
type DryFiles struct{ Rec *DryRunner }

func (DryFiles) ReadFile(path string) ([]byte, error)  { return os.ReadFile(path) }
func (DryFiles) Readlink(path string) (string, error)  { return os.Readlink(path) }
func (DryFiles) ReadDir(path string) ([]string, error) { return readDir(path) }
func (DryFiles) Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (d DryFiles) WriteFile(path string, data []byte, mode fs.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	d.Rec.Note(fmt.Sprintf("write %s (%d bytes, mode %o)", path, len(data), mode.Perm()))
	return true, nil
}

func (d DryFiles) Remove(path string) (bool, error) {
	if !d.Exists(path) {
		return false, nil
	}
	d.Rec.Note("remove " + path)
	return true, nil
}

func (d DryFiles) Symlink(target, link string) (bool, error) {
	if cur, err := os.Readlink(link); err == nil && cur == target {
		return false, nil
	}
	d.Rec.Note("symlink " + link + " -> " + target)
	return true, nil
}

// Txn records the changes made through it so they can be undone, e.g. when
// `nginx -t` rejects the new configuration.
type Txn struct {
	F    Files
	undo []func() error
}

// NewTxn starts a transaction on f.
func NewTxn(f Files) *Txn { return &Txn{F: f} }

// Changed tells whether anything was changed through the transaction.
func (t *Txn) Changed() bool { return len(t.undo) > 0 }

// remember returns a function that puts path back the way it is now.
func (t *Txn) remember(path string) func() error {
	if target, err := t.F.Readlink(path); err == nil {
		return func() error { _, err := t.F.Symlink(target, path); return err }
	}
	if old, err := t.F.ReadFile(path); err == nil {
		mode := os.FileMode(0o644)
		if m, ok := t.F.(interface {
			Mode(string) (os.FileMode, error)
		}); ok {
			if x, err := m.Mode(path); err == nil {
				mode = x
			}
		}
		return func() error { _, err := t.F.WriteFile(path, old, mode); return err }
	}
	return func() error { _, err := t.F.Remove(path); return err }
}

func (t *Txn) WriteFile(path string, data []byte, mode fs.FileMode) (bool, error) {
	undo := t.remember(path)
	ch, err := t.F.WriteFile(path, data, mode)
	if ch {
		t.undo = append(t.undo, undo)
	}
	return ch, err
}

func (t *Txn) Remove(path string) (bool, error) {
	undo := t.remember(path)
	ch, err := t.F.Remove(path)
	if ch {
		t.undo = append(t.undo, undo)
	}
	return ch, err
}

func (t *Txn) Symlink(target, link string) (bool, error) {
	undo := t.remember(link)
	ch, err := t.F.Symlink(target, link)
	if ch {
		t.undo = append(t.undo, undo)
	}
	return ch, err
}

// Rollback undoes all changes, newest first.
func (t *Txn) Rollback() error {
	var errs []error
	for i := len(t.undo) - 1; i >= 0; i-- {
		errs = append(errs, t.undo[i]())
	}
	t.undo = nil
	return errors.Join(errs...)
}
