// Package firewall manages ufw. It refuses changes that would lock out SSH,
// in particular the session tuimgmt runs in.
package firewall

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

// Rule is one line of `ufw status numbered`.
type Rule struct {
	Num     int
	To      string // 22/tcp, 8000:8100/udp, OpenSSH, Anywhere
	Action  string // ALLOW, DENY, LIMIT, REJECT
	Dir     string // IN, OUT, FWD
	From    string // Anywhere, 1.2.3.4, 10.0.0.0/8
	V6      bool
	Comment string
	Raw     string // the line without its number, to notice changes
}

func (r Rule) String() string {
	to := r.To
	if r.V6 {
		to += " (v6)"
	}
	return fmt.Sprintf("%s %s %s from %s", r.Action, r.Dir, to, r.From)
}

// Status is what ufw reports.
type Status struct {
	Active   bool
	Defaults string // deny (incoming), allow (outgoing), deny (routed)
	Rules    []Rule
}

var (
	numRe  = regexp.MustCompile(`^\[\s*(\d+)\]\s+(.*)$`)
	colsRe = regexp.MustCompile(`\s{2,}`)
	portRe = regexp.MustCompile(`^(\d{1,5})(:(\d{1,5}))?$`)
)

// ParseNumbered parses `ufw status numbered`.
func ParseNumbered(s string) Status {
	var st Status
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Status:"); ok {
			st.Active = strings.TrimSpace(v) == "active"
			continue
		}
		m := numRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		rest := m[2]
		r := Rule{Raw: rest}
		r.Num, _ = strconv.Atoi(m[1])
		if i := strings.Index(rest, " # "); i >= 0 {
			r.Comment = strings.TrimSpace(rest[i+3:])
			rest = rest[:i]
		}
		cols := colsRe.Split(strings.TrimSpace(rest), -1)
		if len(cols) < 3 {
			continue
		}
		r.To, r.From = cols[0], cols[2]
		af := strings.Fields(cols[1])
		r.Action, r.Dir = af[0], "IN"
		if len(af) > 1 {
			r.Dir = af[1]
		}
		for _, p := range []*string{&r.To, &r.From} {
			if v, ok := strings.CutSuffix(*p, " (v6)"); ok {
				*p, r.V6 = v, true
			}
		}
		st.Rules = append(st.Rules, r)
	}
	return st
}

// ParseDefaults picks the default policies out of `ufw status verbose`.
func ParseDefaults(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Default:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// PortCovers tells whether the To column of a rule covers a TCP port.
func PortCovers(to string, port int) bool {
	f := strings.Fields(to)
	if len(f) == 0 {
		return false
	}
	switch f[0] {
	case "Anywhere":
		return true
	case "OpenSSH":
		return port == 22
	}
	spec, proto, _ := strings.Cut(f[0], "/")
	if proto != "" && proto != "tcp" {
		return false
	}
	for _, part := range strings.Split(spec, ",") {
		if a, b, ok := strings.Cut(part, ":"); ok {
			lo, e1 := strconv.Atoi(a)
			hi, e2 := strconv.Atoi(b)
			if e1 == nil && e2 == nil && port >= lo && port <= hi {
				return true
			}
		} else if n, err := strconv.Atoi(part); err == nil && n == port {
			return true
		}
	}
	return false
}

// FromCovers tells whether the From column of a rule matches ip.
func FromCovers(from string, ip net.IP) bool {
	f := strings.Fields(from)
	if len(f) == 0 || f[0] == "Anywhere" {
		return true
	}
	if ip == nil {
		return false
	}
	if _, n, err := net.ParseCIDR(f[0]); err == nil {
		return n.Contains(ip)
	}
	if x := net.ParseIP(f[0]); x != nil {
		return x.Equal(ip)
	}
	return false
}

// allows tells whether r lets SSH on port in from client; without a
// client, from anywhere over IPv4.
func allows(r Rule, port int, client net.IP) bool {
	if (r.Action != "ALLOW" && r.Action != "LIMIT") || r.Dir != "IN" || !PortCovers(r.To, port) {
		return false
	}
	if client == nil {
		return !r.V6 && strings.HasPrefix(r.From, "Anywhere")
	}
	return r.V6 == (client.To4() == nil) && FromCovers(r.From, client)
}

// CheckSSH fails when the rules don't let SSH in on every port.
func CheckSSH(rules []Rule, ports []int, client net.IP) error {
	var missing []string
	for _, p := range ports {
		if !slices.ContainsFunc(rules, func(r Rule) bool { return allows(r, p, client) }) {
			missing = append(missing, strconv.Itoa(p))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	who := "anywhere (IPv4)"
	if client != nil {
		who = client.String()
	}
	return fmt.Errorf("no rule would allow SSH (port %s) from %s any more: you would lock yourself out", strings.Join(missing, ", "), who)
}

func anyAllow(rules []Rule, port int) bool {
	return slices.ContainsFunc(rules, func(r Rule) bool {
		return (r.Action == "ALLOW" || r.Action == "LIMIT") && r.Dir != "OUT" && PortCovers(r.To, port)
	})
}

// Spec is a rule to add.
type Spec struct {
	Action  string // allow, deny, reject, limit
	Port    string // 8080 or 8000:8100
	Proto   string // tcp, udp, any
	From    string // IP or CIDR; empty: anywhere
	Comment string
}

func (s Spec) ports() (int, int) {
	m := portRe.FindStringSubmatch(s.Port)
	if m == nil {
		return 0, 0
	}
	lo, _ := strconv.Atoi(m[1])
	hi := lo
	if m[3] != "" {
		hi, _ = strconv.Atoi(m[3])
	}
	return lo, hi
}

// Validate checks everything that goes on ufw's command line.
func (s Spec) Validate() error {
	if !slices.Contains([]string{"allow", "deny", "reject", "limit"}, s.Action) {
		return errors.New("action: allow, deny, reject or limit")
	}
	lo, hi := s.ports()
	if lo == 0 {
		return errors.New("port: a number like 8080 or a range like 8000:8100")
	}
	if lo < 1 || hi > 65535 || hi < lo {
		return errors.New("port must be between 1 and 65535")
	}
	switch s.Proto {
	case "tcp", "udp":
	case "", "any":
		if hi != lo {
			return errors.New("a port range needs tcp or udp")
		}
	default:
		return errors.New("protocol: tcp, udp or any")
	}
	if s.From != "" && net.ParseIP(s.From) == nil {
		if _, _, err := net.ParseCIDR(s.From); err != nil {
			return errors.New("from: an IP address or a range like 10.0.0.0/8")
		}
	}
	if err := validate.OneLine(s.Comment); err != nil || len(s.Comment) > 80 || strings.ContainsAny(s.Comment, `'"`) {
		return errors.New("comment: one line, at most 80 characters, no quotes")
	}
	return nil
}

// Args is the ufw command line of the rule.
func (s Spec) Args() []string {
	from := s.From
	if from == "" {
		from = "any"
	}
	a := []string{s.Action, "from", from, "to", "any", "port", s.Port}
	if s.Proto == "tcp" || s.Proto == "udp" {
		a = append(a, "proto", s.Proto)
	}
	if s.Comment != "" {
		a = append(a, "comment", s.Comment)
	}
	return a
}

// Manager changes the firewall.
type Manager struct {
	R        sys.Runner
	Log      func(string)
	SSHPorts []int
	Client   net.IP // this SSH session's address; nil when unknown
}

// NewManager finds the SSH ports and the client of this session.
func NewManager(ctx context.Context, r sys.Runner) *Manager {
	return &Manager{R: r, SSHPorts: sys.SSHPorts(ctx, r), Client: net.ParseIP(sys.SSHClientIP())}
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) error {
	if m.Log != nil {
		m.Log("$ " + sys.CommandLine(name, args...))
	}
	res, err := m.R.Exec(ctx, name, args...)
	if out := strings.TrimSpace(res.Stdout); out != "" && err == nil && m.Log != nil {
		m.Log("  " + out)
	}
	return err
}

// Status reads the rules and the default policies.
func (m *Manager) Status(ctx context.Context) (Status, error) {
	res, err := m.R.Query(ctx, "ufw", "status", "numbered")
	if err != nil {
		return Status{}, err
	}
	st := ParseNumbered(res.Stdout)
	if v, err := m.R.Query(ctx, "ufw", "status", "verbose"); err == nil {
		st.Defaults = ParseDefaults(v.Stdout)
	}
	return st, nil
}

// Add adds a rule; deny and reject rules that would hit SSH are refused.
func (m *Manager) Add(ctx context.Context, s Spec) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if (s.Action == "deny" || s.Action == "reject") && s.Proto != "udp" {
		lo, hi := s.ports()
		for _, p := range m.SSHPorts {
			if p < lo || p > hi {
				continue
			}
			if s.From == "" || (m.Client != nil && FromCovers(s.From, m.Client)) {
				return fmt.Errorf("this would block SSH (port %d) for you; refused", p)
			}
		}
	}
	return m.exec(ctx, "ufw", s.Args()...)
}

// Delete removes rule r, after checking it is still number r.Num and that
// SSH stays reachable.
func (m *Manager) Delete(ctx context.Context, r Rule) error {
	st, err := m.Status(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(st.Rules, func(x Rule) bool { return x.Num == r.Num })
	if i < 0 || st.Rules[i].Raw != r.Raw {
		return errors.New("the rules changed meanwhile; refresh and try again")
	}
	if st.Active {
		rest := slices.Delete(slices.Clone(st.Rules), i, i+1)
		if CheckSSH(st.Rules, m.SSHPorts, m.Client) == nil {
			if err := CheckSSH(rest, m.SSHPorts, m.Client); err != nil {
				return err
			}
		} else if m.Client == nil {
			// SSH is only allowed from some addresses and we don't know
			// ours: keep the last rule that lets SSH in at all.
			for _, p := range m.SSHPorts {
				if anyAllow(st.Rules, p) && !anyAllow(rest, p) {
					return fmt.Errorf("this is the last rule that lets SSH (port %d) in, and your address is unknown; refused", p)
				}
			}
		}
	}
	return m.exec(ctx, "ufw", "--force", "delete", strconv.Itoa(r.Num))
}

// Enable allows SSH first, then turns ufw on.
func (m *Manager) Enable(ctx context.Context) error {
	for _, p := range m.SSHPorts {
		if err := m.exec(ctx, "ufw", "allow", strconv.Itoa(p)+"/tcp", "comment", "SSH"); err != nil {
			return err
		}
	}
	return m.exec(ctx, "ufw", "--force", "enable")
}

// Disable turns ufw off: every port is reachable then.
func (m *Manager) Disable(ctx context.Context) error { return m.exec(ctx, "ufw", "disable") }

// Exposed is a listening port and whether the internet reaches it.
type Exposed struct {
	Port    int
	Process string
	State   string // open, restricted, blocked, local
}

func isLocal(addr string) bool {
	return strings.HasPrefix(addr, "127.") || addr == "[::1]" || strings.HasPrefix(addr, "[::ffff:127.")
}

// Exposure tells for each listening TCP port whether the firewall lets the
// internet in.
func Exposure(ls []sys.Listener, st Status) []Exposed {
	byPort := map[int]*Exposed{}
	for _, l := range ls {
		e := byPort[l.Port]
		if e == nil {
			e = &Exposed{Port: l.Port, State: "local"}
			byPort[l.Port] = e
		}
		if e.Process == "" {
			e.Process = l.Process
		}
		if !isLocal(l.Addr) {
			e.State = "public"
		}
	}
	var out []Exposed
	for _, e := range byPort {
		if e.State == "public" {
			e.State = "blocked"
			switch {
			case !st.Active:
				e.State = "open"
			case slices.ContainsFunc(st.Rules, func(r Rule) bool {
				return (r.Action == "ALLOW" || r.Action == "LIMIT") && r.Dir == "IN" && PortCovers(r.To, e.Port) && r.From == "Anywhere"
			}):
				e.State = "open"
			case slices.ContainsFunc(st.Rules, func(r Rule) bool {
				return (r.Action == "ALLOW" || r.Action == "LIMIT") && r.Dir == "IN" && PortCovers(r.To, e.Port)
			}):
				e.State = "restricted"
			}
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}
