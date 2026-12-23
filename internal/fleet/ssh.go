package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"tuimgmt/internal/status"
	"tuimgmt/internal/uikit"
)

// State is how asking a server went.
type State int

const (
	Pending     State = iota // not asked yet
	OK                       // Status is set
	Unreachable              // no connection
	Auth                     // SSH refused the login
	HostKey                  // unknown host key
	KeyChanged               // the host key isn't the known one
	NoTuimgmt                // tuimgmt isn't installed
	NoSudo                   // sudo wants a password
	Outdated                 // tuimgmt there is too old for `status`
	TooNew                   // its format is newer than this program
	Failed                   // anything else
)

// Result is the answer of one server.
type Result struct {
	State  State
	Status *status.Status // OK
	Err    string         // the reason, one line
	OS     string         // NoTuimgmt: what runs there
	User   string         // NoSudo: who may run what without a password
	Path   string
	At     time.Time
}

// Retry tells whether to ask again by itself. Not after a refused login:
// the server's fail2ban would ban this address.
func (r Result) Retry() bool {
	switch r.State {
	case Pending, OK, Unreachable, Failed:
		return true
	}
	return false
}

// Text says what is wrong, in a few words ("" when nothing is).
func (r Result) Text() string {
	switch r.State {
	case OK, Pending:
		return ""
	case Unreachable:
		return "unreachable: " + r.Err
	case Auth:
		return "SSH login refused"
	case HostKey:
		return "unknown SSH host key"
	case KeyChanged:
		return "the SSH HOST KEY CHANGED"
	case NoTuimgmt:
		return "tuimgmt isn't installed"
	case NoSudo:
		return "sudo needs a password"
	case Outdated:
		return "its tuimgmt is too old"
	case TooNew:
		return "its tuimgmt is newer: update tuimgmt-fleet"
	}
	return r.Err
}

// Hint says what to do about it. The keys are those of the TUI.
func (r Result) Hint() string {
	switch r.State {
	case Auth:
		return "It must work without a question: check with ssh (key loaded in the agent? right user?). s logs in by hand. Not asked again until you press r, so that fail2ban doesn't ban you."
	case HostKey:
		return "Press s to connect once by hand and check the key."
	case KeyChanged:
		return "The server was reinstalled, or somebody is in between. Find out before you remove the old key from ~/.ssh/known_hosts."
	case NoTuimgmt:
		s := "Press i to install it and run its setup."
		if r.OS != "" {
			s = r.OS + ". " + s
		}
		return s
	case NoSudo:
		if r.User != "" {
			return "Press p to allow only this without a password:\n" + r.Sudoers()
		}
		return "This user may not run tuimgmt with sudo."
	case Outdated:
		return "Run there: sudo tuimgmt update   (or install the new .deb). enter opens it as it is."
	}
	return ""
}

// Sudoers is the rule that lets the user be asked without a password. It
// allows reading the status and nothing else.
func (r Result) Sudoers() string {
	return fmt.Sprintf("%s ALL=(root) NOPASSWD: %s status --json", r.User, r.Path)
}

// SSH runs the ssh program, so ~/.ssh/config, agent and known_hosts count.
type SSH struct{ Program string }

// NewSSH uses ssh from the PATH.
func NewSSH() *SSH { return &SSH{Program: "ssh"} }

const missing, account = "tuimgmt-fleet: missing ", "tuimgmt-fleet: account "

// Remote commands run in `sh -c '…'` whatever the login shell is: no single
// quotes in them.
const (
	statusScript = `if ! command -v tuimgmt >/dev/null 2>&1; then . /etc/os-release; echo "` + missing + `$PRETTY_NAME"; exit 0; fi
if [ "$(id -u)" = 0 ]; then exec tuimgmt status --json; fi
sudo -n tuimgmt status --json || { c=$?; echo "` + account + `$(id -un) $(command -v tuimgmt)"; exit $c; }`

	openScript = `if [ "$(id -u)" = 0 ]; then exec tuimgmt; fi
exec sudo tuimgmt`

	installScript = `set -e
if [ "$(id -u)" = 0 ]; then S=; else S=sudo; fi
command -v curl >/dev/null || { $S apt-get update -qq; $S apt-get install -y -qq curl ca-certificates; }
t=$(mktemp)
curl -fsSL -o "$t" https://github.com/ortic/TuiMgmt/releases/latest/download/install.sh
$S sh "$t"
rm -f "$t"
exec $S tuimgmt`

	// checked with visudo before it counts: a broken file in sudoers.d
	// would turn sudo off
	sudoersScript = `set -e
t=$(mktemp)
echo "$(id -un) ALL=(root) NOPASSWD: $(command -v tuimgmt) status --json" > "$t"
sudo sh -c "visudo -cqf \"$t\" && install -o root -g root -m 440 \"$t\" /etc/sudoers.d/tuimgmt-fleet"
rm -f "$t"`
)

func remote(script string) string { return "sh -c '" + script + "'" }

// limited keeps the first n bytes: a server can't fill this computer's memory.
type limited struct {
	bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.n - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// Check asks a server for its status. It never asks the user anything.
func (s *SSH) Check(ctx context.Context, host string) Result {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Program, "-T", "-a", "-x",
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=10", "-o", "LogLevel=ERROR",
		// what ~/.ssh/config may say for working by hand
		"-o", "RemoteCommand=none", "-o", "ClearAllForwardings=yes", "-o", "ControlMaster=no",
		"--", host, remote(statusScript))
	// without a terminal a ProxyJump can't ask for a password over the TUI
	cmd.SysProcAttr = detached()
	cmd.Env = append(os.Environ(), "SSH_ASKPASS_REQUIRE=never")
	cmd.WaitDelay = 2 * time.Second
	stdout, stderr := &limited{n: 8 << 20}, &limited{n: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return Result{State: Unreachable, Err: "no answer within a minute", At: time.Now()}
	}
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return Result{State: Failed, Err: err.Error(), At: time.Now()}
	}
	r := classify(stdout.String(), stderr.String(), code)
	r.At = time.Now()
	return r
}

var (
	userRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	pathRE = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)
)

// classify turns what ssh printed into a Result. A server's .bashrc may
// print things too, so the answer is looked for line by line.
func classify(stdout, stderr string, code int) Result {
	for l := range strings.SplitSeq(stdout, "\n") {
		if os, ok := strings.CutPrefix(l, missing); ok {
			return Result{State: NoTuimgmt, OS: uikit.Clean(strings.TrimSpace(os))}
		}
		if code != 0 || !strings.HasPrefix(l, `{"schema":`) {
			continue
		}
		var v struct{ Schema int }
		if json.Unmarshal([]byte(l), &v) == nil && v.Schema > status.Schema {
			return Result{State: TooNew}
		}
		st := &status.Status{}
		if err := json.Unmarshal([]byte(l), st); err != nil {
			return Result{State: Failed, Err: "can't read its answer: " + err.Error()}
		}
		clean(st)
		return Result{State: OK, Status: st}
	}
	has := func(ss ...string) bool {
		for _, s := range ss {
			if strings.Contains(stderr, s) {
				return true
			}
		}
		return false
	}
	reason := lastLine(stderr)
	if code == 255 { // ssh itself
		switch {
		case has("REMOTE HOST IDENTIFICATION HAS CHANGED"):
			return Result{State: KeyChanged}
		case has("Host key verification failed"):
			return Result{State: HostKey}
		case has("Permission denied", "Too many authentication failures"):
			return Result{State: Auth, Err: reason}
		}
		if reason == "" {
			reason = "ssh failed"
		}
		// "ssh: connect to host 10.0.0.1 port 22: Connection refused"
		if i := strings.LastIndex(reason, ": "); strings.HasPrefix(reason, "ssh: ") && i > 0 {
			reason = reason[i+2:]
		}
		return Result{State: Unreachable, Err: reason}
	}
	if has(`unknown command "status"`) {
		return Result{State: Outdated}
	}
	if has("sudo") && has("password", "authentication", "not allowed", "not in the sudoers", "may not run") {
		r := Result{State: NoSudo, Err: reason}
		for l := range strings.SplitSeq(stdout, "\n") {
			if a, ok := strings.CutPrefix(l, account); ok {
				u, p, _ := strings.Cut(strings.TrimSpace(a), " ")
				if userRE.MatchString(u) && pathRE.MatchString(p) && has("password", "authentication") {
					r.User, r.Path = u, p
				}
			}
		}
		return r
	}
	if reason == "" {
		reason = fmt.Sprintf("no status in its answer (exit code %d)", code)
	}
	return Result{State: Failed, Err: reason}
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	return uikit.Clean(strings.TrimSpace(ls[len(ls)-1]))
}

// clean makes every text of a server safe to print on this terminal.
func clean(s *status.Status) {
	c := func(ps ...*string) {
		for _, p := range ps {
			*p = uikit.Clean(*p)
		}
	}
	c(&s.Version, &s.Host, &s.OS)
	for i := range s.Services {
		c(&s.Services[i].Name, &s.Services[i].State)
	}
	for i := range s.Sites {
		c(&s.Sites[i].Domain, &s.Sites[i].Type)
		for j := range s.Sites[i].Aliases {
			c(&s.Sites[i].Aliases[j])
		}
	}
	for i := range s.Apps {
		c(&s.Apps[i].Name, &s.Apps[i].State)
	}
	for i := range s.Certs {
		c(&s.Certs[i].Name)
	}
	for i := range s.Problems {
		c(&s.Problems[i].Key, &s.Problems[i].Text)
	}
}

func (s *SSH) interactive(host string, script string) *exec.Cmd {
	args := []string{"-t", "-o", "RemoteCommand=none", "--", host}
	if script != "" {
		args = append(args, remote(script))
	}
	return exec.Command(s.Program, args...)
}

// Open is the TUI on a server.
func (s *SSH) Open(host string) *exec.Cmd { return s.interactive(host, openScript) }

// Shell is a login shell on a server.
func (s *SSH) Shell(host string) *exec.Cmd { return s.interactive(host, "") }

// Install installs the newest release on a server and starts its setup.
func (s *SSH) Install(host string) *exec.Cmd { return s.interactive(host, installScript) }

// AllowStatus writes the sudoers rule (Result.Sudoers) on a server.
func (s *SSH) AllowStatus(host string) *exec.Cmd { return s.interactive(host, sudoersScript) }
