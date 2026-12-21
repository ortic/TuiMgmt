package main

import (
	"bufio"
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
// backupNoLocal tells whether run --all only makes restic snapshots
// (schedule on --no-local): sites too big for a second copy on the disk.
func backupNoLocal(f sys.Files) bool {
	st, err := bootstrap.LoadState(f, sys.DefaultPaths().StateFile)
	return err == nil && st.BackupNoLocal
}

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
	usage := fmt.Errorf(`usage: tuimgmt backup run <domain>|--all [--keep N] [--no-local]
  list [<domain>]
  restore <domain> <time> [--files] [--db] [--replace] [--to <other domain>]
      --files: unpack next to the site (<domain>.restored-<time>); --replace swaps it in
      --db: load the dump into the site's database (its tables are replaced)
      --to: into another site instead (e.g. a copy for staging; the backup's site may
      be gone): it keeps its own .env and database user
  schedule on|off [--keep N] [--no-local|--local]   daily at about 03:30, keeps N per site (default %d)
      --no-local: run --all only makes restic snapshots, no archives in /var/backups
      (for sites the disk can't hold twice); --local: archives again
  remote set user@host:/path [--port 22] | remote off | remote key | remote sync
      copies the backups there with rsync over SSH after every "run --all";
      "key" prints the public key to put into the target's authorized_keys
  restic set <repository> [--port 22] [--s3-id ID]  (s3: the secret key is read from stdin)
      repository: /path, sftp:user@host:/path, s3:https://host/bucket[/prefix], rest:https://host/path
  restic off | password | sync | list [<domain>] | fetch <domain> <time> | snapshots
      after every "run --all" each site's folder and database go into the repository:
      encrypted and incremental (only what changed is stored); keep the password somewhere else!
      fetch brings a backup of "list" back, then "restore" it as usual
  restic ls <snapshot> | fetch <snapshot> <domain> <time>   snapshots of older versions`, backup.DefaultKeep)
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
	port := fs.Int("port", 0, "remote set, restic set sftp: SSH port of the target (default 22)")
	s3id := fs.String("s3-id", "", "restic set s3: access key ID (the secret key comes on stdin)")
	to := fs.String("to", "", "restore: into this site instead of the backup's own")
	replace := fs.Bool("replace", false, "restore --files: put the restored files in place of the current ones")
	noLocal := fs.Bool("no-local", false, "run --all, schedule on: only restic snapshots, no archives in /var/backups")
	local := fs.Bool("local", false, "schedule on: archives in /var/backups again (undoes --no-local)")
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
			targets = backup.SiteTargets(ss)
		case !*all && len(pos) == 1:
			s, err := site(pos[0])
			if err != nil {
				return err
			}
			targets = []sites.Site{s}
		default:
			return usage
		}
		onlyRestic := *all && (*noLocal || backupNoLocal(sm.F))
		if onlyRestic && !bm.ResticOn() {
			return errors.New("--no-local needs a restic repository: tuimgmt backup restic set …")
		}
		var errs []error
		for _, s := range targets {
			if onlyRestic {
				break
			}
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
			if r, ok := remoteOf(sm.F); ok && !onlyRestic {
				err := bm.Sync(ctx, r)
				audit(false, "backup sync to "+r.String(), err)
				if err != nil {
					errs = append(errs, fmt.Errorf("copy to %s: %w", r, err))
				} else {
					fmt.Println("copied to", r)
				}
			}
			if bm.ResticOn() {
				err := bm.ResticSync(ctx, targets, *keep)
				audit(false, "backup restic sync", err)
				if err != nil {
					errs = append(errs, fmt.Errorf("restic: %w", err))
				} else {
					fmt.Println("restic snapshots made")
				}
			}
		}
		return errors.Join(errs...)
	case "remote":
		return runBackupRemote(ctx, bm, sm.F, pos, *port)
	case "restic":
		return runBackupRestic(ctx, bm, sm, pos, *port, *s3id, *keep)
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
		if bm.ResticOn() {
			fmt.Println("restic:", resticOf(sm.F))
		}
		fmt.Println("daily schedule:", map[bool]string{true: "on", false: "off"}[bm.Scheduled()], "·", bm.Last(ctx).Summary())
		return nil
	case "restore":
		if len(pos) != 2 || (!*files && !*db) {
			return usage
		}
		target := pos[0]
		if *to != "" {
			target = *to
		}
		s, err := site(target)
		if err != nil {
			return err
		}
		b, err := bm.Get(pos[0], pos[1])
		if err != nil {
			return err
		}
		what := b.Site + " " + b.Stamp
		if b.Site != s.Domain {
			what += " to " + s.Domain
		}
		if *files {
			dest, err := bm.RestoreFiles(ctx, s, b, *replace)
			audit(false, "backup restore files "+what, err)
			if err != nil {
				return err
			}
			fmt.Println("files restored to", dest)
			if *replace && s.Type == sites.Proxy {
				if p, ok := sm.Sup.Get(s.ProgramName()); ok && p.Site == s.Domain {
					err = sm.Sup.Control(ctx, "restart", s.ProgramName())
				}
			}
			if err != nil {
				return err
			}
		}
		if *db {
			err := bm.RestoreDB(ctx, s, b)
			audit(false, "backup restore db "+what, err)
			if err != nil {
				return err
			}
			fmt.Println("database", s.DB+s.PG, "restored")
		}
		return nil
	case "schedule":
		if len(pos) != 1 || (pos[0] != "on" && pos[0] != "off") {
			return usage
		}
		on := pos[0] == "on"
		if *noLocal && *local {
			return errors.New("--no-local or --local, not both")
		}
		if on && *noLocal && !bm.ResticOn() {
			return errors.New("--no-local needs a restic repository: tuimgmt backup restic set …")
		}
		err := bm.Schedule(ctx, on, sys.Executable(), *keep)
		if err == nil && on {
			err = bootstrap.UpdateState(sm.F, sys.DefaultPaths().StateFile, func(st *bootstrap.State) error {
				st.BackupKeep = *keep
				if *noLocal || *local {
					st.BackupNoLocal = *noLocal
				}
				return nil
			})
		}
		if err == nil && on && backupNoLocal(sm.F) {
			fmt.Println("daily: restic snapshots only (no archives in " + backup.Root + ")")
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
		bm.Log = nil // only the key on stdout, for $(tuimgmt backup remote key)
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

// resticOf is the restic repository as state.json shows it.
func resticOf(f sys.Files) string {
	st, _ := bootstrap.LoadState(f, sys.DefaultPaths().StateFile)
	if st.BackupRestic == "" {
		return "set"
	}
	return st.BackupRestic
}

func runBackupRestic(ctx context.Context, bm *backup.Manager, sm *sites.Manager, pos []string, port int, s3id string, keep int) error {
	usage := errors.New("usage: tuimgmt backup restic set <repository> [--port N] [--s3-id ID] | off | password | sync | list [<domain>] | fetch <domain> <time> | snapshots | ls <snapshot> | fetch <snapshot> <domain> <time>")
	f := sm.F
	if len(pos) == 0 {
		return usage
	}
	need := func() error {
		if !bm.ResticOn() {
			return errors.New("no restic repository: tuimgmt backup restic set <repository>")
		}
		return nil
	}
	switch pos[0] {
	case "set":
		if len(pos) != 2 {
			return usage
		}
		var s3key string
		if strings.HasPrefix(pos[1], "s3:") {
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			s3key = strings.TrimSpace(line)
		}
		r, err := backup.ParseRestic(pos[1], port, s3id, s3key)
		if err != nil {
			return err
		}
		err = bm.ResticSet(ctx, r)
		if err != nil && strings.HasPrefix(r.Repo, "sftp:") {
			if k, kerr := bm.EnsureKey(ctx); kerr == nil {
				err = fmt.Errorf("%w\nthe server logs in with this key (into authorized_keys on the target):\n%s", err, k)
			}
		}
		if err == nil {
			err = bootstrap.UpdateState(f, sys.DefaultPaths().StateFile, func(st *bootstrap.State) error {
				st.BackupRestic = r.Display()
				return nil
			})
		}
		audit(false, "backup restic set "+r.Display(), err)
		if err == nil {
			fmt.Println("restic repository", r.Display(), "is ready; a snapshot is made after every scheduled run")
			fmt.Println("keep its password somewhere else (without it nothing restores): tuimgmt backup restic password")
		}
		return err
	case "off":
		err := bm.ResticOff()
		if err == nil {
			err = bootstrap.UpdateState(f, sys.DefaultPaths().StateFile, func(st *bootstrap.State) error {
				st.BackupRestic = ""
				return nil
			})
		}
		audit(false, "backup restic off", err)
		if err == nil {
			fmt.Println("no more snapshots; the repository and", backup.ResticPass, "stay")
		}
		return err
	case "password":
		p, err := bm.ResticPassword()
		if err == nil {
			fmt.Println(p)
		}
		return err
	case "sync":
		if err := need(); err != nil {
			return err
		}
		ss, err := sm.List()
		if err != nil {
			return err
		}
		err = bm.ResticSync(ctx, backup.SiteTargets(ss), keep)
		audit(false, "backup restic sync", err)
		if err == nil {
			fmt.Println("restic snapshots made")
		}
		return err
	case "list":
		if len(pos) > 2 {
			return usage
		}
		if err := need(); err != nil {
			return err
		}
		domain := ""
		if len(pos) == 2 {
			domain = pos[1]
		}
		list, err := bm.ResticBackups(ctx, domain)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "SITE\tTIME\tCONTAINS")
		for _, b := range list {
			c := []string{}
			if b.Parts[backup.FilesName] != "" {
				c = append(c, "files")
			}
			if b.Parts[backup.DBName] != "" || b.Parts[backup.PGName] != "" {
				c = append(c, "database")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", b.Site, b.Stamp, strings.Join(c, "+"))
		}
		return w.Flush()
	case "snapshots":
		if err := need(); err != nil {
			return err
		}
		ss, err := bm.ResticSnapshots(ctx)
		if err != nil {
			return err
		}
		for _, s := range ss {
			what := "all backups (older version: ls, fetch <snapshot> …)"
			if d, local, ok := s.Site(); ok {
				what = d + " " + local
			}
			fmt.Printf("%s  %s  %s\n", s.ID, s.Time.Local().Format("2006-01-02 15:04:05"), what)
		}
		return nil
	case "ls":
		if len(pos) != 2 {
			return usage
		}
		if err := need(); err != nil {
			return err
		}
		list, err := bm.ResticFiles(ctx, pos[1])
		if err != nil {
			return err
		}
		for _, l := range list {
			d, t, _ := strings.Cut(l, "/")
			fmt.Println(d, t)
		}
		return nil
	case "fetch":
		if len(pos) != 3 && len(pos) != 4 {
			return usage
		}
		if err := need(); err != nil {
			return err
		}
		var b backup.Backup
		var err error
		if len(pos) == 3 {
			b, err = bm.ResticFetchSite(ctx, pos[1], pos[2])
		} else {
			b, err = bm.ResticFetch(ctx, pos[1], pos[2], pos[3])
		}
		audit(false, "backup restic fetch "+strings.Join(pos[len(pos)-2:], " "), err)
		if err == nil {
			fmt.Printf("%s is back; now e.g.: tuimgmt backup restore %s %s --files --db\n", b.Dir, b.Site, b.Stamp)
		}
		return err
	}
	return usage
}
