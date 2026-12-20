package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

// Every task of the TUI leaves a record with its result; a dry run leaves none.
func TestTasksAreAudited(t *testing.T) {
	t.Setenv("SUDO_USER", "anna")
	t.Setenv("SSH_CONNECTION", "203.0.113.7 50000 192.0.2.1 22")
	root := t.TempDir()
	d := Deps{Runner: &sys.FakeRunner{}, Paths: sys.PathsUnder(root)}
	run := func(d Deps, title string, err error) opMsg {
		t.Helper()
		msg, ok := runTask(d, "sites", title, func(context.Context, func(string)) error { return err })().(opMsg)
		if !ok {
			t.Fatal("no opMsg")
		}
		return msg
	}
	run(d, "Delete a.ch", nil)
	run(d, "Restart b-ch", errors.New("no such\nprogram"))
	b, _ := os.ReadFile(d.Paths.AuditLog)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 records, got:\n%s", b)
	}
	if r, ok := sys.ParseAuditLine(lines[0]); !ok || r.User != "anna" || r.From != "203.0.113.7" || r.Entry != "Delete a.ch: ok" {
		t.Errorf("record 1: %+v", r)
	}
	if r, _ := sys.ParseAuditLine(lines[1]); r.Entry != "Restart b-ch: failed: no such program" {
		t.Errorf("record 2: %+v", r)
	}

	dry := d
	dry.DryRun, dry.Runner = true, &sys.DryRunner{Inner: &sys.FakeRunner{}}
	run(dry, "Delete c.ch", nil)
	if b2, _ := os.ReadFile(d.Paths.AuditLog); string(b2) != string(b) {
		t.Errorf("a dry run was audited:\n%s", b2)
	}

	// a log that can't be written doesn't fail the change, and says so
	bad := d
	bad.Paths.AuditLog = filepath.Join(d.Paths.AuditLog, "below-a-file")
	msg := run(bad, "Delete d.ch", nil)
	if msg.err != nil || !strings.Contains(strings.Join(msg.logs, "\n"), "can't write the audit log") {
		t.Errorf("err %v, logs %q", msg.err, msg.logs)
	}
}
