package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

func TestFstabEntries(t *testing.T) {
	base := "# /etc/fstab\nUUID=abc / ext4 defaults 0 1\n/dev/sdb /mnt/data ext4 defaults,nofail 0 2\n"
	fs := withEntry(base, "/home", Entry("/mnt/data/home", "/home", "/mnt/data"))
	if !strings.HasPrefix(fs, base) {
		t.Fatalf("other lines changed:\n%s", fs)
	}
	if !strings.Contains(fs, "/mnt/data/home /home none bind,nofail,x-systemd.requires-mounts-for=/mnt/data,x-tuimgmt 0 0\n") {
		t.Fatalf("entry missing:\n%s", fs)
	}
	fs = withEntry(fs, "/var/lib/mysql", Entry("/mnt/data/mysql", "/var/lib/mysql", "/mnt/data"))
	fs = withEntry(fs, "/home", Entry("/mnt/other/home", "/home", "/mnt/other")) // replaced, not added
	if strings.Count(fs, " /home ") != 1 || !strings.Contains(fs, "/mnt/other/home /home") {
		t.Fatalf("not replaced:\n%s", fs)
	}
	got := map[string]string{}
	for _, l := range strings.Split(fs, "\n") {
		if src, dst, ok := parseEntry(l); ok {
			got[dst] = src
		}
	}
	if len(got) != 2 || got["/var/lib/mysql"] != "/mnt/data/mysql" {
		t.Fatalf("entries: %v", got)
	}
	if withEntry(withEntry(fs, "/home", ""), "/var/lib/mysql", "") != base {
		t.Fatal("removing the entries doesn't give the original back")
	}
	// someone else's bind mount and a commented line aren't ours
	for _, l := range []string{"/srv/x /home none bind 0 0", "# /a /home none bind,x-tuimgmt 0 0"} {
		if _, _, ok := parseEntry(l); ok {
			t.Errorf("%q taken as ours", l)
		}
	}
}

func TestValidDisk(t *testing.T) {
	for _, d := range []string{"/mnt/data", "/mnt/data/", "/srv/vol-1"} {
		if err := ValidDisk(d); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
	for _, d := range []string{"", "/", "mnt/data", "/mnt/../etc", "/mnt/my data", "/mnt/a,b", "/mnt//data"} {
		if ValidDisk(d) == nil {
			t.Errorf("%q accepted", d)
		}
	}
	if !within("/home/x", "/home") || within("/homes", "/home") || !within("/home", "/home/") {
		t.Error("within")
	}
}

func TestHuman(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1500: "1.5 kB", 2_100_000: "2.1 MB", 246_000_000_000: "246.0 GB"} {
		if got := Human(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

func TestDataDir(t *testing.T) {
	root := t.TempDir()
	f := sys.NewRealFiles(root, "")
	maria, mysql := mariadb.FlavorByKey("mariadb"), mariadb.FlavorByKey("mysql")
	if got := DataDir(f, maria); got != "/var/lib/mysql" {
		t.Fatal(got)
	}
	os.MkdirAll(filepath.Join(root, "var/lib/mariadb"), 0o755)
	if got := DataDir(f, maria); got != "/var/lib/mariadb" {
		t.Fatal(got)
	}
	if got := DataDir(f, mysql); got != "/var/lib/mysql" {
		t.Fatal(got)
	}
	os.MkdirAll(filepath.Join(root, "var/lib/mysql"), 0o755)
	if got := DataDir(f, maria); got != "/var/lib/mysql" {
		t.Fatal(got)
	}
}
