// Package fail2ban shows and changes fail2ban: jails, banned IPs and the
// settings tuimgmt keeps in jail.d/tuimgmt.conf.
package fail2ban

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"

	"tuimgmt/internal/sys"
)

// ConfPath is the file tuimgmt owns.
const ConfPath = "/etc/fail2ban/jail.d/tuimgmt.conf"

const header = "# Managed by tuimgmt. Changes made by hand are overwritten.\n"

// KnownJails can be switched on and off in the settings.
var KnownJails = []string{"sshd", "nginx-http-auth", ProbesJail, AgentsJail, AttacksJail, "nginx-limit-req", "recidive"}

// JailInfo says what each known jail does.
var JailInfo = map[string]string{
	"sshd":            "failed SSH logins",
	"nginx-http-auth": "failed basic-auth logins on nginx",
	ProbesJail:        "bots probing for WordPress & co. (not behind a CDN)",
	AgentsJail:        "AI attack agents that give their name: ARTEX & co.",
	AttacksJail:       "attacks, judged by what an address requests",
	"nginx-limit-req": "clients over a site's request limit (m in Sites)",
	"recidive":        "bans for a week who is banned again and again",
}

// Config is the content of ConfPath.
type Config struct {
	BanTime, FindTime string
	MaxRetry          int
	IgnoreIP          []string
	Enabled           map[string]bool
	SSHPorts          []int
}

// DefaultConfig is what the setup writes.
func DefaultConfig(sshPorts []int) Config {
	return Config{
		BanTime: "1h", FindTime: "10m", MaxRetry: 5,
		IgnoreIP: []string{"127.0.0.1/8", "::1"},
		Enabled:  map[string]bool{"sshd": true, "nginx-http-auth": true, ProbesJail: true},
		SSHPorts: sshPorts,
	}
}

var timeRe = regexp.MustCompile(`^\d+[smhdw]?$`)

func validIPOrNet(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(s)
	return err == nil
}

// Validate checks the values that go into the file.
func (c Config) Validate() error {
	if !timeRe.MatchString(c.BanTime) && c.BanTime != "-1" {
		return errors.New("ban time: e.g. 3600, 10m, 1h, 1d, 1w (or -1 for ever)")
	}
	if !timeRe.MatchString(c.FindTime) {
		return errors.New("find time: e.g. 600, 10m, 1h")
	}
	if c.MaxRetry < 1 || c.MaxRetry > 100 {
		return errors.New("max retries must be between 1 and 100")
	}
	for _, ip := range c.IgnoreIP {
		if !validIPOrNet(ip) {
			return fmt.Errorf("ignore: %q isn't an IP address or range", ip)
		}
	}
	return nil
}

// Ignored tells whether ip is in the ignore list.
func (c Config) Ignored(ip string) bool {
	x := net.ParseIP(ip)
	if x == nil {
		return false
	}
	for _, s := range c.IgnoreIP {
		if _, n, err := net.ParseCIDR(s); err == nil && n.Contains(x) {
			return true
		}
		if y := net.ParseIP(s); y != nil && y.Equal(x) {
			return true
		}
	}
	return false
}

// Render builds ConfPath.
func Render(c Config) []byte {
	var b strings.Builder
	b.WriteString(header + "\n[DEFAULT]\n")
	fmt.Fprintf(&b, "bantime  = %s\nfindtime = %s\nmaxretry = %d\nignoreip = %s\n", c.BanTime, c.FindTime, c.MaxRetry, strings.Join(c.IgnoreIP, " "))
	for _, j := range KnownJails {
		fmt.Fprintf(&b, "\n[%s]\nenabled = %t\n", j, c.Enabled[j])
		switch j {
		case "sshd":
			ps := make([]string, len(c.SSHPorts))
			for i, p := range c.SSHPorts {
				ps[i] = strconv.Itoa(p)
			}
			if len(ps) == 0 {
				ps = []string{"22"}
			}
			fmt.Fprintf(&b, "backend = systemd\nport    = %s\n", strings.Join(ps, ","))
		case "nginx-http-auth", "nginx-limit-req":
			// They read the log files; Ubuntu 24.04 sets backend = systemd in
			// [DEFAULT] (jail.d/defaults-debian.conf), which would ignore them.
			b.WriteString("backend = auto\n")
		case ProbesJail:
			b.WriteString("backend  = auto\nport     = http,https\nfilter   = " + ProbesJail + "\nlogpath  = /var/log/nginx/*access.log\nbantime  = 24h\nfindtime = 10m\nmaxretry = 3\n")
		case AgentsJail:
			b.WriteString("backend  = auto\nport     = http,https\nfilter   = " + AgentsJail + "\nlogpath  = /var/log/nginx/*access.log\nbantime  = 1w\nfindtime = 1d\nmaxretry = 1\n")
		case AttacksJail:
			b.WriteString("backend  = auto\nport     = http,https\nfilter   = " + AttacksJail + "\nlogpath  = " + AttacksLog + "\nbantime  = 24h\nfindtime = 1h\nmaxretry = 1\n")
		case "recidive":
			b.WriteString("backend  = auto\nlogpath  = /var/log/fail2ban.log\nbantime  = 1w\nfindtime = 1d\n")
		}
	}
	return []byte(b.String())
}

// ParseConfig reads ConfPath back; ok is false when it isn't usable.
func ParseConfig(s string) (Config, bool) {
	c := Config{Enabled: map[string]bool{}}
	sec := ""
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") {
			sec = strings.Trim(line, "[]")
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case sec == "DEFAULT" && k == "bantime":
			c.BanTime = v
		case sec == "DEFAULT" && k == "findtime":
			c.FindTime = v
		case sec == "DEFAULT" && k == "maxretry":
			c.MaxRetry, _ = strconv.Atoi(v)
		case sec == "DEFAULT" && k == "ignoreip":
			c.IgnoreIP = strings.Fields(v)
		case k == "enabled":
			c.Enabled[sec] = v == "true"
		case sec == "sshd" && k == "port":
			for _, p := range strings.Split(v, ",") {
				if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
					c.SSHPorts = append(c.SSHPorts, n)
				}
			}
		}
	}
	// A file from before ProbesJail: the jail it replaced says whether it's on.
	if on, ok := c.Enabled[oldProbesJail]; ok {
		if _, ok := c.Enabled[ProbesJail]; !ok {
			c.Enabled[ProbesJail] = on
		}
		delete(c.Enabled, oldProbesJail)
	}
	return c, c.BanTime != "" && c.FindTime != "" && c.MaxRetry > 0
}

// Jail is the state of one running jail.
type Jail struct {
	Name                   string
	CurFailed, TotalFailed int
	CurBanned, TotalBanned int
	Banned                 []string
}

// ParseJailList parses `fail2ban-client status`.
func ParseJailList(s string) []string {
	for line := range strings.SplitSeq(s, "\n") {
		if _, v, ok := strings.Cut(line, "Jail list:"); ok {
			var out []string
			for _, j := range strings.Split(v, ",") {
				if j = strings.TrimSpace(j); j != "" {
					out = append(out, j)
				}
			}
			return out
		}
	}
	return nil
}

// ParseJail parses `fail2ban-client status <jail>`.
func ParseJail(name, s string) Jail {
	j := Jail{Name: name}
	for line := range strings.SplitSeq(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimLeft(line, "|`- \t"), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		n, _ := strconv.Atoi(v)
		switch strings.TrimSpace(k) {
		case "Currently failed":
			j.CurFailed = n
		case "Total failed":
			j.TotalFailed = n
		case "Currently banned":
			j.CurBanned = n
		case "Total banned":
			j.TotalBanned = n
		case "Banned IP list":
			j.Banned = strings.Fields(v)
		}
	}
	return j
}

// Manager talks to fail2ban.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Log func(string)
	Exe string // the tuimgmt the service of AttacksJail runs; "": this one
}

func (m *Manager) exec(ctx context.Context, args ...string) error {
	if m.Log != nil {
		m.Log("$ " + sys.CommandLine("fail2ban-client", args...))
	}
	_, err := m.R.Exec(ctx, "fail2ban-client", args...)
	return err
}

// Jails lists the running jails with their bans.
func (m *Manager) Jails(ctx context.Context) ([]Jail, error) {
	res, err := m.R.Query(ctx, "fail2ban-client", "status")
	if err != nil {
		return nil, err
	}
	var out []Jail
	for _, n := range ParseJailList(res.Stdout) {
		r, err := m.R.Query(ctx, "fail2ban-client", "status", n)
		if err != nil {
			out = append(out, Jail{Name: n})
			continue
		}
		out = append(out, ParseJail(n, r.Stdout))
	}
	return out, nil
}

// Config reads ConfPath, or the defaults when it is missing.
func (m *Manager) Config(ctx context.Context) Config {
	if b, err := m.F.ReadFile(ConfPath); err == nil {
		if c, ok := ParseConfig(string(b)); ok {
			if len(c.SSHPorts) == 0 {
				c.SSHPorts = sys.SSHPorts(ctx, m.R)
			}
			return c
		}
	}
	return DefaultConfig(sys.SSHPorts(ctx, m.R))
}

// Apply writes the settings, tests them and reloads fail2ban; on failure
// the previous file comes back.
func (m *Manager) Apply(ctx context.Context, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	tx := sys.NewTxn(m.F)
	changed, err := Write(tx, c)
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if !changed {
		_, err := m.SyncAttacks(ctx, c.Enabled[AttacksJail])
		return err
	}
	if err := m.exec(ctx, "--test"); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := m.exec(ctx, "reload"); err != nil {
		rb := tx.Rollback()
		_ = m.exec(ctx, "reload")
		return errors.Join(err, rb)
	}
	_, err = m.SyncAttacks(ctx, c.Enabled[AttacksJail])
	return err
}

// Unban lifts a ban in one jail, or in all when jail is empty.
func (m *Manager) Unban(ctx context.Context, ip, jail string) error {
	if net.ParseIP(ip) == nil {
		return fmt.Errorf("%q isn't an IP address", ip)
	}
	if jail == "" {
		return m.exec(ctx, "unban", ip)
	}
	return m.exec(ctx, "set", jail, "unbanip", ip)
}

// Ban bans an IP by hand; never this session's own or a loopback address.
func (m *Manager) Ban(ctx context.Context, jail, ip string) error {
	x := net.ParseIP(ip)
	if x == nil {
		return fmt.Errorf("%q isn't an IP address", ip)
	}
	if x.IsLoopback() {
		return errors.New("a loopback address can't be banned")
	}
	if c := net.ParseIP(sys.SSHClientIP()); c != nil && c.Equal(x) {
		return errors.New("that is your own address; refused")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_.-]+$`).MatchString(jail) {
		return errors.New("bad jail name")
	}
	return m.exec(ctx, "set", jail, "banip", ip)
}
