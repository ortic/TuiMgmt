package sys

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRealFilesAndTxn(t *testing.T) {
	root := t.TempDir()
	backups := filepath.Join(root, "backups")
	f := NewRealFiles(root, backups)

	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/a.conf"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	tx := NewTxn(f)
	if ch, err := tx.WriteFile("/etc/a.conf", []byte("old"), 0o644); ch || err != nil {
		t.Fatalf("same content: changed=%v err=%v", ch, err)
	}
	if ch, err := tx.WriteFile("/etc/a.conf", []byte("new"), 0o644); !ch || err != nil {
		t.Fatalf("new content: changed=%v err=%v", ch, err)
	}
	if ch, err := tx.WriteFile("/etc/sub/b.conf", []byte("b"), 0o600); !ch || err != nil {
		t.Fatalf("new file: changed=%v err=%v", ch, err)
	}
	if ch, err := tx.Symlink("/etc/sub/b.conf", "/etc/link"); !ch || err != nil {
		t.Fatalf("symlink: changed=%v err=%v", ch, err)
	}
	if ch, _ := tx.Symlink("/etc/sub/b.conf", "/etc/link"); ch {
		t.Fatal("same symlink should not change")
	}
	st, _ := os.Stat(filepath.Join(root, "etc/sub/b.conf"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
	// The old content was backed up.
	matches, _ := filepath.Glob(filepath.Join(backups, "*", "etc", "a.conf"))
	if len(matches) != 1 {
		t.Fatalf("backup missing: %v", matches)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "etc/a.conf")); string(b) != "old" {
		t.Fatalf("rollback: a.conf = %q", b)
	}
	if f.Exists("/etc/sub/b.conf") || f.Exists("/etc/link") {
		t.Fatal("rollback should remove new files")
	}
}

func TestDryFiles(t *testing.T) {
	d := &DryRunner{Inner: &FakeRunner{}}
	f := DryFiles{Rec: d}
	path := filepath.Join(t.TempDir(), "x")
	if ch, _ := f.WriteFile(path, []byte("x"), 0o644); !ch {
		t.Fatal("should report a change")
	}
	if f.Exists(path) {
		t.Fatal("dry run must not write")
	}
	if p := d.Planned(); len(p) != 1 || !strings.HasPrefix(p[0], "write ") {
		t.Fatalf("planned %v", p)
	}
}

func TestParseSS(t *testing.T) {
	ls := ParseSS(`LISTEN 0      511          0.0.0.0:80        0.0.0.0:*    users:(("nginx",pid=123,fd=6),("nginx",pid=124,fd=6))
LISTEN 0      128             [::]:22           [::]:*
LISTEN 0      80         127.0.0.1:3306      0.0.0.0:*    users:(("mariadbd",pid=9,fd=20))
`)
	if len(ls) != 3 || ls[0].Port != 80 || ls[0].Process != "nginx" || ls[1].Addr != "[::]" || ls[1].Port != 22 || ls[2].Process != "mariadbd" {
		t.Fatalf("%+v", ls)
	}
	if p := ParseSSHDPorts("port 2222\nport 22\naddressfamily any\nport 22\n"); len(p) != 2 || p[0] != 2222 || p[1] != 22 {
		t.Fatalf("ports %v", p)
	}
}

func TestStream(t *testing.T) {
	var lines []string
	res, err := ExecRunner{}.Stream(context.Background(), func(l string) { lines = append(lines, l) },
		"sh", "-c", `printf 'a\nb\rc\n'; echo err >&2; printf 'last'`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(lines, "|") != "a|b|c|err|last" || !strings.Contains(res.Stdout, "last") {
		t.Fatalf("lines %q", lines)
	}
}
