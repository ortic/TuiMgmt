package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestValidImage(t *testing.T) {
	for _, ok := range []string{"ki", "ki:latest", "registry.example.com:5000/team/ki:1.4", "ghcr.io/o/ki@sha256:abc123", "a_b/c-d:v1.2"} {
		if err := ValidImage(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-v", "--privileged", "Ki", "ki latest", "ki;rm", "ki\n", "/ki", "ki:"} {
		if ValidImage(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDaemonConf(t *testing.T) {
	b, err := daemonConf(nil)
	if err != nil || !strings.Contains(string(b), `"ip": "127.0.0.1"`) {
		t.Fatalf("%s %v", b, err)
	}
	b, _ = daemonConf([]byte(`{"log-driver":"journald","ip":"0.0.0.0"}`))
	if !strings.Contains(string(b), `"ip": "127.0.0.1"`) || !strings.Contains(string(b), `"log-driver": "journald"`) {
		t.Fatalf("merge: %s", b)
	}
	b, _ = daemonConf([]byte(`{"ip":"10.0.0.5"}`))
	if !strings.Contains(string(b), `"ip": "10.0.0.5"`) {
		t.Fatalf("an address set by hand stays: %s", b)
	}
	if _, err := daemonConf([]byte(`{`)); err == nil {
		t.Fatal("broken JSON accepted")
	}
}

func TestRunArgs(t *testing.T) {
	got := strings.Join(RunArgs("ki-example-com", "ki:latest", []string{"PORT", "DATABASE_URL"}), " ")
	want := "run --rm --name tuimgmt-ki-example-com --network host --init --log-driver none --security-opt no-new-privileges --pull never -e PORT -e DATABASE_URL ki:latest"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestLoaded(t *testing.T) {
	if s, err := loaded("Loaded image: ki:latest\n"); err != nil || s != "ki:latest" {
		t.Fatal(s, err)
	}
	if s, err := loaded("Loaded image ID: sha256:abc\n"); err != nil || s != "sha256:abc" {
		t.Fatal(s, err)
	}
	if _, err := loaded(""); err == nil {
		t.Fatal("nothing loaded accepted")
	}
	if _, err := loaded("Loaded image: a:1\nLoaded image: b:1\n"); err == nil {
		t.Fatal("two images accepted")
	}
}

func TestInstall(t *testing.T) {
	root := t.TempDir()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := NewManager(f, sys.NewRealFiles(root, ""))
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	for _, want := range []string{"apt-get install -y -q docker.io", "systemctl restart docker", "systemctl enable --now docker"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q:\n%s", want, calls)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, DaemonConf)); !strings.Contains(string(b), "127.0.0.1") {
		t.Fatalf("daemon.json: %s", b)
	}
}
