package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"tuimgmt/internal/alerts"
	"tuimgmt/internal/backup"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/status"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
	"tuimgmt/internal/uikit"
)

// runStatus is `tuimgmt status [--json]`. It only reads, takes no lock and
// asks nothing that would keep others from working: tuimgmt-fleet calls it
// every few minutes.
func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "one line of JSON")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: tuimgmt status [--json]")
	}
	ctx, cancel := signalCtx()
	defer cancel()
	ctx, tcancel := context.WithTimeout(ctx, 40*time.Second)
	defer tcancel()
	s := gatherStatus(ctx)
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(s)
	}
	printStatus(os.Stdout, s)
	return nil
}

func gatherStatus(ctx context.Context) status.Status {
	paths := sys.DefaultPaths()
	// no managers(): its log lines would end up in the JSON
	var f sys.Files = sys.NewRealFiles("", paths.BackupDir)
	r := baseRunner(f, nil)
	sup := supervisor.NewManager(r, f, false)
	host, _ := sys.ReadHostInfo()
	in := alerts.Inputs{Now: time.Now(), DiskTotal: host.DiskTotal, DiskAvail: host.DiskAvail}
	in.Services, _ = sys.ServiceStates(ctx, r)
	in.Apps, _ = sup.Status(ctx)
	in.Certs = certs.NewManager(r, f, "").Installed()
	bm := backup.NewManager(r, f, nil)
	in.BackupScheduled, in.Backup = bm.Scheduled(), bm.Last(ctx)
	in.Tasks, _ = tasks.NewManager(r, f).List(ctx, "")
	ss, _ := sites.NewManager(r, f, sup).List()
	ps, _ := sup.List()

	s := buildStatus(host, in, ss, ps)
	s.Version, s.Setup = version, paths.Bootstrapped()
	if osr, err := sys.ReadOSRelease(); err == nil {
		s.OS = osr.PrettyName
	}
	if n, err := sys.PendingUpgrades(ctx, r); err == nil {
		s.Updates = &n
	}
	return s
}

// buildStatus puts what was read into the format. Lists are never null.
func buildStatus(h sys.HostInfo, in alerts.Inputs, ss []sites.Site, ps []supervisor.Program) status.Status {
	s := status.Status{
		Schema: status.Schema, Time: in.Now.UTC().Truncate(time.Second), Host: h.Hostname,
		UptimeSeconds: int64(h.Uptime.Seconds()), CPUs: h.CPUs, Load: h.Load,
		MemTotal: h.MemTotal, MemAvailable: h.MemAvailable, DiskTotal: h.DiskTotal, DiskAvail: h.DiskAvail,
		RebootRequired: h.RebootRequired,
		Services:       []status.Service{}, Sites: []status.Site{}, Apps: []status.App{},
		Certs: []status.Cert{}, Problems: []status.Problem{},
	}
	for _, x := range in.Services {
		if x.Installed {
			s.Services = append(s.Services, status.Service{Name: x.Label, State: x.Active})
		}
	}
	for _, x := range ss {
		s.Sites = append(s.Sites, status.Site{Domain: x.Domain, Aliases: x.Aliases, Type: string(x.Type), HTTPS: x.HTTPS, Enabled: x.Enabled})
	}
	for _, p := range ps {
		a := status.App{Name: p.Name}
		for i, x := range in.Apps[p.Name] {
			if i == 0 || a.State == "RUNNING" {
				a.State = x.State
			}
		}
		s.Apps = append(s.Apps, a)
	}
	for _, c := range in.Certs {
		s.Certs = append(s.Certs, status.Cert{Name: c.Name, DaysLeft: c.DaysLeft(in.Now)})
	}
	for _, p := range alerts.Problems(in) {
		s.Problems = append(s.Problems, status.Problem(p))
	}
	return s
}

func printStatus(w io.Writer, s status.Status) {
	row := func(k, f string, a ...any) { fmt.Fprintf(w, "%-10s %s\n", k, fmt.Sprintf(f, a...)) }
	row("Host", "%s (%s), up %s", s.Host, s.OS, uikit.HumanDuration(time.Duration(s.UptimeSeconds)*time.Second))
	row("Load", "%.2f %.2f %.2f (%d CPUs)", s.Load[0], s.Load[1], s.Load[2], s.CPUs)
	row("Memory", "%d%% of %s", status.Percent(s.MemTotal, s.MemAvailable), uikit.HumanBytes(s.MemTotal))
	row("Disk /", "%d%% of %s", status.Percent(s.DiskTotal, s.DiskAvail), uikit.HumanBytes(s.DiskTotal))
	row("Sites", "%d", len(s.Sites))
	row("Apps", "%d/%d running", s.Running(), len(s.Apps))
	if n, ok := s.NextExpiry(); ok {
		row("Certs", "%d, the next expires in %d days", len(s.Certs), n)
	}
	up := []string{"unknown"}
	if s.Updates != nil {
		up[0] = fmt.Sprintf("%d packages", *s.Updates)
	}
	if s.RebootRequired {
		up = append(up, "reboot required")
	}
	row("Updates", "%s", strings.Join(up, ", "))
	row("tuimgmt", "%s", s.Version)
	if !s.Setup {
		fmt.Fprintln(w, "⚠ this server isn't set up yet: tuimgmt setup")
	}
	for _, p := range s.Problems {
		fmt.Fprintln(w, "⚠", p.Text)
	}
	if s.Setup && len(s.Problems) == 0 {
		fmt.Fprintln(w, "no problems")
	}
}
