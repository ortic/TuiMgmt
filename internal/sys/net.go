package sys

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Listener is a TCP port something listens on.
type Listener struct {
	Addr    string // 0.0.0.0, [::], 127.0.0.1, *
	Port    int
	Process string // from ss -p; empty without root
}

var ssProcess = regexp.MustCompile(`users:\(\("([^"]+)"`)

// ParseSS parses `ss -Hltnp`.
func ParseSS(s string) []Listener {
	var out []Listener
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		local := f[3]
		i := strings.LastIndex(local, ":")
		if i < 0 {
			continue
		}
		port, err := strconv.Atoi(local[i+1:])
		if err != nil {
			continue
		}
		l := Listener{Addr: local[:i], Port: port}
		if m := ssProcess.FindStringSubmatch(line); m != nil {
			l.Process = m[1]
		}
		out = append(out, l)
	}
	return out
}

// ListeningTCP lists the TCP ports in use.
func ListeningTCP(ctx context.Context, r Runner) ([]Listener, error) {
	res, err := r.Query(ctx, "ss", "-Hltnp")
	if err != nil {
		return nil, err
	}
	return ParseSS(res.Stdout), nil
}

// ParseSSHDPorts picks the ports out of `sshd -T`.
func ParseSSHDPorts(s string) []int {
	var ports []int
	for line := range strings.SplitSeq(s, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "port "); ok {
			if p, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && !slices.Contains(ports, p) {
				ports = append(ports, p)
			}
		}
	}
	return ports
}

// SSHPorts are the ports sshd listens on plus the one this session came in
// through (SSH_CONNECTION), so a firewall rule can't lock us out. 22 when
// nothing can be found.
func SSHPorts(ctx context.Context, r Runner) []int {
	var ports []int
	if res, err := r.Query(ctx, "sshd", "-T"); err == nil {
		ports = ParseSSHDPorts(res.Stdout)
	}
	if f := strings.Fields(os.Getenv("SSH_CONNECTION")); len(f) == 4 {
		if p, err := strconv.Atoi(f[3]); err == nil && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	if len(ports) == 0 {
		ports = []int{22}
	}
	slices.Sort(ports)
	return ports
}

// SSHClientIP is the address this SSH session comes from, if any.
func SSHClientIP() string {
	if f := strings.Fields(os.Getenv("SSH_CONNECTION")); len(f) == 4 {
		return f[0]
	}
	return ""
}

// HasIPv6 tells whether the kernel has IPv6 (nginx can't listen on [::] otherwise).
func HasIPv6() bool {
	_, err := os.Stat("/proc/net/if_inet6")
	return err == nil
}
