package sys

import (
	"context"
	"slices"
	"strings"
)

// ServiceState is the systemd state of one unit.
type ServiceState struct {
	Unit      string // nginx.service
	Label     string // nginx
	Installed bool   // false when systemd doesn't know the unit
	Active    string // active, inactive, failed, activating, ...
	Sub       string // running, exited, dead, waiting, ...
}

// CoreServices are the units the dashboard always shows.
var CoreServices = []ServiceState{
	{Unit: "nginx.service", Label: "nginx"},
	{Unit: "supervisor.service", Label: "Supervisor"},
	{Unit: "fail2ban.service", Label: "fail2ban"},
	{Unit: "certbot.timer", Label: "certbot renewal"},
}

// OptionalServices are shown when they are installed.
var OptionalServices = []ServiceState{
	{Unit: "mariadb.service", Label: "MariaDB"},
	{Unit: "mysql.service", Label: "MySQL"}, // MariaDB's packages make it an alias: shown only without MariaDB
	{Unit: "postgresql.service", Label: "PostgreSQL"},
	{Unit: "redis-server.service", Label: "Redis"},
}

// ServiceStates asks systemd about the core services, the optional ones
// that are installed and every PHP-FPM version.
func ServiceStates(ctx context.Context, r Runner) ([]ServiceState, error) {
	units, err := serviceStates(ctx, r)
	n := len(CoreServices)
	out := units[:n:n]
	for _, u := range units[n:] {
		if u.Unit == "mysql.service" && slices.ContainsFunc(units, func(o ServiceState) bool { return o.Unit == "mariadb.service" && o.Installed }) {
			continue
		}
		if u.Installed || !slices.ContainsFunc(OptionalServices, func(o ServiceState) bool { return o.Unit == u.Unit }) {
			out = append(out, u)
		}
	}
	return out, err
}

func serviceStates(ctx context.Context, r Runner) ([]ServiceState, error) {
	units := append(append([]ServiceState(nil), CoreServices...), OptionalServices...)
	if res, err := r.Query(ctx, "systemctl", "list-units", "--all", "--type=service",
		"--no-legend", "--plain", "php*-fpm.service"); err == nil {
		units = append(units, ParsePHPFPMUnits(res.Stdout)...)
	}
	args := []string{"show", "--property=Id,LoadState,ActiveState,SubState"}
	for _, u := range units {
		args = append(args, u.Unit)
	}
	res, err := r.Query(ctx, "systemctl", args...)
	if err != nil {
		return units, err
	}
	blocks := ParseSystemctlShow(res.Stdout)
	for i := range units {
		if i >= len(blocks) {
			break
		}
		b := blocks[i]
		units[i].Installed = b["LoadState"] != "" && b["LoadState"] != "not-found"
		units[i].Active = b["ActiveState"]
		units[i].Sub = b["SubState"]
	}
	return units, nil
}

// ParsePHPFPMUnits picks php*-fpm services out of `systemctl list-units --plain --no-legend`.
func ParsePHPFPMUnits(s string) []ServiceState {
	var out []ServiceState
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasPrefix(f[0], "php") || !strings.HasSuffix(f[0], "-fpm.service") {
			continue
		}
		out = append(out, ServiceState{Unit: f[0], Label: strings.TrimSuffix(f[0], ".service")})
	}
	return out
}

// ParseSystemctlShow splits `systemctl show` output into one map per unit.
func ParseSystemctlShow(s string) []map[string]string {
	var out []map[string]string
	cur := map[string]string{}
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
			cur = map[string]string{}
		}
	}
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			cur[k] = v
		}
	}
	flush()
	return out
}

// FirewallStatus returns "active", "inactive" or "" (unknown, e.g. not root or ufw missing).
func FirewallStatus(ctx context.Context, r Runner) string {
	res, err := r.Query(ctx, "ufw", "status")
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Status:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
