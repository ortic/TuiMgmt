package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"tuimgmt/internal/sys"
)

// reads are the subcommands that don't change the configuration, or that
// may take long and don't touch it (backups); they run at any time.
var reads = map[string][]string{
	"site": {"list"},
	// deploy locks by itself, after it has read the binary from stdin
	"app":      {"list", "deploy"},
	"cert":     {"list"},
	"fw":       {"list"},
	"ban":      {"list", "attacks"},
	"user":     {"list", "keys"},
	"sftp":     {"list", "mount"},
	"php":      {"list"},
	"settings": {"list"},
	"storage":  {"list"},
	"task":     {"list", "log", "run"},
	"alerts":   {"status", "check", "test"},
	"audit":    {"show"},
}

// changes tells whether a command needs the change lock. Not here: setup
// (takes it itself), db (single statements, dumps), update and status (reads).
func changes(cmd string, args []string) bool {
	if slices.ContainsFunc(args, func(a string) bool {
		return slices.Contains([]string{"-h", "-help", "--help", "-dry-run", "--dry-run", "--dry-run=true"}, a)
	}) {
		return false
	}
	switch cmd {
	case "repair":
		return true
	case "import": // stage and cutover run the setup, which takes the lock itself
		return slices.ContainsFunc(args, func(a string) bool {
			return slices.Contains([]string{"copy", "rollback", "cleanup", "skip", "unskip"}, a)
		})
	case "backup":
		return len(args) > 0 && (args[0] == "restore" || args[0] == "schedule")
	}
	rs, ok := reads[cmd]
	if !ok || len(args) == 0 || slices.Contains(rs, args[0]) {
		return false
	}
	if cmd == "site" && args[0] == "nginx" { // without --set it only prints
		return slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(strings.TrimLeft(a, "-"), "set") })
	}
	if cmd == "site" && args[0] == "auth" {
		return slices.ContainsFunc(args[1:], func(a string) bool { return a == "add" || a == "rm" || a == "off" })
	}
	return true
}

// lockChanges waits until no other tuimgmt changes the server.
func lockChanges() (func(), error) {
	ctx, cancel := signalCtx()
	defer cancel()
	l, err := sys.LockChanges(ctx, sys.DefaultPaths().ChangeLock, func(s string) { fmt.Fprintln(os.Stderr, s) })
	if err != nil {
		return nil, err
	}
	return l.Release, nil
}
