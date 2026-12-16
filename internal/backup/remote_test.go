package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRemote(t *testing.T) {
	r, err := ParseRemote("bkp@backup.example.com:/srv/backups/web1/", 2222)
	if err != nil || r.User != "bkp" || r.Host != "backup.example.com" || r.Path != "/srv/backups/web1" || r.port() != 2222 {
		t.Fatalf("%+v %v", r, err)
	}
	if r6, err := ParseRemote("b@[2001:db8::1]:/x", 0); err != nil || r6.String() != "b@[2001:db8::1]:/x" || r6.port() != 22 {
		t.Errorf("ipv6: %+v %v", r6, err)
	}
	for _, bad := range []string{"", "host:/x", "b@host:relative", "b@-oProxyCommand=x:/x", "b@host:/x y", "b@host:/a/../etc", "b@host:/x';id;'", "-b@host:/x"} {
		if _, err := ParseRemote(bad, 0); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := ParseRemote("b@h:/x", 70000); err == nil {
		t.Error("bad port accepted")
	}
}

func TestSync(t *testing.T) {
	m, r, root := fixture(t)
	os.MkdirAll(filepath.Join(root, "/root/.ssh"), 0o700)
	os.WriteFile(filepath.Join(root, KeyFile+".pub"), []byte("ssh-ed25519 AAAA x\n"), 0o644)
	os.WriteFile(filepath.Join(root, KeyFile), []byte("k"), 0o600)
	mkBackup(root, "shop.ch", "20261216-033000", false)
	rm, _ := ParseRemote("bkp@backup.example.com:/srv/web1", 2222)
	if err := m.Sync(context.Background(), rm); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, want := range []string{
		"ssh -i /root/.ssh/tuimgmt_backup -p 2222 -o BatchMode=yes",
		"-- bkp@backup.example.com 'mkdir -p -- '\\''/srv/web1'\\''",
		"rsync -a --delete --protect-args -e 'ssh -i /root/.ssh/tuimgmt_backup -p 2222",
		"-- /var/backups/tuimgmt/sites/ bkp@backup.example.com:/srv/web1/",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "ssh-keygen") {
		t.Error("made a key although there is one")
	}
}
