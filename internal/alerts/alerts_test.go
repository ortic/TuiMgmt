package alerts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tuimgmt/internal/backup"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

func TestProblems(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	in := Inputs{
		Services: []sys.ServiceState{
			{Unit: "nginx.service", Label: "nginx", Installed: true, Active: "failed"},
			{Unit: "mariadb.service", Label: "MariaDB", Installed: true, Active: "active"},
			{Unit: "postgresql.service", Label: "PostgreSQL", Installed: false, Active: "inactive"},
		},
		Apps: map[string][]supervisor.Status{
			"shop": {{Name: "shop", State: "FATAL"}},
			"blog": {{Name: "blog:blog_00", State: "RUNNING"}, {Name: "blog:blog_01", State: "BACKOFF"}},
			"tool": {{Name: "tool", State: "STOPPED"}},
		},
		DiskTotal: 100, DiskAvail: 5,
		Certs:           []certs.Cert{{Name: "a.ch", Expiry: now.Add(5 * 24 * time.Hour)}, {Name: "b.ch", Expiry: now.Add(60 * 24 * time.Hour)}},
		BackupScheduled: true, Backup: backup.LastRun{When: "2026-12-16 03:31", OK: false},
		Now: now,
	}
	var keys []string
	for _, p := range Problems(in) {
		keys = append(keys, p.Key)
	}
	want := "app:blog:blog_01 app:shop backup cert:a.ch disk:/ service:nginx.service"
	if strings.Join(keys, " ") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(keys, " "), want)
	}
	if len(Problems(Inputs{Now: now, DiskTotal: 100, DiskAvail: 50})) != 0 {
		t.Error("problems on a healthy server")
	}
}

func TestCheckSendsChangesOnly(t *testing.T) {
	var mu sync.Mutex
	var got []string
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]string
		if json.Unmarshal(b, &m) != nil || m["text"] != m["content"] {
			t.Errorf("body %s", b)
		}
		got = append(got, m["text"])
	}))
	defer srv.Close()
	root := t.TempDir()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(root, ""))
	m.Host = "web1"
	ctx := context.Background()
	if _, _, err := m.Check(ctx, nil); err == nil {
		t.Fatal("check without settings")
	}
	if err := m.Set(ctx, Config{URL: srv.URL + "/hook?token=secret", Format: "json"}, "/usr/local/bin/tuimgmt"); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(root, ConfFile)); st.Mode().Perm() != 0o600 {
		t.Errorf("conf mode %v", st.Mode())
	}
	if strings.Contains(strings.Join(r.Calls(), "\n"), "secret") {
		t.Error("token on a command line")
	}
	disk := Problem{"disk:/", "disk / is 95% full"}
	nginx := Problem{"service:nginx.service", "service nginx is failed"}
	steps := [][]Problem{{disk}, {disk}, {disk, nginx}, {nginx}, nil}
	for _, cur := range steps {
		if _, _, err := m.Check(ctx, cur); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"tuimgmt on web1:\n⚠ disk / is 95% full",
		"tuimgmt on web1:\n⚠ service nginx is failed",
		"tuimgmt on web1:\n✓ resolved: disk / is 95% full",
		"tuimgmt on web1:\n✓ resolved: service nginx is failed",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("sent %q", got)
	}
	// a webhook that is down: the change is sent on a later check
	mu.Lock()
	fail = true
	mu.Unlock()
	if _, _, err := m.Check(ctx, []Problem{disk}); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("err %v", err)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	if _, _, err := m.Check(ctx, []Problem{disk}); err != nil || len(got) != 5 {
		t.Errorf("not resent: %v %d", err, len(got))
	}
}

func TestConfigValidate(t *testing.T) {
	for _, bad := range []Config{{URL: "ftp://x/y", Format: "json"}, {URL: "https://", Format: "json"}, {URL: "https://h/x", Format: "xml"}, {URL: "https://h/a b", Format: "text"}} {
		if bad.Validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if (Config{URL: "https://ntfy.sh/topic", Format: "text"}).Host() != "ntfy.sh" {
		t.Error("host")
	}
}
