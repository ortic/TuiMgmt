package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"tuimgmt/internal/backup"
	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// backupKeep is the number of backups per site from state.json.
func backupKeep(f sys.Files) int {
	if st, err := bootstrap.LoadState(f, sys.DefaultPaths().StateFile); err == nil && st.BackupKeep > 0 {
		return st.BackupKeep
	}
	return backup.DefaultKeep
}

// humanSize prints bytes short.
func humanSize(n int64) string {
	switch {
	case n < 0:
		return "?"
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
}

// runBackup is `tuimgmt backup …`.
func runBackup(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt backup run <domain>|--all [--keep N]
  list [<domain>]
  restore <domain> <time> [--files] [--db] [--replace]
      --files: unpack next to the site (<domain>.restored-<time>); --replace swaps it in
      --db: load the dump into the site's database (its tables are replaced)
  schedule on|off [--keep N]      daily at about 03:30, keeps N per site (default %d)
  remote set user@host:/path [--port 22] | remote off | remote key | remote sync
      copies the backups there with rsync over SSH after every "run --all";
      "key" prints the public key to put into the target's authorized_keys`, backup.DefaultKeep)
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("backup "+args[0], flag.ExitOnError)
	all := fs.Bool("all", false, "run: all sites")
	keep := fs.Int("keep", 0, "backups kept per site")
	files := fs.Bool("files", false, "restore: the files")
	db := fs.Bool("db", false, "restore: the database")
	port := fs.Int("port", 0, "remote set: SSH port of the target (default 22)")
	replace := fs.Bool("replace", false, "restore --files: put the restored files in place of the current ones")
	pos := parseInterspersed(fs, args[1:])
	sm, _, _ := managers(false)
	bm := backup.NewManager(sm.R, sm.F, sm.DB)
	bm.Log = func(l string) { fmt.Println("  " + l) }
	if *keep == 0 {
		*keep = backupKeep(sm.F)
	}
	site := func(d string) (sites.Site, error) {
		s, ok := sm.Get(d)
		if !ok {
			return s, fmt.Errorf("no site %s", d)
		}
		return s, nil
	}
	switch args[0] {
	case "run":
		var targets []sites.Site
		switch {
		case *all && len(pos) == 0:
			ss, err := sm.List()
			if err != nil {
				return err
			}
			for _, s := range ss {
				if s.Managed {
					targets = append(targets, s)
				}
			}
		case !*all && len(pos) == 1:
			s, err := site(pos[0])
			if err != nil {
				return err
			}
			targets = []sites.Site{s}
		default:
			return usage
		}
		var errs []error
		for _, s := range targets {
			b, err := bm.Run(ctx, s, *keep)
			audit(false, "backup "+s.Domain, err)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", s.Domain, err))
				fmt.Fprintf(os.Stderr, "backup of %s FAILED: %v\n", s.Domain, err)
				continue
			}
			fmt.Printf("%s: %s (%s)\n", s.Domain, b.Dir, humanSize(sizeOf(bm, s.Domain, b.Stamp)))
		}
		if *all {
			if r, ok := remoteOf(sm.F); ok {
				err := bm.Sync(ctx, r)
				audit(false, "backup sync to "+r.String(), err)
				if err != nil {
					errs = append(errs, fmt.Errorf("copy to %s: %w", r, err))
				} else {
					fmt.Println("copied to", r)
				}
			}
		}
		return errors.Join(errs...)
	case "remote":
		return runBackupRemote(ctx, bm, sm.F, pos, *port)
	case "list":
		var domains []string
		if len(pos) == 1 {
			domains = pos
		} else {
			ss, err := sm.List()
			if err != nil {
				return err
			}
			for _, s := range ss {
				domains = append(domains, s.Domain)
			}
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "SITE\tTIME\tSIZE\tCONTAINS")
		for _, d := range domains {
			bs, err := bm.List(d)
			if err != nil {
				return err
			}
			for _, b := range bs {
				var c []string
				if b.Files != "" {
					c = append(c, "files")
				}
				if b.DB != "" {
					c = append(c, "database")
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", d, b.Stamp, humanSize(b.Size), strings.Join(c, "+"))
			}
		}
		_ = w.Flush()
		if r, ok := remoteOf(sm.F); ok {
			fmt.Println("copied to:", r)
		}
		fmt.Println("daily schedule:", map[bool]string{true: "on", false: "off"}[bm.Scheduled()], "·", bm.Last(ctx).Summary())
		return nil
	case "restore":
		if len(pos) != 2 || (!*files && !*db) {
			return usage
		}
		s, err := site(pos[0])
		if err != nil {
			return err
		}
		b, err := bm.Get(s.Domain, pos[1])
		if err != nil {
			return err
		}
		if *files {
			dest, err := bm.RestoreFiles(ctx, s, b, *replace)
			audit(false, "backup restore files "+s.Domain+" "+b.Stamp, err)
			if err != nil {
				return err
			}
			fmt.Println("files restored to", dest)
			if *replace && s.Type == sites.Proxy {
				if _, ok := sm.Sup.Get(s.ProgramName()); ok {
					err = sm.Sup.Control(ctx, "restart", s.ProgramName())
				}
			}
			if err != nil {
				return err
			}
		}
		if *db {
			err := bm.RestoreDB(ctx, s, b)
			audit(false, "backup restore db "+s.Domain+" "+b.Stamp, err)
			if err != nil {
				return err
			}
			fmt.Println("database", s.DB, "restored")
		}
		return nil
	case "schedule":
		if len(pos) != 1 || (pos[0] != "on" && pos[0] != "off") {
			return usage
		}
		on := pos[0] == "on"
		err := bm.Schedule(ctx, on, sys.Executable(), *keep)
		if err == nil && on {
			err = bootstrap.UpdateState(sm.F, sys.DefaultPaths().StateFile, func(st *bootstrap.State) error {
				st.BackupKeep = *keep
				return nil
			})
		}
		audit(false, "backup schedule "+pos[0], err)
		return err
	}
	return usage
}

func sizeOf(bm *backup.Manager, domain, stamp string) int64 {
	b, err := bm.Get(domain, stamp)
	if err != nil {
		return -1
	}
	return b.Size
}

// remoteOf is the copy target from state.json.
func remoteOf(f sys.Files) (backup.Remote, bool) {
	st, err := bootstrap.LoadState(f, sys.DefaultPaths().StateFile)
	if err != nil || st.BackupRemote == "" {
		return backup.Remote{}, false
	}
	r, err := backup.ParseRemote(st.BackupRemote, st.BackupPort)
	return r, err == nil
}

func runBackupRemote(ctx context.Context, bm *backup.Manager, f sys.Files, pos []string, port int) error {
	usage := errors.New("usage: tuimgmt backup remote set user@host:/path [--port N] | off | key | sync")
	if len(pos) == 0 {
		return usage
	}
	save := func(target string, port int) error {
		return bootstrap.UpdateState(f, sys.DefaultPaths().StateFile, func(st *bootstrap.State) error {
			st.BackupRemote, st.BackupPort = target, port
			return nil
		})
	}
	switch pos[0] {
	case "key":
		k, err := bm.EnsureKey(ctx)
		if err == nil {
			fmt.Println(k)
		}
		return err
	case "set":
		if len(pos) != 2 {
			return usage
		}
		r, err := backup.ParseRemote(pos[1], port)
		if err != nil {
			return err
		}
		if err := bm.TestRemote(ctx, r); err != nil {
			k, _ := bm.EnsureKey(ctx)
			return fmt.Errorf("%w\nput this key into ~%s/.ssh/authorized_keys on %s, then try again:\n%s", err, r.User, r.Host, k)
		}
		err = save(r.String(), r.Port)
		audit(false, "backup remote set "+r.String(), err)
		if err == nil {
			fmt.Println("backups are copied to", r, "after every scheduled run; now: tuimgmt backup remote sync")
		}
		return err
	case "off":
		err := save("", 0)
		audit(false, "backup remote off", err)
		return err
	case "sync":
		r, ok := remoteOf(f)
		if !ok {
			return errors.New("no target: tuimgmt backup remote set user@host:/path")
		}
		err := bm.Sync(ctx, r)
		audit(false, "backup sync to "+r.String(), err)
		if err == nil {
			fmt.Println("copied to", r)
		}
		return err
	}
	return usage
}
