package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

func fixture(t *testing.T) (*Manager, *sys.FakeRunner, string) {
	t.Helper()
	root := t.TempDir()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	f := sys.NewRealFiles(root, "")
	m := NewManager(r, f, mariadb.NewManager(r, f))
	return m, r, root
}

func mkBackup(root, domain, stamp string, db bool) {
	d := filepath.Join(root, Root, domain, stamp)
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, FilesName), []byte("12345"), 0o600)
	if db {
		os.WriteFile(filepath.Join(d, DBName), []byte("123"), 0o600)
	}
}

func TestRunListPrune(t *testing.T) {
	m, r, root := fixture(t)
	m.Now = func() time.Time { return time.Date(2026, 12, 16, 3, 30, 0, 0, time.Local) }
	for _, st := range []string{"20261210-033000", "20261211-033000", "20261212-033000"} {
		mkBackup(root, "shop.ch", st, true)
	}
	s := sites.Site{Domain: "shop.ch", User: "shop", Type: sites.Proxy, DB: "shop_ch", Managed: true}
	b, err := m.Run(context.Background(), s, 2)
	if err != nil || b.Stamp != "20261216-033000" {
		t.Fatalf("%+v %v", b, err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, want := range []string{
		"mv -T -- /var/backups/tuimgmt/sites/shop.ch/20261216-033000.partial /var/backups/tuimgmt/sites/shop.ch/20261216-033000",
		"backup shop /home/shop/htdocs shop.ch /var/backups/tuimgmt/sites/shop.ch/20261216-033000.partial/files.tar.gz",
		`"$3" --single-transaction --routines --triggers --events -- "$1" | gzip > "$2"' backup shop_ch`,
		"files.tar.gz",
		"rm -rf -- /var/backups/tuimgmt/sites/shop.ch/20261210-033000",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "rm -rf -- /var/backups/tuimgmt/sites/shop.ch/20261211") {
		t.Error("pruned too many")
	}
	bs, _ := m.List("shop.ch")
	if len(bs) != 3 || bs[0].Stamp != "20261212-033000" || bs[0].Size != 8 || bs[0].DB == "" {
		t.Errorf("list: %+v", bs)
	}
	// a backup of the same second isn't overwritten
	mkBackup(root, "shop.ch", "20261216-033000", false)
	if _, err := m.Run(context.Background(), s, 9); err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Errorf("same second: %v", err)
	}
	os.RemoveAll(filepath.Join(root, Root, "shop.ch", "20261216-033000"))
	if _, err := m.List("../etc"); err == nil {
		t.Error("bad name accepted")
	}
	// a failing tar leaves no half backup
	r.On(sys.CommandLine("sh", "-c", tarScript,
		"backup", "shop", "/home/shop/htdocs", "shop.ch", "/var/backups/tuimgmt/sites/shop.ch/20261216-033000.partial/files.tar.gz"), sys.Result{ExitCode: 1})
	if _, err := m.Run(context.Background(), s, 2); err == nil || !strings.Contains(strings.Join(r.Calls(), "\n"), "rm -rf -- /var/backups/tuimgmt/sites/shop.ch/20261216-033000") {
		t.Errorf("failed tar: %v", err)
	}
}

func TestRestoreAndSchedule(t *testing.T) {
	m, r, root := fixture(t)
	mkBackup(root, "shop.ch", "20261212-033000", true)
	s := sites.Site{Domain: "shop.ch", User: "shop", Type: sites.Proxy, DB: "shop_ch", Managed: true}
	b, err := m.Get("shop.ch", "20261212-033000")
	if err != nil {
		t.Fatal(err)
	}
	dest, err := m.RestoreFiles(context.Background(), s, b, true)
	if err != nil || dest != "/home/shop/htdocs/shop.ch" {
		t.Fatalf("%s %v", dest, err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, want := range []string{"restore shop /home/shop/htdocs/shop.ch.restored-20261212-033000 /var/backups/tuimgmt/sites/shop.ch/20261212-033000/files.tar.gz shop.ch",
		"runuser -u shop -- sh -c", "mv -T"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if err := m.RestoreDB(context.Background(), s, b); err != nil || !strings.Contains(strings.Join(r.Calls(), "\n"), `mariadb --sandbox "$2"`) {
		t.Errorf("db: %v", err)
	}
	if err := m.Schedule(context.Background(), true, "/usr/local/bin/tuimgmt", 5); err != nil || !m.Scheduled() {
		t.Fatal(err)
	}
	u, _ := os.ReadFile(filepath.Join(root, ServiceFile))
	if !strings.Contains(string(u), "ExecStart=/usr/local/bin/tuimgmt backup run --all --keep 5") {
		t.Errorf("unit:\n%s", u)
	}
	if err := m.Schedule(context.Background(), false, "", 0); err != nil || m.Scheduled() {
		t.Errorf("off: %v", err)
	}
}

func TestRestoreToOtherSite(t *testing.T) {
	m, r, root := fixture(t)
	mkBackup(root, "shop.ch", "20261212-033000", true)
	stage := sites.Site{Domain: "stage.shop.ch", User: "stage", Type: sites.Proxy, DB: "stage_shop_ch", Managed: true}
	b, err := m.Get("shop.ch", "20261212-033000")
	if err != nil {
		t.Fatal(err)
	}
	dest, err := m.RestoreFiles(context.Background(), stage, b, false)
	if err != nil || dest != "/home/stage/htdocs/stage.shop.ch.restored-20261212-033000" {
		t.Fatalf("%s %v", dest, err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, want := range []string{
		// unpacked as the target's user, the archive's folder is the backup's site
		"restore stage /home/stage/htdocs/stage.shop.ch.restored-20261212-033000 /var/backups/tuimgmt/sites/shop.ch/20261212-033000/files.tar.gz shop.ch",
		// the target keeps its own .env
		".env.from-$2", "/home/stage/htdocs/stage.shop.ch.restored-20261212-033000 shop.ch /home/stage/htdocs/stage.shop.ch",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if err := m.RestoreDB(context.Background(), stage, b); err != nil {
		t.Fatal(err)
	}
	if calls := strings.Join(r.Calls(), "\n"); !strings.Contains(calls, "sed -E") || !strings.Contains(calls, "DEFINER=`stage_shop_ch`@`localhost`") {
		t.Errorf("definers not rewritten:\n%s", calls)
	}
	// wrong kinds and a site without a folder
	if err := m.RestoreDB(context.Background(), sites.Site{Domain: "pg.ch", User: "pg", PG: "pg_ch", Managed: true}, b); err == nil {
		t.Error("MariaDB dump into a PostgreSQL site")
	}
	if _, err := m.RestoreFiles(context.Background(), sites.Site{Domain: "r.ch", Type: sites.Redirect, Managed: true}, b, false); err == nil {
		t.Error("files into a redirect")
	}
}

func TestIncompleteBackups(t *testing.T) {
	m, r, root := fixture(t)
	m.Now = func() time.Time { return time.Date(2026, 12, 16, 3, 30, 0, 0, time.Local) }
	mkBackup(root, "shop.ch", "20261210-033000", true)
	mkBackup(root, "shop.ch", "20261211-033000.partial", false)
	mkBackup(root, "shop.ch", "20261216-030000.partial", false) // may be running
	if bs, _ := m.List("shop.ch"); len(bs) != 1 {
		t.Errorf("a partial backup is listed: %+v", bs)
	}
	if err := m.Prune(context.Background(), "shop.ch", 1); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	if !strings.Contains(calls, "20261211-033000.partial") || strings.Contains(calls, "20261216") || strings.Contains(calls, "20261210") {
		t.Errorf("pruned:\n%s", calls)
	}
}
