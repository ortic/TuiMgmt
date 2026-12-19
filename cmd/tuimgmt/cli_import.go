package main

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/runcloud"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// runImport is `tuimgmt import runcloud [copy]`: moving a server off RunCloud.
func runImport(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt import runcloud            what the import would do (only reads)
       tuimgmt import runcloud copy [app…]  copy the apps' files into /home/<user>/htdocs/<domain>,
                                            deploy keys into ~/.ssh, database users for localhost
RunCloud keeps serving the apps meanwhile; copy can run again to sync before the cutover`)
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
	sm, _, _ := managers(true) // only to list the installed PHP versions
	installed := sm.PHPVersions()

	type planned struct {
		app   runcloud.App
		site  sites.Site
		notes []string
		err   error
	}
	var plan []planned
	for _, a := range apps {
		vs := installed
		if len(vs) == 0 { // setup installs PHP: MinPHP or what the app has, if newer
			vs = []string{bootstrap.MinPHP}
			if a.PHPVersion != "" && bootstrap.ComparePHP(a.PHPVersion, bootstrap.MinPHP) > 0 {
				vs = append(vs, a.PHPVersion)
			}
		}
		s, notes, err := a.Site(vs)
		plan = append(plan, planned{a, s, notes, err})
	}

	if len(pos) == 0 || pos[0] == "plan" {
		for _, p := range plan {
			a := p.app
			fmt.Printf("%s (%s stack", a.Name, a.Stack)
			if a.PHPVersion != "" {
				fmt.Printf(", PHP %s", a.PHPVersion)
			}
			fmt.Printf(", user %s)\n  from %s\n", a.User, a.Root)
			if p.err != nil {
				fmt.Printf("  NOT IMPORTED: %v\n", p.err)
			} else {
				s := p.site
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
			for _, n := range append(p.notes, a.Notes...) {
				fmt.Println("  - " + n)
			}
			fmt.Println()
		}
		fmt.Println("Next: tuimgmt import runcloud copy (RunCloud keeps serving the apps)")
		return nil
	}
	if pos[0] != "copy" {
		return usage
	}
	if !sys.IsRoot() && !*dryRun {
		return fmt.Errorf("must run as root: sudo tuimgmt import runcloud copy")
	}
	c := &runcloud.Copier{R: r, F: f, Log: func(l string) { fmt.Println("  " + l) }}
	var failed []string
	for _, p := range plan {
		if len(pos) > 1 && !slices.Contains(pos[1:], p.app.Name) && !slices.Contains(pos[1:], p.site.Domain) {
			continue
		}
		if p.err != nil {
			fmt.Printf("%s: skipped: %v\n", p.app.Name, p.err)
			continue
		}
		fmt.Printf("%s → %s\n", p.app.Name, p.site.Dir())
		err := c.Copy(ctx, p.app, p.site)
		audit(*dryRun, "import runcloud copy "+p.app.Name+" → "+p.site.Dir(), err)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", p.app.Name, err)
			failed = append(failed, p.app.Name)
		}
	}
	printPlanned(d)
	if len(failed) > 0 {
		return fmt.Errorf("not copied: %s", strings.Join(failed, ", "))
	}
	return nil
}
