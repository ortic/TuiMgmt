// Package supervisor manages Supervisor programs: the apps (usually Rust
// binaries) behind the sites.
package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/docker"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

const (
	header   = "# Managed by tuimgmt. Changes made by hand are overwritten.\n"
	metaLine = "# tuimgmt-app: "
	// LogDir is where the programs' stdout and stderr go.
	LogDir = "/var/log/supervisor"
)

// Program is one Supervisor program.
type Program struct {
	Name      string `json:"name"`
	Command   string `json:"command"`
	Directory string `json:"directory"`
	User      string `json:"user"`
	Numprocs  int    `json:"numprocs,omitempty"`
	Site      string `json:"site,omitempty"`      // domain of the site it serves
	Port      int    `json:"port,omitempty"`      // given to the app as PORT
	Health    string `json:"health,omitempty"`    // path checked after a deploy
	Binary    string `json:"binary,omitempty"`    // the file a deploy replaces
	EnvFile   string `json:"env_file,omitempty"`  // KEY=value file put into the environment
	Requires  string `json:"requires,omitempty"`  // starts only once this file is there (e.g. server.js)
	StopWait  int    `json:"stop_wait,omitempty"` // seconds a stop waits before KILL; 0: 15
	Kind      string `json:"kind,omitempty"`      // preset it was made with: rust, node, queue, docker, ""
	// Image is the Docker image of a container app (Kind docker): Command
	// is then `tuimgmt docker-run <name>`, which supervisord runs as root
	// (the docker socket is root's); User is the site's, whose .env it gets.
	Image string `json:"image,omitempty"`

	Managed bool   `json:"-"` // written by tuimgmt
	Conf    string `json:"-"` // path of the .conf file
}

// Needs is the file that must be there before the program starts.
func (p Program) Needs() string {
	if p.Binary != "" {
		return p.Binary
	}
	return p.Requires
}

// OutLog and ErrLog are the program's log files.
func (p Program) OutLog() string { return path.Join(LogDir, p.Name+".out.log") }
func (p Program) ErrLog() string { return path.Join(LogDir, p.Name+".err.log") }

// Validate checks the fields that go into the config file.
func (p Program) Validate() error {
	if err := validate.Program(p.Name); err != nil {
		return err
	}
	if err := validate.User(p.User); err != nil {
		return err
	}
	if strings.TrimSpace(p.Command) == "" {
		return errors.New("command is empty")
	}
	for _, s := range []string{p.Command, p.Directory, p.Health, p.Binary, p.EnvFile, p.Requires} {
		if err := validate.OneLine(s); err != nil {
			return err
		}
	}
	if p.Directory != "" && !path.IsAbs(p.Directory) {
		return errors.New("directory must be an absolute path")
	}
	if p.Port != 0 {
		if err := validate.Port(p.Port); err != nil {
			return err
		}
	}
	if p.Image != "" {
		if err := docker.ValidImage(p.Image); err != nil {
			return err
		}
		if p.Numprocs > 1 {
			return errors.New("a container app runs as one process")
		}
	}
	if p.Numprocs < 0 || p.Numprocs > 32 {
		return errors.New("numprocs must be between 1 and 32")
	}
	if p.Numprocs > 1 && p.Port != 0 {
		return errors.New("an app with a port runs as one process")
	}
	if p.StopWait < 0 || p.StopWait > 86400 {
		return errors.New("stop wait must be between 1 and 86400 seconds")
	}
	return nil
}

var inlineComment = regexp.MustCompile(`([ \t])([;#])`)

// escape makes a value safe for supervisord's config: % is Python's
// expansion, and a ; or # after a space would start a comment, even within
// quotes. An expansion to nothing in between prevents that.
func escape(s string) string {
	return inlineComment.ReplaceAllString(strings.ReplaceAll(s, "%", "%%"), "$1%(program_name).0s$2")
}

// envValue quotes a value for environment=. Supervisor knows no escapes
// there: it reads up to the next quote of the same kind, keeps backslashes
// as they are and strips all quotes at both ends. The few values that can't
// be written that way are refused instead of reaching the app changed.
func envValue(v string) (string, error) {
	if strings.Trim(v, `'"`) != v {
		return "", errors.New("a value that itself starts or ends with a quote can't be passed on by Supervisor")
	}
	q := `"`
	if strings.Contains(v, q) {
		q = "'"
		if strings.Contains(v, q) {
			return "", errors.New("a value with both ' and \" can't be passed on by Supervisor")
		}
	}
	return q + escape(v) + q, nil
}

// Render builds the .conf file. env is the program's environment;
// autostart is false while the binary isn't there yet.
func Render(p Program, env [][2]string, autostart bool) ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	meta, _ := json.Marshal(p)
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("# Change it with tuimgmt, not here: sudo tuimgmt app edit " + p.Name + " (how: sudo tuimgmt help guide).\n")
	b.WriteString(metaLine + string(meta) + "\n")
	fmt.Fprintf(&b, "[program:%s]\n", p.Name)
	fmt.Fprintf(&b, "command=%s\n", escape(p.Command))
	if p.Directory != "" {
		fmt.Fprintf(&b, "directory=%s\n", escape(p.Directory))
	}
	runAs := p.User
	if p.Image != "" {
		runAs = "root" // docker-run reads .env as p.User and talks to dockerd
	}
	fmt.Fprintf(&b, "user=%s\n", runAs)
	if p.Numprocs > 1 {
		fmt.Fprintf(&b, "numprocs=%d\nprocess_name=%%(program_name)s_%%(process_num)02d\n", p.Numprocs)
	}
	fmt.Fprintf(&b, "autostart=%t\n", autostart)
	b.WriteString(`autorestart=true
startsecs=2
startretries=3
stopsignal=TERM
`)
	stop := p.StopWait
	if stop == 0 {
		stop = 15
	}
	fmt.Fprintf(&b, "stopwaitsecs=%d\nstopasgroup=true\nkillasgroup=true\n", stop)
	fmt.Fprintf(&b, "stdout_logfile=%s\nstdout_logfile_maxbytes=10MB\nstdout_logfile_backups=5\n", p.OutLog())
	fmt.Fprintf(&b, "stderr_logfile=%s\nstderr_logfile_maxbytes=10MB\nstderr_logfile_backups=5\n", p.ErrLog())
	if len(env) > 0 {
		parts := make([]string, 0, len(env))
		for _, kv := range env {
			if err := validate.EnvKey(kv[0]); err != nil {
				return nil, err
			}
			if err := validate.OneLine(kv[1]); err != nil {
				return nil, fmt.Errorf("%s: %w", kv[0], err)
			}
			v, err := envValue(kv[1])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", kv[0], err)
			}
			parts = append(parts, kv[0]+"="+v)
		}
		b.WriteString("environment=" + strings.Join(parts, ",") + "\n")
	}
	return []byte(b.String()), nil
}

// ParseEnvFile reads KEY=value lines (# comments, optional export and quotes).
func ParseEnvFile(s string) ([][2]string, error) {
	var out [][2]string
	sc := bufio.NewScanner(strings.NewReader(s))
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf(".env line %d: no '='", n)
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if err := validate.EnvKey(k); err != nil {
			return nil, fmt.Errorf(".env line %d: %w", n, err)
		}
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			if v[0] == '"' {
				if uq, err := strconv.Unquote(v); err == nil {
					v = uq
				} else {
					v = v[1 : len(v)-1]
				}
			} else {
				v = v[1 : len(v)-1]
			}
		}
		out = append(out, [2]string{k, v})
	}
	return out, nil
}

// ParseConf reads the programs of one .conf file.
func ParseConf(confPath, s string) []Program {
	var out []Program
	for line := range strings.SplitSeq(s, "\n") {
		if j, ok := strings.CutPrefix(line, metaLine); ok {
			var p Program
			if json.Unmarshal([]byte(j), &p) == nil && p.Name != "" {
				p.Managed, p.Conf = true, confPath
				return []Program{p}
			}
		}
	}
	var cur *Program
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if n, ok := strings.CutPrefix(line, "[program:"); ok {
			out = append(out, Program{Name: strings.TrimSuffix(n, "]"), Conf: confPath})
			cur = &out[len(out)-1]
			continue
		}
		if strings.HasPrefix(line, "[") {
			cur = nil
			continue
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "command":
			cur.Command = strings.TrimSpace(v)
		case "user":
			cur.User = strings.TrimSpace(v)
		case "directory":
			cur.Directory = strings.TrimSpace(v)
		}
	}
	return out
}

// Status is one process as `supervisorctl status` reports it.
type Status struct {
	Name   string // group:process or name
	Group  string
	State  string // RUNNING, STOPPED, STARTING, BACKOFF, FATAL, EXITED, ...
	PID    int
	Uptime string
	Detail string
}

// ParseStatus parses `supervisorctl status`.
func ParseStatus(s string) []Status {
	var out []Status
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		st := Status{Name: f[0], State: f[1]}
		st.Group, _, _ = strings.Cut(f[0], ":")
		rest := strings.TrimSpace(strings.Join(f[2:], " "))
		if r, ok := strings.CutPrefix(rest, "pid "); ok {
			pid, up, _ := strings.Cut(r, ",")
			st.PID, _ = strconv.Atoi(strings.TrimSpace(pid))
			st.Uptime = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(up), "uptime"))
		} else {
			st.Detail = rest
		}
		out = append(out, st)
	}
	return out
}

// Manager reads and changes the programs.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Dir string // /etc/supervisor/conf.d
	Log func(string)
	// HTTPGet checks the health URL after a deploy; nil uses net/http.
	HTTPGet func(ctx context.Context, url string) (int, error)
	// Wait is how long a deploy waits for RUNNING and a healthy answer.
	Wait   time.Duration
	DryRun bool
}

// NewManager uses the Debian paths.
func NewManager(r sys.Runner, f sys.Files, dryRun bool) *Manager {
	return &Manager{R: r, F: f, Dir: "/etc/supervisor/conf.d", Wait: 20 * time.Second, DryRun: dryRun}
}

func (m *Manager) log(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

// MainConf is the distribution's supervisord.conf. supervisorctl is always
// pointed at it: without -c it reads /etc/supervisord.conf first, which
// another panel may have left with another socket (RunCloud did).
const MainConf = "/etc/supervisor/supervisord.conf"

// ErrNotInstalled is returned when the server has no supervisorctl.
var ErrNotInstalled = errors.New("no supervisorctl: Supervisor isn't installed on this server; install it with: sudo apt install supervisor")

// notInstalled turns "supervisorctl not found" into ErrNotInstalled.
func notInstalled(err error) error {
	if errors.Is(err, exec.ErrNotFound) {
		return ErrNotInstalled
	}
	return err
}

// ctl runs supervisorctl with MainConf.
func (m *Manager) ctl(ctx context.Context, args ...string) (sys.Result, error) {
	res, err := m.exec(ctx, "supervisorctl", append([]string{"-c", MainConf}, args...)...)
	return res, notInstalled(err)
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	m.log("$ %s", sys.CommandLine(name, args...))
	res, err := m.R.Exec(ctx, name, args...)
	if out := strings.TrimSpace(res.Stdout + res.Stderr); out != "" && err == nil {
		m.log("  %s", out)
	}
	return res, err
}

// ConfPath is where a program's config goes.
func (m *Manager) ConfPath(name string) string { return path.Join(m.Dir, name+".conf") }

// List reads all programs in conf.d.
func (m *Manager) List() ([]Program, error) {
	names, err := m.F.ReadDir(m.Dir)
	if err != nil {
		return nil, err
	}
	var out []Program
	for _, n := range names {
		if !strings.HasSuffix(n, ".conf") {
			continue
		}
		p := path.Join(m.Dir, n)
		b, err := m.F.ReadFile(p)
		if err != nil {
			continue
		}
		out = append(out, ParseConf(p, string(b))...)
	}
	slices.SortFunc(out, func(a, b Program) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Get finds one program.
func (m *Manager) Get(name string) (Program, bool) {
	ps, _ := m.List()
	for _, p := range ps {
		if p.Name == name {
			return p, true
		}
	}
	return Program{}, false
}

// Status asks supervisord; the result is keyed by program (group) name.
func (m *Manager) Status(ctx context.Context) (map[string][]Status, error) {
	res, err := m.R.Query(ctx, "supervisorctl", "-c", MainConf, "status")
	var ee *sys.ExitError
	// Exit code 3: some program isn't running, the output is fine.
	if err != nil && !(errors.As(err, &ee) && ee.Result.ExitCode == 3) {
		return nil, notInstalled(err)
	}
	out := map[string][]Status{}
	for _, s := range ParseStatus(res.Stdout) {
		out[s.Group] = append(out[s.Group], s)
	}
	return out, nil
}

// Environment is what the app gets: PORT, HOME and USER (not for a
// container, which has its own), plus the env file read as the user.
func (m *Manager) Environment(p Program) ([][2]string, error) {
	var env [][2]string
	if p.Port > 0 {
		env = append(env, [2]string{"PORT", strconv.Itoa(p.Port)})
	}
	if p.Image == "" {
		env = append(env, [2]string{"HOME", "/home/" + p.User}, [2]string{"USER", p.User})
	}
	if p.EnvFile != "" {
		read := m.F.ReadFile
		if uf, ok := m.F.(sys.UserFileReader); ok && p.User != "" {
			read = func(f string) ([]byte, error) { return uf.ReadUserFile(f, p.User) }
		}
		b, err := read(p.EnvFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			fileEnv, err := ParseEnvFile(string(b))
			if err != nil {
				return nil, err
			}
			for _, kv := range fileEnv {
				env = slices.DeleteFunc(env, func(e [2]string) bool { return e[0] == kv[0] })
				env = append(env, kv)
			}
		}
	}
	return env, nil
}

// Apply writes the program's config and tells supervisord. A program whose
// config changed is restarted; a new one is started (if its binary is there).
// It returns whether the config changed.
func (m *Manager) Apply(ctx context.Context, p Program) (bool, error) {
	env, err := m.Environment(p)
	if err != nil {
		return false, err
	}
	need := p.Needs()
	autostart := need == "" || m.F.Exists(need)
	if p.Image != "" {
		// docker-run reads the environment itself when the container starts:
		// it isn't kept in the config.
		env = nil
		autostart = m.docker().ImageID(ctx, p.Image) != ""
	}
	conf, err := Render(p, env, autostart)
	if err != nil {
		return false, err
	}
	tx := sys.NewTxn(m.F)
	// mode 600: the environment may hold secrets from .env.
	changed, err := tx.WriteFile(m.ConfPath(p.Name), conf, 0o600)
	if err != nil || !changed {
		return false, err
	}
	if _, err := m.ctl(ctx, "reread"); err != nil {
		return true, errors.Join(err, tx.Rollback())
	}
	if _, err := m.ctl(ctx, "update", p.Name); err != nil {
		return true, err
	}
	if !autostart {
		if p.Image != "" {
			m.log("image %s isn't on this server yet; the app starts after the first deploy", p.Image)
		} else if p.Binary != "" {
			m.log("%s isn't there yet; the app starts after the first deploy", need)
		} else {
			m.log("%s isn't there yet; start the app once it is", need)
		}
	}
	return true, nil
}

// Control starts, stops or restarts a program (all of its processes).
func (m *Manager) Control(ctx context.Context, action, name string) error {
	if !slices.Contains([]string{"start", "stop", "restart"}, action) {
		return fmt.Errorf("unknown action %q", action)
	}
	if err := validate.Program(name); err != nil {
		return err
	}
	if p, ok := m.Get(name); ok && p.Managed && action != "stop" && (p.Needs() != "" || p.Image != "") {
		// the file it waited for may be there now: turn autostart on
		if _, err := m.Apply(ctx, p); err != nil {
			return err
		}
	}
	_, err := m.ctl(ctx, action, name+":*")
	return err
}

// Remove stops a program and deletes its config.
func (m *Manager) Remove(ctx context.Context, p Program) error {
	_, _ = m.ctl(ctx, "stop", p.Name+":*") // may not run
	if p.Image != "" {
		m.docker().RemoveContainer(ctx, p.Name)
	}
	conf := p.Conf
	if conf == "" {
		conf = m.ConfPath(p.Name)
	}
	if _, err := m.F.Remove(conf); err != nil {
		return err
	}
	if _, err := m.ctl(ctx, "reread"); err != nil {
		return err
	}
	_, err := m.ctl(ctx, "update", p.Name)
	return err
}

// Deploy puts a new binary in place and restarts the program. If the app
// doesn't reach RUNNING or its health URL doesn't answer below 500, the
// previous binary is put back.
func (m *Manager) Deploy(ctx context.Context, p Program, src string) error {
	return m.deploy(ctx, p, src, nil)
}

// DeployData is Deploy with the new binary's content (read from stdin by
// `tuimgmt app deploy <name> -`), so it needn't be uploaded first.
func (m *Manager) DeployData(ctx context.Context, p Program, data []byte) error {
	if len(data) == 0 {
		return errors.New("the new binary is empty")
	}
	return m.deploy(ctx, p, "-", data)
}

func (m *Manager) deploy(ctx context.Context, p Program, src string, data []byte) error {
	if p.Managed && p.Image != "" {
		return m.deployImage(ctx, p, src, data)
	}
	if !p.Managed || p.Binary == "" {
		return errors.New("only apps made by tuimgmt with a binary can be deployed")
	}
	if data != nil {
		src = "stdin"
	}
	if src == "" {
		src = p.Binary + ".new"
	}
	if data != nil {
		// comes on stdin
	} else if err := validate.OneLine(src); err != nil || !path.IsAbs(src) {
		return errors.New("the new binary needs an absolute path")
	} else if !m.F.Exists(src) {
		return fmt.Errorf("%s doesn't exist; upload the new binary there first", src)
	}
	newPath, prev := p.Binary+".new", p.Binary+".prev"
	hadOld := m.F.Exists(p.Binary)
	// The app folder belongs to the user: everything in it is done as the
	// user, so a symlink planted there can't make root touch other files.
	from, stdin := src, ""
	switch {
	case data != nil:
		from, stdin = "stdin", string(data)
	case src == newPath:
		from = "same"
		// Uploaded as root perhaps.
		m.log("make %s the owner of %s", p.User, newPath)
		if err := m.F.GiveToUser(newPath, p.User); err != nil {
			return err
		}
	case !strings.HasPrefix(src, "/home/"):
		// A file the operator put elsewhere: root reads it, the user writes it.
		data, err := m.F.ReadFile(src)
		if err != nil {
			return err
		}
		from, stdin = "stdin", string(data)
	}
	// rename: the running process keeps its old file.
	script := `set -e; if [ "$4" = stdin ]; then rm -f -- "$1"; cat > "$1"; elif [ "$4" != same ]; then install -m 755 -- "$4" "$1"; fi; ` +
		`chmod 755 -- "$1"; if [ -e "$2" ]; then cp -p -- "$2" "$3"; fi; mv -f -- "$1" "$2"`
	m.log("$ as %s: put %s in place of %s (previous: %s)", p.User, src, p.Binary, prev)
	if _, err := sys.AsUser(ctx, m.R, p.User, stdin, script, newPath, p.Binary, prev, from); err != nil {
		return err
	}
	if err := m.restartAfterDeploy(ctx, p); err != nil {
		return m.rollback(ctx, p, hadOld, err)
	}
	if m.DryRun {
		return nil
	}
	if err := m.waitHealthy(ctx, p); err != nil {
		return m.rollback(ctx, p, hadOld, err)
	}
	m.log("%s is running the new binary", p.Name)
	return nil
}

// Rollback swaps the binary with the previous one (<binary>.prev) and
// restarts the app; run again, it goes forward again.
func (m *Manager) Rollback(ctx context.Context, p Program) error {
	if p.Managed && p.Image != "" {
		return m.rollbackImage(ctx, p)
	}
	if !p.Managed || p.Binary == "" {
		return errors.New("only apps made by tuimgmt with a binary can be rolled back")
	}
	prev := p.Binary + ".prev"
	if !m.F.Exists(prev) {
		return fmt.Errorf("there is no previous binary (%s)", prev)
	}
	m.log("$ as %s: swap %s and %s", p.User, p.Binary, prev)
	if _, err := sys.AsUser(ctx, m.R, p.User, "", `set -e; mv -f -- "$1" "$1.swap"; mv -f -- "$2" "$1"; mv -f -- "$1.swap" "$2"`, p.Binary, prev); err != nil {
		return err
	}
	if err := m.Control(ctx, "restart", p.Name); err != nil {
		return err
	}
	if m.DryRun {
		return nil
	}
	return m.waitHealthy(ctx, p)
}

func (m *Manager) restartAfterDeploy(ctx context.Context, p Program) error {
	// The first deploy turns autostart on: Apply changes the config,
	// and supervisorctl update starts the program.
	changed, err := m.Apply(ctx, p)
	if err != nil || changed {
		return err
	}
	return m.Control(ctx, "restart", p.Name)
}

func (m *Manager) rollback(ctx context.Context, p Program, hadOld bool, cause error) error {
	if !hadOld {
		_ = m.Control(ctx, "stop", p.Name)
		return fmt.Errorf("%w; there is no previous binary, the app is stopped", cause)
	}
	m.log("deploy failed (%v), putting the previous binary back", cause)
	m.log("$ as %s: mv -f %s.prev %s", p.User, p.Binary, p.Binary)
	if _, err := sys.AsUser(ctx, m.R, p.User, "", `mv -f -- "$1" "$2"`, p.Binary+".prev", p.Binary); err != nil {
		return errors.Join(cause, err)
	}
	if err := m.Control(ctx, "restart", p.Name); err != nil {
		return errors.Join(cause, err)
	}
	return fmt.Errorf("%w; rolled back to the previous binary", cause)
}

func (m *Manager) waitHealthy(ctx context.Context, p Program) error {
	wait := m.Wait
	if wait == 0 {
		wait = 20 * time.Second
	}
	deadline := time.Now().Add(wait)
	state := ""
	for {
		st, err := m.Status(ctx)
		if err == nil {
			ps := st[p.Name]
			state = ""
			if len(ps) > 0 {
				state = ps[0].State
			}
			if state == "RUNNING" {
				break
			}
			if state == "FATAL" || state == "EXITED" {
				return fmt.Errorf("the app doesn't start (%s); see %s", state, p.ErrLog())
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the app isn't RUNNING after %s (state %s)", wait, state)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if p.Port == 0 || p.Health == "" {
		return nil
	}
	get := m.HTTPGet
	if get == nil {
		get = httpGet
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", p.Port, p.Health)
	var last error
	for {
		code, err := get(ctx, url)
		if err == nil && code < 500 {
			m.log("health check %s: %d", url, code)
			return nil
		}
		if err == nil {
			err = fmt.Errorf("health check %s answered %d", url, code)
		}
		last = err
		if time.Now().After(deadline) {
			return last
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func httpGet(ctx context.Context, url string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

func (m *Manager) docker() *docker.Manager {
	d := docker.NewManager(m.R, m.F)
	d.Log = m.Log
	return d
}

// deployImage gives a container app a new image: data is `docker save`
// output (stdin), src a file of it (absolute path) or an image: a local one, else pulled
// (empty: the program's image; see docker.Fetch). The new image gets the
// program's image name, the one it ran before is kept as PrevTag; if the
// app doesn't come up, the old one is put back.
func (m *Manager) deployImage(ctx context.Context, p Program, src string, data []byte) error {
	d := m.docker()
	// What runs now, not what has the name: `docker build -t ki .` on the
	// server moves the name to the new image before the deploy.
	cur := d.RunningID(ctx, p.Name)
	if cur == "" {
		cur = d.ImageID(ctx, p.Image)
	}
	prevBefore := d.ImageID(ctx, docker.PrevTag(p.Name)) // back in place if the deploy fails
	var got string
	var err error
	switch {
	case data != nil:
		got, err = d.Load(ctx, "", data)
	case strings.HasPrefix(src, "/"):
		if e := validate.OneLine(src); e != nil {
			return e
		}
		if !m.F.Exists(src) {
			return fmt.Errorf("%s doesn't exist; make it with docker save <image> -o <file>", src)
		}
		got, err = d.Load(ctx, src, nil)
	case src == "" || src == "-":
		got, err = p.Image, d.Fetch(ctx, p.Image)
	default:
		got, err = src, d.Fetch(ctx, src)
	}
	if m.DryRun {
		got, err = p.Image, nil // nothing was loaded
	}
	if err != nil {
		return err
	}
	if got != p.Image {
		if err := d.Tag(ctx, got, p.Image); err != nil {
			return err
		}
	}
	same := cur != "" && d.ImageID(ctx, p.Image) == cur
	if same {
		m.log("%s is the same image as before; restarting it", p.Image)
	} else if cur != "" {
		if err := d.Tag(ctx, cur, docker.PrevTag(p.Name)); err != nil {
			return err
		}
	}
	fail := func(cause error) error {
		if same {
			return fmt.Errorf("%w; the image is the same as before, there was nothing to roll back", cause)
		}
		if cur == "" {
			_ = m.Control(ctx, "stop", p.Name)
			return fmt.Errorf("%w; there is no previous image, the app is stopped", cause)
		}
		m.log("deploy failed (%v), putting the previous image back", cause)
		if err := d.Tag(ctx, cur, p.Image); err != nil {
			return errors.Join(cause, err)
		}
		if prevBefore != "" {
			_ = d.Tag(ctx, prevBefore, docker.PrevTag(p.Name))
		}
		if err := m.Control(ctx, "restart", p.Name); err != nil {
			return errors.Join(cause, err)
		}
		return fmt.Errorf("%w; rolled back to the previous image", cause)
	}
	if err := m.restartAfterDeploy(ctx, p); err != nil {
		return fail(err)
	}
	if m.DryRun {
		return nil
	}
	if err := m.waitHealthy(ctx, p); err != nil {
		return fail(err)
	}
	m.log("%s is running the new image", p.Name)
	return nil
}

// rollbackImage swaps the image with the one kept by the last deploy;
// run again, it goes forward again.
func (m *Manager) rollbackImage(ctx context.Context, p Program) error {
	d := m.docker()
	prev := d.ImageID(ctx, docker.PrevTag(p.Name))
	if prev == "" {
		return fmt.Errorf("there is no previous image (%s); it is kept from the next deploy on", docker.PrevTag(p.Name))
	}
	cur := d.ImageID(ctx, p.Image)
	if err := d.Tag(ctx, prev, p.Image); err != nil {
		return err
	}
	if cur != "" {
		if err := d.Tag(ctx, cur, docker.PrevTag(p.Name)); err != nil {
			return err
		}
	}
	if err := m.Control(ctx, "restart", p.Name); err != nil {
		return err
	}
	if m.DryRun {
		return nil
	}
	return m.waitHealthy(ctx, p)
}

// HasPrevious tells whether Rollback has something to go back to.
func (m *Manager) HasPrevious(ctx context.Context, p Program) bool {
	if p.Image != "" {
		return m.docker().ImageID(ctx, docker.PrevTag(p.Name)) != ""
	}
	return p.Binary != "" && m.F.Exists(p.Binary+".prev")
}
