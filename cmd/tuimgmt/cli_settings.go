package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/docker"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

func settingsEnv(dryRun bool) (*bootstrap.Env, *sys.DryRunner, error) {
	osr, err := sys.ReadOSRelease()
	if err != nil {
		return nil, nil, err
	}
	e := newEnv(sys.DefaultPaths(), osr, dryRun)
	e.Log = func(l string) { fmt.Println(l) }
	d, _ := e.Runner.(*sys.DryRunner)
	return e, d, nil
}

// runPHP is `tuimgmt php list|install [version]|remove <version>`.
func runPHP(args []string) error {
	usage := fmt.Errorf("usage: tuimgmt php list | install [version…|all] | remove <version> [--dry-run]\n(sites switch versions with: tuimgmt site php <domain> <version>)")
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("php "+args[0], flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change, change nothing")
	pos := parseInterspersed(fs, args[1:])
	sm, _, _ := managers(false)
	used := map[string][]string{}
	if ss, err := sm.List(); err == nil {
		for _, s := range ss {
			if s.Type == sites.PHP {
				used[s.PHPVersion] = append(used[s.PHPVersion], s.Domain)
			}
		}
	}
	installed := sm.PHPVersions()
	switch args[0] {
	case "list":
		st, _ := bootstrap.LoadState(sys.NewRealFiles("", ""), sys.DefaultPaths().StateFile)
		for _, v := range installed {
			def := ""
			if v == st.PHPVersion {
				def = " (default)"
			}
			fmt.Printf("%s%s  sites: %s\n", v, def, strings.Join(used[v], " "))
		}
		if len(installed) == 0 {
			fmt.Println("PHP isn't installed")
		}
		if av := bootstrap.AvailablePHP(ctx, sys.ExecRunner{}); len(av) > 0 {
			fmt.Println("available:", strings.Join(av, " "))
		}
		return nil
	case "install":
		e, d, err := settingsEnv(*dryRun)
		if err != nil {
			return err
		}
		if len(pos) == 1 && pos[0] == "all" {
			got, err := bootstrap.InstallAllPHP(ctx, e)
			if err == nil {
				fmt.Println("PHP", strings.Join(got, ", "), "is installed")
			}
			audit(*dryRun, "php install all", err)
			printPlanned(d)
			return err
		}
		want := pos
		if len(want) == 0 {
			want = []string{""} // the latest
		}
		for _, v := range want {
			got, err := bootstrap.InstallPHP(ctx, e, v)
			if err == nil {
				fmt.Println("PHP", got, "is installed")
			}
			audit(*dryRun, "php install "+got, err)
			if err != nil {
				printPlanned(d)
				return err
			}
		}
		printPlanned(d)
		return nil
	case "remove":
		if len(pos) != 1 {
			return usage
		}
		v := pos[0]
		if len(used[v]) > 0 {
			return fmt.Errorf("PHP %s is used by %s: move them first (tuimgmt site php <domain> <version>)", v, strings.Join(used[v], ", "))
		}
		e, d, err := settingsEnv(*dryRun)
		if err != nil {
			return err
		}
		err = bootstrap.RemovePHP(ctx, e, v, installed)
		audit(*dryRun, "php remove "+v, err)
		printPlanned(d)
		return err
	}
	return usage
}

// runSettings is `tuimgmt settings …`.
func runSettings(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt settings list
  email <address|"">          Let's Encrypt email
  ports <from> <to>           range for new apps' ports
  auto-updates on|off         unattended security updates
  upgrade                     install all pending updates now
  mariadb on                  install MariaDB (sites get a database with --db); again: repair its set-up
  mysql on                    the same with Ubuntu's MySQL instead (Ubuntu only; not next to MariaDB)
  postgres on                 install PostgreSQL (sites get a database with --pg)
  redis on                    install Redis (sites get a user with --redis); again: repair its ACL setup
  redis shared on|off         let apps in without a site's user (on after a RunCloud import)
  docker on                   install Docker (apps as images: site add --docker <image>); again: repair its set-up`)
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("settings "+args[0], flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change, change nothing")
	pos := parseInterspersed(fs, args[1:])
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	if args[0] == "list" {
		st, err := bootstrap.LoadState(sys.NewRealFiles("", ""), sys.DefaultPaths().StateFile)
		if err != nil {
			return fmt.Errorf("state: %w (was the setup run?)", err)
		}
		lo, hi := st.Ports()
		fmt.Printf("email         %s\nports         %d-%d\nauto-updates  %v\nphp           %s\n", st.Email, lo, hi,
			bootstrap.AutoUpdatesOn(ctx, sys.ExecRunner{}), st.PHPVersion)
		if _, err := os.Stat("/var/run/reboot-required"); err == nil {
			fmt.Println("reboot        required")
		}
		r, f := sys.ExecRunner{}, sys.NewRealFiles("", "")
		if fl := mariadb.Detect(f); fl != nil {
			fmt.Printf("%-13s installed\n", fl.Key)
		}
		if pg := postgres.NewManager(r, f); pg.Installed() {
			fmt.Printf("postgres      %s\n", pg.Version(ctx))
		}
		if rd := redis.NewManager(r, f); rd.Installed() {
			shared := ""
			if rd.Shared() {
				shared = "  (shared: apps get in without a site's user)"
			}
			fmt.Printf("redis         %s%s\n", rd.Version(ctx), shared)
		}
		if dk := docker.NewManager(r, f); dk.Installed() {
			fmt.Printf("docker        %s\n", dk.Version(ctx))
		}
		return nil
	}
	e, d, err := settingsEnv(*dryRun)
	if err != nil {
		return err
	}
	switch args[0] {
	case "email":
		err = bootstrap.SetEmail(ctx, e, arg(0))
	case "ports":
		lo, e1 := strconv.Atoi(arg(0))
		hi, e2 := strconv.Atoi(arg(1))
		if e1 != nil || e2 != nil {
			return usage
		}
		err = bootstrap.SetPorts(e, lo, hi)
	case "auto-updates":
		if arg(0) != "on" && arg(0) != "off" {
			return usage
		}
		err = bootstrap.SetAutoUpdates(ctx, e, arg(0) == "on")
	case "mariadb", "mysql", "postgres", "redis", "docker":
		if args[0] == "redis" && arg(0) == "shared" && (arg(1) == "on" || arg(1) == "off") {
			err = bootstrap.SetRedisShared(ctx, e, arg(1) == "on")
			break
		}
		if arg(0) != "on" {
			return usage
		}
		switch args[0] {
		case "mariadb", "mysql":
			err = bootstrap.InstallDB(ctx, e, mariadb.FlavorByKey(args[0]))
		case "postgres":
			err = bootstrap.InstallPostgres(ctx, e)
		case "docker":
			err = bootstrap.InstallDocker(ctx, e)
		default:
			err = bootstrap.InstallRedis(ctx, e)
		}
	case "upgrade":
		err = bootstrap.Upgrade(ctx, e)
		if _, e := os.Stat("/var/run/reboot-required"); e == nil && err == nil {
			fmt.Println("A reboot is needed to finish.")
		}
	default:
		return usage
	}
	audit(*dryRun, "settings "+strings.Join(args, " "), err)
	printPlanned(d)
	return err
}
