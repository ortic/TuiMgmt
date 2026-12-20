package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/sys"
)

// runSetup is `tuimgmt setup`: the bootstrap without the TUI, for scripts.
func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	var (
		php       = fs.Bool("php", false, "install the latest PHP from packages.sury.org")
		phpVers   = fs.String("php-versions", "", "with --php: the versions to install, e.g. 8.3,8.5, or \"all\" (every one from "+bootstrap.MinPHP+" on); default: the latest")
		noMaria   = fs.Bool("no-mariadb", false, "don't install MariaDB (an installed one stays); a later run without --mariadb leaves it out too")
		maria     = fs.Bool("mariadb", false, "install MariaDB on a server set up with --no-mariadb")
		mysql     = fs.Bool("mysql", false, "Ubuntu's MySQL instead of MariaDB (Ubuntu only; not next to an installed MariaDB)")
		pg        = fs.Bool("postgres", false, "install PostgreSQL")
		rds       = fs.Bool("redis", false, "install Redis (ACL users per site)")
		noFW      = fs.Bool("no-firewall", false, "don't enable ufw")
		noUpdates = fs.Bool("no-auto-updates", false, "don't enable unattended-upgrades")
		email     = fs.String("email", "", "email address for Let's Encrypt")
		yes       = fs.Bool("yes", false, "really change the server (required unless --dry-run)")
		dryRun    = fs.Bool("dry-run", false, "show what would change, change nothing")
		force     = fs.Bool("force", false, "run on an OS that isn't "+sys.SupportedNames)
	)
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: tuimgmt setup [flags]\n\nInstalls and configures nginx, Supervisor, certbot, ufw, fail2ban, MariaDB (or MySQL with --mysql)\nunless --no-mariadb,\nand PHP, PostgreSQL, Redis if asked for. It can run again; what is already set up stays as it is.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if !*yes && !*dryRun {
		return fmt.Errorf("this changes the server; run again with --yes (or --dry-run)")
	}
	if *maria && *noMaria || *mysql && (*noMaria || *maria) {
		return fmt.Errorf("--mariadb, --mysql and --no-mariadb exclude each other")
	}
	paths := sys.DefaultPaths()
	// MariaDB as before: left out when an earlier setup left it out.
	det := bootstrap.Detected(sys.ExecRunner{}, sys.NewRealFiles("", ""), paths.StateFile)
	mariaOn := *maria || *mysql || !*noMaria && det.MariaDB
	o := bootstrap.Options{PHP: *php, MariaDB: mariaOn, MySQL: *mysql || det.MySQL && !*maria, Postgres: *pg, Redis: *rds, Firewall: !*noFW, AutoUpdates: !*noUpdates, Email: *email}
	switch v := strings.TrimSpace(*phpVers); {
	case v == "":
	case !*php:
		return fmt.Errorf("--php-versions needs --php")
	case v == "all":
		o.PHPAll = true
	default:
		for p := range strings.SplitSeq(v, ",") {
			p = strings.TrimSpace(p)
			if err := bootstrap.ValidPHPVersion(p); err != nil {
				return err
			}
			if bootstrap.ComparePHP(p, bootstrap.MinPHP) < 0 {
				return fmt.Errorf("PHP %s is too old: %s or newer", p, bootstrap.MinPHP)
			}
			o.PHPVersions = append(o.PHPVersions, p)
		}
	}

	osr, err := sys.ReadOSRelease()
	if err != nil {
		return err
	}
	lock, err := sys.AcquireLock(paths.LockFile)
	if err != nil {
		return err
	}
	defer lock.Release()

	e := newEnv(paths, osr, *dryRun)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Println("Pre-checks")
	checks := bootstrap.PreChecks(ctx, e, *force)
	for _, c := range checks {
		mark := map[bootstrap.Level]string{bootstrap.OK: "ok  ", bootstrap.Warn: "warn", bootstrap.Fail: "FAIL"}[c.Level]
		fmt.Printf("  [%s] %s %s\n", mark, c.Name, c.Detail)
	}
	if bootstrap.Blocked(checks) {
		return fmt.Errorf("pre-checks failed")
	}

	steps := bootstrap.Steps(o)
	events := make(chan bootstrap.Event, 64)
	go func() { _ = bootstrap.Run(ctx, e, o, events) }()
	var final error
	for ev := range events {
		switch ev.Kind {
		case bootstrap.StepStarted:
			fmt.Printf("\n==> [%d/%d] %s\n", ev.Step+1, len(steps), steps[ev.Step].Name)
		case bootstrap.LogLine:
			fmt.Println("    " + ev.Line)
		case bootstrap.StepDone:
			switch {
			case ev.Err != nil:
				fmt.Println("    FAILED:", ev.Err)
			case ev.Changed:
				fmt.Println("    -> changed")
			default:
				fmt.Println("    -> ok, nothing to change")
			}
		case bootstrap.Finished:
			final = ev.Err
		}
	}
	if final != nil {
		return final
	}
	if d, ok := e.Runner.(*sys.DryRunner); ok {
		fmt.Println("\nDry run, these changes would be made:")
		for _, p := range d.Planned() {
			fmt.Println("  " + p)
		}
		return nil
	}
	fmt.Println("\nThe server is set up. Start the TUI with: sudo tuimgmt")
	return nil
}

// newEnv builds the bootstrap environment for real or as a dry run.
func newEnv(paths sys.Paths, osr sys.OSRelease, dryRun bool) *bootstrap.Env {
	e := &bootstrap.Env{Paths: paths, OS: osr, DryRun: dryRun, Version: version}
	if dryRun {
		d := &sys.DryRunner{Inner: sys.ExecRunner{}}
		e.Runner, e.Files = d, sys.DryFiles{Rec: d}
	} else {
		e.Runner, e.Files = sys.ExecRunner{}, sys.NewRealFiles("", paths.BackupDir)
	}
	return e
}
