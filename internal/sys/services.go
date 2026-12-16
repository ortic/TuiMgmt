package sys

import (
	"context"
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
	{Unit: "mariadb.service", Label: "MariaDB"},
	{Unit: "fail2ban.service", Label: "fail2ban"},
	{Unit: "certbot.timer", Label: "certbot renewal"},
}

// ServiceStates asks systemd about the core services and every PHP-FPM version.
func ServiceStates(ctx context.Context, r Runner) ([]ServiceState, error) {
	units := append([]ServiceState(nil), CoreServices...)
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
