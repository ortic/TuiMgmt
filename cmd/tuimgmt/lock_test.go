package main

import (
	"strings"
	"testing"
)

func TestChanges(t *testing.T) {
	for line, want := range map[string]bool{
		"site list": false, "site add --domain a.ch": true, "site rm a.ch": true, "site rm --dry-run a.ch": false,
		"site nginx a.ch": false, "site nginx a.ch --set -": true, "site nginx a.ch --set=-": true,
		"app deploy x -": false, "app restart x": true, "app": false,
		"backup run --all": false, "backup restore a.ch 1": true, "backup schedule on": true, "backup list": false,
		"db dump x": false, "sftp mount": false, "sftp on x": true, "repair": true, "repair --dry-run": false,
		"setup --yes": false, "alerts check": false, "task run a.ch x": false, "task add a.ch x": true,
		"site auth a.ch": false, "site auth a.ch list": false, "site auth a.ch add u": true, "alerts off": true, "fw allow --port 1": true, "user keys x": false,
	} {
		f := strings.Fields(line)
		if got := changes(f[0], f[1:]); got != want {
			t.Errorf("%s: %v", line, got)
		}
	}
}
