package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/docker"
	"tuimgmt/internal/sys"
)

// fakeDocker keeps image names → IDs, so tags made by a deploy show in
// later inspects; everything else goes to the FakeRunner.
type fakeDocker struct {
	*sys.FakeRunner
	images  map[string]string
	running string // image ID of the container
}

func (d *fakeDocker) id(ref string) string {
	if strings.HasPrefix(ref, "sha256:") {
		return ref
	}
	return d.images[ref]
}

func (d *fakeDocker) Query(ctx context.Context, name string, args ...string) (sys.Result, error) {
	if name == "docker" && len(args) == 5 && args[0] == "image" {
		if id := d.id(args[4]); id != "" {
			return sys.Result{Stdout: id + "\n"}, nil
		}
		return sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: "docker image inspect", Result: sys.Result{ExitCode: 1}}
	}
	if name == "docker" && len(args) == 5 && args[0] == "container" {
		return sys.Result{Stdout: d.running + "\n"}, nil
	}
	return d.FakeRunner.Query(ctx, name, args...)
}

func (d *fakeDocker) Exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	if name == "docker" && len(args) == 3 && args[0] == "tag" {
		d.images[args[2]] = d.id(args[1])
	}
	if name == "docker" && len(args) == 3 && args[0] == "pull" {
		d.images[args[2]] = "sha256:pulled"
	}
	return d.FakeRunner.Exec(ctx, name, args...)
}

func (d *fakeDocker) ExecStdin(ctx context.Context, stdin, name string, args ...string) (sys.Result, error) {
	if name == "docker" && len(args) == 1 && args[0] == "load" {
		d.images["ki:latest"] = "sha256:new"
		_, _ = d.FakeRunner.ExecStdin(ctx, stdin, name, args...)
		return sys.Result{Stdout: "Loaded image: ki:latest\n"}, nil
	}
	return d.FakeRunner.ExecStdin(ctx, stdin, name, args...)
}

func dockerEnv(t *testing.T, healthy bool, images map[string]string) (*Manager, *fakeDocker, Program, string) {
	t.Helper()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc/supervisor/conf.d"), 0o755)
	os.MkdirAll(filepath.Join(root, "home/ki/htdocs/ki.example.com"), 0o755)
	os.WriteFile(filepath.Join(root, "home/ki/htdocs/ki.example.com/.env"), []byte("DATABASE_URL=postgres://ki:secret@127.0.0.1:5432/ki\n"), 0o600)
	f := &fakeDocker{FakeRunner: &sys.FakeRunner{}, images: images}
	f.Default(sys.Result{})
	f.On("supervisorctl -c /etc/supervisor/supervisord.conf status", sys.Result{Stdout: "ki-example-com RUNNING pid 1, uptime 0:00:03\n"})
	m := &Manager{R: f, F: sys.NewRealFiles(root, ""), Dir: "/etc/supervisor/conf.d", Wait: time.Second,
		HTTPGet: func(context.Context, string) (int, error) {
			if healthy {
				return 200, nil
			}
			return 502, nil
		}}
	p := Program{Name: "ki-example-com", Command: "/usr/local/bin/tuimgmt docker-run ki-example-com", Directory: "/home/ki/htdocs/ki.example.com/app",
		User: "ki", Site: "ki.example.com", Port: 8791, Health: "/", EnvFile: "/home/ki/htdocs/ki.example.com/.env", Managed: true, Kind: "docker", Image: "ki:latest"}
	if _, err := m.Apply(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return m, f, p, root
}

func TestDockerConf(t *testing.T) {
	m, _, p, root := dockerEnv(t, true, map[string]string{})
	b, err := os.ReadFile(filepath.Join(root, "etc/supervisor/conf.d/ki-example-com.conf"))
	if err != nil {
		t.Fatal(err)
	}
	conf := string(b)
	for _, want := range []string{"user=root\n", "autostart=false\n", `"image":"ki:latest"`, "command=/usr/local/bin/tuimgmt docker-run ki-example-com\n"} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "secret") || strings.Contains(conf, "environment=") {
		t.Errorf(".env values don't belong in the conf:\n%s", conf)
	}
	env, err := m.Environment(p)
	if err != nil || len(env) != 2 || env[0] != [2]string{"PORT", "8791"} || env[1][0] != "DATABASE_URL" {
		t.Fatalf("container env (no HOME/USER): %v %v", env, err)
	}
	if got, ok := m.Get("ki-example-com"); !ok || got.Image != "ki:latest" || got.User != "ki" {
		t.Fatalf("parsed back: %+v", got)
	}
	if err := (Program{Name: "a", Command: "/a", User: "u", Image: "-x"}).Validate(); err == nil {
		t.Error("bad image accepted")
	}
}

func TestDockerDeployAndRollback(t *testing.T) {
	m, f, p, root := dockerEnv(t, true, map[string]string{"ki:latest": "sha256:old"})
	if b, _ := os.ReadFile(filepath.Join(root, "etc/supervisor/conf.d/ki-example-com.conf")); !strings.Contains(string(b), "autostart=true\n") {
		t.Fatalf("image is there: autostart\n%s", b)
	}
	ctx := context.Background()
	if err := m.DeployData(ctx, p, []byte("tar")); err != nil {
		t.Fatal(err)
	}
	if f.images[docker.PrevTag(p.Name)] != "sha256:old" || f.images["ki:latest"] != "sha256:new" {
		t.Fatalf("after deploy: %v", f.images)
	}
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "supervisorctl -c /etc/supervisor/supervisord.conf restart 'ki-example-com:*'") {
		t.Fatalf("not restarted:\n%s", strings.Join(f.Calls(), "\n"))
	}
	if err := m.Rollback(ctx, p); err != nil {
		t.Fatal(err)
	}
	if f.images["ki:latest"] != "sha256:old" || f.images[docker.PrevTag(p.Name)] != "sha256:new" {
		t.Fatalf("after rollback: %v", f.images)
	}
	if err := m.Deploy(ctx, p, "registry.example.com/ki:1.4"); err != nil {
		t.Fatal(err)
	}
	if f.images["ki:latest"] != "sha256:pulled" || f.images[docker.PrevTag(p.Name)] != "sha256:old" {
		t.Fatalf("after pull: %v", f.images)
	}
	if err := m.Deploy(ctx, p, "/nope.tar"); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := m.Remove(ctx, p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "docker rm -f tuimgmt-ki-example-com") {
		t.Fatal("container not removed")
	}
}

func TestDockerDeployFailsBack(t *testing.T) {
	m, f, p, _ := dockerEnv(t, false, map[string]string{"ki:latest": "sha256:old", "tuimgmt/ki-example-com:prev": "sha256:older"})
	err := m.DeployData(context.Background(), p, []byte("tar"))
	if err == nil || !strings.Contains(err.Error(), "rolled back to the previous image") {
		t.Fatalf("want rollback, got %v", err)
	}
	if f.images["ki:latest"] != "sha256:old" || f.images["tuimgmt/ki-example-com:prev"] != "sha256:older" {
		t.Fatalf("old images not back: %v", f.images)
	}
	m2, _, p2, _ := dockerEnv(t, false, map[string]string{})
	if err := m2.Rollback(context.Background(), p2); err == nil || !strings.Contains(err.Error(), "no previous image") {
		t.Fatalf("rollback without previous: %v", err)
	}
}

func TestDockerDeployLocalImage(t *testing.T) {
	ctx := context.Background()
	prev := "tuimgmt/ki-example-com:prev"
	for _, healthy := range []bool{true, false} {
		// docker build -t ki . has moved the name; the old image still runs
		m, f, p, _ := dockerEnv(t, healthy, map[string]string{"ki:latest": "sha256:built"})
		f.running = "sha256:old"
		err := m.Deploy(ctx, p, "ki:latest")
		if strings.Contains(strings.Join(f.Calls(), "\n"), "docker pull") {
			t.Fatal("a local image was pulled")
		}
		if healthy && (err != nil || f.images["ki:latest"] != "sha256:built" || f.images[prev] != "sha256:old") {
			t.Fatalf("%v %v", err, f.images)
		}
		if !healthy && (err == nil || f.images["ki:latest"] != "sha256:old") {
			t.Fatalf("not rolled back to what ran: %v %v", err, f.images)
		}
	}
	// a registry's tag may have moved on: pulled although it is here
	m, f, p, _ := dockerEnv(t, true, map[string]string{"ghcr.io/o/ki:latest": "sha256:stale"})
	if err := m.Deploy(ctx, p, "ghcr.io/o/ki:latest"); err != nil || f.images["ki:latest"] != "sha256:pulled" {
		t.Fatalf("%v %v", err, f.images)
	}
}
