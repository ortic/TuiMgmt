package main

import (
	"flag"
	"fmt"
)

// runRepair is `tuimgmt repair`: what older versions wrote is brought up to
// date (after an update of tuimgmt). `tuimgmt setup` does the same.
func runRepair(args []string) error {
	fs := flag.NewFlagSet("repair", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change, change nothing")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: tuimgmt repair [--dry-run]")
	}
	ctx, cancel := signalCtx()
	defer cancel()
	sm, _, d := managers(*dryRun)
	n, err := sm.Repair(ctx)
	audit(*dryRun, "repair", err)
	printPlanned(d)
	if err == nil {
		fmt.Printf("%d changes\n", n)
	}
	return err
}
