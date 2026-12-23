package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/runcloud"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

// runImport is `tuimgmt import runcloud [copy]`: moving a server off RunCloud.
func runImport(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt import runcloud            what the import would do (only reads)
       tuimgmt import runcloud skip [app|domain…]    leave apps or single domains out (before stage;
                                            without a name: list them); unskip takes them back in
       tuimgmt import runcloud copy [app…]  only copy the apps' files into /home/<user>/htdocs/<domain>,
                                            deploy keys into ~/.ssh, database users for localhost
       tuimgmt import runcloud stage        copy + tuimgmt's setup, PHP, sites and certificates,
                                            packages for the cutover and a rollback (RunCloud keeps serving)
       tuimgmt import runcloud check        tuimgmt's nginx on ports 18080/18443 next to RunCloud's, both asked
       tuimgmt import runcloud cutover      RunCloud stops, nginx/ufw/setup take over (rolled back if it fails)
       tuimgmt import runcloud rollback     back to RunCloud after a cutover
       tuimgmt import runcloud cleanup      remove RunCloud for good: packages, folders, ACLs, DB users for '%%'
Every step but cleanup can run again. Apps with the same folder become one site with all their domains`)
	if len(args) == 0 || args[0] != "runcloud" {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("import runcloud", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "copy: show what would change, change nothing")
	pos := parseInterspersed(fs, args[1:])

	var r sys.Runner = sys.ExecRunner{}
	var f sys.Files = sys.NewRealFiles("", sys.DefaultPaths().BackupDir)
	var d *sys.DryRunner
	if *dryRun {
		d = &sys.DryRunner{Inner: r}
		r, f = d, sys.DryFiles{Rec: d}
	}
	if !runcloud.Present(f) {
		return fmt.Errorf("no RunCloud here (%s is missing)", runcloud.NginxDir+"/conf.d")
	}
	apps, err := runcloud.Scan(f)
	if err != nil {
		return err
	}
	if len(pos) > 0 && (pos[0] == "skip" || pos[0] == "unskip") {
		return importSkip(f, apps, pos[1:], pos[0] == "unskip", *dryRun)
	}
	skip := runcloud.LoadState(f).Skip
	apps = runcloud.Merge(runcloud.Without(apps, skip))
	sm, _, _ := managers(true) // only to list the installed PHP versions
	installed := sm.PHPVersions()

	var plan []runcloud.Planned
	for _, a := range apps {
		vs := installed
		if len(vs) == 0 { // setup installs PHP: MinPHP or what the app has, if newer
			vs = []string{bootstrap.MinPHP}
			if a.PHPVersion != "" && bootstrap.ComparePHP(a.PHPVersion, bootstrap.MinPHP) > 0 {
				vs = append(vs, a.PHPVersion)
			}
		}
		s, notes, err := a.Site(vs)
		plan = append(plan, runcloud.Planned{App: a, Site: s, Notes: notes, Err: err})
	}

	if len(pos) == 0 || pos[0] == "plan" {
		for _, p := range plan {
			a := p.App
			fmt.Printf("%s (%s stack", a.Name, a.Stack)
			if a.PHPVersion != "" {
				fmt.Printf(", PHP %s", a.PHPVersion)
			}
			fmt.Printf(", user %s)\n  from %s\n", a.User, a.Root)
			if len(a.Merged) > 0 {
				fmt.Printf("  one site for %d RunCloud apps with this folder: %s\n", len(a.Merged)+1, strings.Join(append([]string{a.Name}, a.Merged...), ", "))
			}
			if p.Err != nil {
				fmt.Printf("  NOT IMPORTED: %v\n", p.Err)
			} else {
				s := p.Site
				fmt.Printf("  to   %s  (%s site", s.Dir(), s.Type)
				if s.PHPVersion != "" {
					fmt.Printf(", PHP %s", s.PHPVersion)
				}
				fmt.Printf(", upload %d MB", s.Upload())
				if s.MemoryMB > 0 {
					fmt.Printf(", memory %d MB", s.MemoryMB)
				}
				fmt.Printf(")\n  names %s\n", strings.Join(s.Names(), ", "))
				if db, u, _ := a.Database(); db != "" {
					fmt.Printf("  database %s (user %s) stays where it is\n", db, u)
				}
			}
			if p.Err == nil && p.Site.HTTPS && p.Site.CertPerName {
				for _, n := range p.Site.Names() {
					if why := sm.Certs.DNSProblem(ctx, n); why != "" {
						fmt.Printf("  - %s %s: it gets no certificate and stays on HTTP, the others aren't affected. Or leave it out: tuimgmt import runcloud skip %s\n", n, why, n)
					}
				}
			} else if p.Err == nil && p.Site.HTTPS {
				// One certificate for all names: a single one that doesn't
				// point here stops it.
				if err := sm.Certs.CheckDNS(ctx, p.Site.Names()); err != nil {
					fmt.Printf("  - NO CERTIFICATE like this: %v. Or leave a name out: tuimgmt import runcloud skip <domain>\n", err)
				}
			}
			for _, n := range append(p.Notes, a.Notes...) {
				fmt.Println("  - " + n)
			}
			fmt.Println()
		}
		if len(skip) > 0 {
			fmt.Printf("Left out (import runcloud skip): %s\n", strings.Join(skip, ", "))
		}
		st := runcloud.LoadState(f)
		fmt.Printf("Import phase: %s\n", cmp.Or(st.Phase, "not started"))
		fmt.Println("Next: " + map[string]string{"": "tuimgmt import runcloud stage (RunCloud keeps serving the apps)",
			runcloud.PhaseStaged:  "tuimgmt import runcloud check, then cutover",
			runcloud.PhaseCutover: "check the sites; then tuimgmt import runcloud cleanup (or rollback)",
			runcloud.PhaseCleaned: "nothing; the import is done"}[st.Phase])
		return nil
	}
	if !sys.IsRoot() && !*dryRun {
		return fmt.Errorf("must run as root: sudo tuimgmt import runcloud %s", pos[0])
	}
	if pos[0] != "copy" {
		if *dryRun {
			return fmt.Errorf("--dry-run only works with copy")
		}
		paths := sys.DefaultPaths()
		lock, err := sys.AcquireLock(paths.LockFile) // no TUI meanwhile
		if err != nil {
			return err
		}
		defer lock.Release()
		logf := func(l string) { fmt.Println("  " + l) }
		im := &runcloud.Importer{R: r, F: f, Log: logf, Plan: plan,
			Sites: func(r sys.Runner) *sites.Manager {
				sm := sitesOn(r, f)
				sm.Log = logf
				return sm
			},
			Setup:   func(ctx context.Context, r sys.Runner, o bootstrap.Options) error { return setupWith(ctx, r, f, o) },
			Options: bootstrap.Detected(r, f, paths.StateFile),
		}
		run := map[string]func(context.Context) error{"stage": im.Stage, "check": im.Check, "cutover": im.Cutover,
			"rollback": im.Rollback, "cleanup": im.Cleanup}[pos[0]]
		if run == nil {
			return usage
		}
		err = run(ctx)
		audit(false, "import runcloud "+pos[0], err)
		if err == nil {
			fmt.Printf("import runcloud %s: done\n", pos[0])
		}
		return err
	}
	c := &runcloud.Copier{R: r, F: f, Log: func(l string) { fmt.Println("  " + l) }}
	var failed []string
	for _, p := range plan {
		if len(pos) > 1 && !slices.ContainsFunc(pos[1:], func(n string) bool {
			return n == p.App.Name || n == p.Site.Domain || slices.Contains(p.App.Merged, n)
		}) {
			continue
		}
		if p.Err != nil {
			fmt.Printf("%s: skipped: %v\n", p.App.Name, p.Err)
			continue
		}
		fmt.Printf("%s → %s\n", p.App.Name, p.Site.Dir())
		err := c.Copy(ctx, p.App, p.Site)
		audit(*dryRun, "import runcloud copy "+p.App.Name+" → "+p.Site.Dir(), err)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", p.App.Name, err)
			failed = append(failed, p.App.Name)
		}
	}
	printPlanned(d)
	if len(failed) > 0 {
		return fmt.Errorf("not copied: %s", strings.Join(failed, ", "))
	}
	return nil
}

// importSkip changes or lists what the import leaves out.
func importSkip(f sys.Files, apps []runcloud.App, names []string, undo, dryRun bool) error {
	st := runcloud.LoadState(f)
	if len(names) > 0 {
		if dryRun {
			return fmt.Errorf("--dry-run only works with copy")
		}
		if !sys.IsRoot() {
			return fmt.Errorf("must run as root: sudo tuimgmt import runcloud skip")
		}
		verb := "skip "
		if undo {
			verb = "unskip "
		}
		err := runcloud.SetSkip(&st, apps, names, undo)
		if err == nil {
			err = st.Save(f)
		}
		audit(false, "import runcloud "+verb+strings.Join(names, " "), err)
		if err != nil {
			return err
		}
	}
	fmt.Println("Left out: " + cmp.Or(strings.Join(st.Skip, ", "), "nothing"))
	return nil
}

// sitesOn is managers' site manager on another runner (the import's
// StageRunner before the cutover).
func sitesOn(r sys.Runner, f sys.Files) *sites.Manager {
	sm, _, _ := managers(false)
	sup := supervisor.NewManager(r, f, false)
	sup.Log = sm.Log
	n := sites.NewManager(r, f, sup)
	n.PortMin, n.PortMax = sm.PortMin, sm.PortMax
	n.Certs = certs.NewManager(r, f, sm.Certs.Email)
	n.Certs.Log = sm.Log
	n.Certs.DNS = sm.Certs.DNS
	if n.DB = mariadb.NewIfInstalled(r, f); n.DB != nil {
		n.DB.Log = sm.Log
	}
	n.PG, n.Redis, n.Tasks = sm.PG, sm.Redis, sm.Tasks
	return n
}

// setupWith runs tuimgmt's setup (as `tuimgmt setup` does) on a runner.
func setupWith(ctx context.Context, r sys.Runner, f sys.Files, o bootstrap.Options) error {
	osr, err := sys.ReadOSRelease()
	if err != nil {
		return err
	}
	e := &bootstrap.Env{Paths: sys.DefaultPaths(), OS: osr, Version: version, Runner: r, Files: f}
	e.SSHPorts = sys.SSHPorts(ctx, r)
	steps := bootstrap.Steps(o)
	events := make(chan bootstrap.Event, 64)
	go func() { _ = bootstrap.Run(ctx, e, o, events) }()
	var final error
	for ev := range events {
		switch ev.Kind {
		case bootstrap.StepStarted:
			fmt.Printf("  -> [%d/%d] %s\n", ev.Step+1, len(steps), steps[ev.Step].Name)
		case bootstrap.LogLine:
			fmt.Println("       " + ev.Line)
		case bootstrap.Finished:
			final = ev.Err
		}
	}
	return final
}
