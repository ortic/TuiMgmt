// Package docker is the optional Docker engine for apps that come as an
// image: installing it from the distribution's packages (docker.io), and the
// image operations a deploy needs. Containers aren't managed here: each one
// is a Supervisor program that runs `tuimgmt docker-run <program>` in the
// foreground (see RunArgs), so the Apps screen, logs and alerts treat it
// like any other app.
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"tuimgmt/internal/sys"
)

const (
	// Binary is the docker client of the docker.io package.
	Binary = "/usr/bin/docker"
	// DaemonConf is dockerd's configuration; Install makes published ports
	// default to 127.0.0.1, since Docker's own iptables rules bypass ufw.
	DaemonConf = "/etc/docker/daemon.json"
	Package    = "docker.io"
	Service    = "docker"
	// Prefix starts the names of the containers tuimgmt runs.
	Prefix = "tuimgmt-"
)

// Manager installs Docker and handles images.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Log func(string)
}

// NewManager uses the system's paths.
func NewManager(r sys.Runner, f sys.Files) *Manager { return &Manager{R: r, F: f} }

func (m *Manager) log(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

// Installed tells whether the docker client is there.
func (m *Manager) Installed() bool { return m.F.Exists(Binary) }

// Version is the engine's version, "" when it doesn't answer.
func (m *Manager) Version(ctx context.Context) string {
	res, err := m.R.Query(ctx, "docker", "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// Install installs docker.io (when missing) and makes sure published ports
// bind to 127.0.0.1 unless a container says otherwise. Run again, it only
// repairs the daemon configuration.
func (m *Manager) Install(ctx context.Context) error {
	if !m.Installed() {
		m.log("$ apt-get install -y %s", Package)
		if _, err := m.R.Exec(ctx, "apt-get", "install", "-y", "-q", Package); err != nil {
			return err
		}
	}
	var old []byte
	if m.F.Exists(DaemonConf) {
		b, err := m.F.ReadFile(DaemonConf)
		if err != nil {
			return err
		}
		old = b
	}
	conf, err := daemonConf(old)
	if err != nil {
		return err
	}
	changed, err := m.F.WriteFile(DaemonConf, conf, 0o644)
	if err != nil {
		return err
	}
	if changed {
		m.log("%s: published ports bind to 127.0.0.1 by default (Docker's rules bypass ufw)", DaemonConf)
		if _, err := m.R.Exec(ctx, "systemctl", "restart", Service); err != nil {
			return err
		}
	}
	_, err = m.R.Exec(ctx, "systemctl", "enable", "--now", Service)
	return err
}

// daemonConf adds "ip": "127.0.0.1" to an existing daemon.json and keeps
// everything else in it. An address set by hand stays, but 0.0.0.0 and ::
// (all addresses, the default) are replaced.
func daemonConf(old []byte) ([]byte, error) {
	conf := map[string]any{}
	if len(strings.TrimSpace(string(old))) > 0 {
		if err := json.Unmarshal(old, &conf); err != nil {
			return nil, fmt.Errorf("%s isn't valid JSON: %w", DaemonConf, err)
		}
	}
	if ip, _ := conf["ip"].(string); ip == "" || ip == "0.0.0.0" || ip == "::" {
		conf["ip"] = "127.0.0.1"
	}
	b, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

var imageRe = regexp.MustCompile(`^[a-z0-9]+([._/:@-][A-Za-z0-9_.-]+)*$`)

// ValidImage checks an image reference (ki, ki:latest,
// registry.example.com:5000/team/ki:1.4, ki@sha256:…).
func ValidImage(s string) error {
	if len(s) > 255 || !imageRe.MatchString(s) {
		return fmt.Errorf("image %q: a name like ki:latest or registry.example.com/team/ki:1.4", s)
	}
	return nil
}

// ContainerName is the container of a Supervisor program.
func ContainerName(program string) string { return Prefix + program }

// PrevTag is where a deploy keeps the image the program ran before.
func PrevTag(program string) string { return "tuimgmt/" + program + ":prev" }

// RunArgs are the arguments of `docker run` for a program's container. The
// values of the env keys aren't in them: docker takes them from its own
// environment (-e KEY), so secrets from .env don't show in the process list.
// The container uses the host's network: it reaches the databases on
// 127.0.0.1 and listens on PORT, which ufw keeps closed from outside.
func RunArgs(program, image string, keys []string) []string {
	args := []string{"run", "--rm", "--name", ContainerName(program), "--network", "host", "--init",
		"--log-driver", "none", "--security-opt", "no-new-privileges", "--pull", "never"}
	for _, k := range keys {
		args = append(args, "-e", k)
	}
	return append(args, image)
}

// ImageID is the ID of a local image, "" when there is none.
func (m *Manager) ImageID(ctx context.Context, image string) string {
	res, err := m.R.Query(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// RunningID is the ID of the image a program's container runs, "" when it
// doesn't run. A build may have given the image's name to another one since.
func (m *Manager) RunningID(ctx context.Context, program string) string {
	res, err := m.R.Query(ctx, "docker", "container", "inspect", "--format", "{{.Image}}", ContainerName(program))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// Fetch makes sure an image is on the server. A plain name (ki:new) that is
// there already, built on the server say, is used as it is; everything else
// is pulled, also a name with a registry or owner that was pulled before:
// its tag may have moved on.
func (m *Manager) Fetch(ctx context.Context, image string) error {
	if err := ValidImage(image); err != nil {
		return err
	}
	if !strings.Contains(image, "/") && m.ImageID(ctx, image) != "" {
		m.log("%s is on this server already; not pulled", image)
		return nil
	}
	return m.Pull(ctx, image)
}

// Tag gives src the name dst.
func (m *Manager) Tag(ctx context.Context, src, dst string) error {
	m.log("$ docker tag %s %s", src, dst)
	_, err := m.R.Exec(ctx, "docker", "tag", src, dst)
	return err
}

// Pull fetches an image from its registry.
func (m *Manager) Pull(ctx context.Context, image string) error {
	if err := ValidImage(image); err != nil {
		return err
	}
	m.log("$ docker pull %s", image)
	_, err := m.R.Exec(ctx, "docker", "pull", "--", image)
	return err
}

// Load loads `docker save` output (data, or the file path when data is nil)
// and returns what it loaded: a name, or an image ID when it had none.
func (m *Manager) Load(ctx context.Context, path string, data []byte) (string, error) {
	var res sys.Result
	var err error
	if data != nil {
		m.log("$ docker load < stdin (%d bytes)", len(data))
		res, err = m.R.ExecStdin(ctx, string(data), "docker", "load")
	} else {
		m.log("$ docker load -i %s", path)
		res, err = m.R.Exec(ctx, "docker", "load", "-i", path)
	}
	if err != nil {
		return "", err
	}
	return loaded(res.Stdout)
}

// loaded reads `docker load`'s output: "Loaded image: ki:latest" or
// "Loaded image ID: sha256:…". One image per deploy.
func loaded(out string) (string, error) {
	var got []string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Loaded image ID: "); ok {
			got = append(got, v)
		} else if v, ok := strings.CutPrefix(line, "Loaded image: "); ok {
			got = append(got, v)
		}
	}
	switch len(got) {
	case 0:
		return "", errors.New("docker load didn't load an image")
	case 1:
		return got[0], nil
	}
	return "", fmt.Errorf("the archive holds %d images (%s); deploy one: docker save <image>", len(got), strings.Join(got, ", "))
}

// RemoveContainer removes a program's container, if one was left (after a
// KILL the container can outlive its docker client).
func (m *Manager) RemoveContainer(ctx context.Context, program string) {
	_, _ = m.R.Exec(ctx, "docker", "rm", "-f", ContainerName(program))
}
