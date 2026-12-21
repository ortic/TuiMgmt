package main

import (
	"flag"
	"fmt"

	"tuimgmt/internal/storage"
)

// runStorage is `tuimgmt storage list | move <what…|all> <disk> | clean <what…>`:
// site homes, database files and backups on another disk.
func runStorage(args []string) error {
	usage := fmt.Errorf("usage: tuimgmt storage list [--size]\n" +
		"       tuimgmt storage move <home|mysql|postgresql|backups…|all> <disk folder, e.g. /mnt/data> [--dry-run]\n" +
		"       tuimgmt storage clean <home|mysql|postgresql|backups…|all>   (removes the old content after a move)")
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("storage "+args[0], flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change, change nothing")
	size := fs.Bool("size", false, "list: measure the folders (du)")
	pos := parseInterspersed(fs, args[1:])
	e, d, err := settingsEnv(*dryRun)
	if err != nil {
		return err
	}
	m := storage.NewManager(e.Runner, e.Files)
	m.Log = e.Log
	pick := func(names []string) ([]storage.Dir, error) {
		if len(names) == 1 && names[0] == "all" {
			return m.Dirs(ctx), nil
		}
		var ds []storage.Dir
		for _, n := range names {
			dir, err := m.Find(ctx, n)
			if err != nil {
				return nil, err
			}
			ds = append(ds, dir)
		}
		return ds, nil
	}
	switch args[0] {
	case "list":
		ss, err := m.List(ctx, *size)
		if err != nil {
			return err
		}
		for _, s := range ss {
			where := "this disk"
			if s.Target != "" {
				where = s.Target
				if !s.Mounted {
					where += " (NOT MOUNTED)"
				}
			}
			extra := ""
			if s.Size >= 0 {
				extra = "  " + storage.Human(s.Size)
			}
			if s.Old {
				extra += "  old content in " + s.Path + storage.OldSuffix
			}
			fmt.Printf("%-11s %-22s %s%s\n", s.Key, s.Path, where, extra)
		}
		return nil
	case "move":
		if len(pos) < 2 {
			return usage
		}
		disk := pos[len(pos)-1]
		ds, err := pick(pos[:len(pos)-1])
		if err != nil {
			return err
		}
		for _, dir := range ds {
			if *dryRun {
				size, free, err := m.Check(ctx, dir, disk)
				if err != nil {
					return fmt.Errorf("%s: %w", dir.Key, err)
				}
				fmt.Printf("%s: %s would go to %s (%s; %s free)\n", dir.Key, dir.Path, storage.Target(dir, disk), storage.Human(size), storage.Human(free))
				continue
			}
			if err := m.Move(ctx, dir, disk); err != nil {
				return fmt.Errorf("%s: %w", dir.Key, err)
			}
		}
		printPlanned(d)
		return nil
	case "clean":
		ds, err := pick(pos)
		if err != nil || len(ds) == 0 {
			return usage
		}
		for _, dir := range ds {
			if len(pos) == 1 && pos[0] == "all" && !e.Files.Exists(dir.Path+storage.OldSuffix) {
				continue
			}
			if err := m.Clean(ctx, dir); err != nil {
				return fmt.Errorf("%s: %w", dir.Key, err)
			}
		}
		printPlanned(d)
		return nil
	}
	return usage
}
