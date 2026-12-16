package main

import (
	"flag"
	"fmt"

	"tuimgmt/internal/selfupdate"
	"tuimgmt/internal/sys"
)

// runUpdate is `tuimgmt update [--check] [--version v1.2.0]`.
func runUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	check := fs.Bool("check", false, "only tell whether the release differs from this binary")
	ver := fs.String("version", "latest", "the release to install, e.g. v1.2.0")
	_ = fs.Parse(args)
	base, err := selfupdate.BaseURL(*ver)
	if err != nil {
		return err
	}
	ctx, cancel := signalCtx()
	defer cancel()
	u := &selfupdate.Updater{Base: base, Exe: sys.Executable(), Key: selfupdate.ReleaseKey(), Log: func(l string) { fmt.Println("  " + l) }}
	r, err := u.Update(ctx, *check)
	if !*check {
		audit(false, "update to "+*ver, err)
	}
	switch {
	case err != nil:
		return err
	case r.Updated:
		fmt.Printf("updated %s → %s; a running tuimgmt keeps the old version until it is started again\n", version, r.Version)
		fmt.Println("now bring the sites' configuration up to date: sudo tuimgmt repair")
	case r.Available:
		fmt.Printf("%s (%s) differs from the release %s: sudo tuimgmt update\n", u.Exe, version, *ver)
	default:
		fmt.Printf("up to date (%s)\n", version)
	}
	return nil
}
