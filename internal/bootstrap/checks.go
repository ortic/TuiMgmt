package bootstrap

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	"tuimgmt/internal/sys"
)

// Level is how bad the result of a pre-check is.
type Level int

const (
	OK Level = iota
	Warn
	Fail // the bootstrap can't start
)

// Check is the result of one pre-check.
type Check struct {
	Name   string
	Level  Level
	Detail string
}

// Blocked tells whether any check failed.
func Blocked(cs []Check) bool {
	for _, c := range cs {
		if c.Level == Fail {
			return true
		}
	}
	return false
}

// PreChecks looks at the server before anything is installed. It also
// fills in e.SSHPorts. With lenient (--dev, --force) root and OS problems are
// only warnings.
func PreChecks(ctx context.Context, e *Env, lenient bool) []Check {
	var cs []Check
	soft := func(ok bool) Level {
		switch {
		case ok:
			return OK
		case lenient:
			return Warn
		default:
			return Fail
		}
	}

	cs = append(cs, Check{"Running as root", soft(sys.IsRoot()), ""})
	if !sys.IsRoot() {
		cs[len(cs)-1].Detail = "start it with sudo"
	}

	osName := e.OS.PrettyName
	if osName == "" {
		osName = "unknown"
	}
	cs = append(cs, Check{sys.SupportedNames, soft(e.OS.Supported()), osName})

	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		free := st.Bavail * uint64(st.Bsize)
		c := Check{"Free disk space", OK, fmt.Sprintf("%.1f GiB free on /", float64(free)/(1<<30))}
		switch {
		case free < 2<<30:
			c.Level, c.Detail = Fail, c.Detail+", 2 GiB needed"
		case free < 5<<30:
			c.Level = Warn
		}
		cs = append(cs, c)
	}

	if h, err := sys.ReadHostInfo(); err == nil && h.MemTotal > 0 && h.MemTotal < 900<<20 {
		cs = append(cs, Check{"Memory", Warn, fmt.Sprintf("only %d MiB; MariaDB may be slow", h.MemTotal>>20)})
	}

	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	mirror := e.OS.Mirror()
	_, err := net.DefaultResolver.LookupHost(rctx, mirror)
	cancel()
	if err != nil {
		cs = append(cs, Check{"Internet (" + mirror + ")", Fail, err.Error()})
	} else {
		cs = append(cs, Check{"Internet (" + mirror + ")", OK, ""})
	}

	cs = append(cs, portCheck(ctx, e.Runner))

	e.SSHPorts = sys.SSHPorts(ctx, e.Runner)
	ps := make([]string, len(e.SSHPorts))
	for i, p := range e.SSHPorts {
		ps[i] = fmt.Sprint(p)
	}
	cs = append(cs, Check{"SSH port", OK, strings.Join(ps, ", ") + " (stays open in the firewall)"})
	return cs
}

// portCheck fails when something other than nginx uses port 80 or 443.
func portCheck(ctx context.Context, r sys.Runner) Check {
	c := Check{Name: "Ports 80 and 443 free"}
	ls, err := sys.ListeningTCP(ctx, r)
	if err != nil {
		c.Level, c.Detail = Warn, "can't list ports: "+err.Error()
		return c
	}
	// Without the process name (ss can't always see it) a running nginx is
	// taken to be the one on the port: that's us after the first run.
	nginxActive := false
	if res, err := r.Query(ctx, "systemctl", "is-active", "nginx"); err == nil {
		nginxActive = strings.TrimSpace(res.Stdout) == "active"
	}
	var used []string
	for _, l := range ls {
		if l.Port != 80 && l.Port != 443 {
			continue
		}
		p := l.Process
		if p == "nginx" || (p == "" && nginxActive) {
			continue
		}
		if p == "" {
			p = "unknown process"
		}
		if u := fmt.Sprintf("%d by %s", l.Port, p); !slices.Contains(used, u) {
			used = append(used, u)
		}
	}
	if len(used) > 0 {
		c.Level, c.Detail = Fail, "used: "+strings.Join(used, ", ")+"; stop it first (e.g. apache2)"
	}
	return c
}
