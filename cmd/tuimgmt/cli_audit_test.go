package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestReadAudit(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tuimgmt.log")
	write := func(name, content string) {
		t.Helper()
		b := []byte(content)
		if strings.HasSuffix(name, ".gz") {
			var buf bytes.Buffer
			z := gzip.NewWriter(&buf)
			_, _ = z.Write(b)
			_ = z.Close()
			b = buf.Bytes()
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("tuimgmt.log.2.gz", "2026-10-01T10:00:00Z anna@203.0.113.7 site add a.ch: ok\n")
	write("tuimgmt.log.1", "2026-11-01T10:00:00Z bob fw allow --port 443: ok\ngarbage\n")
	write("tuimgmt.log", "2026-12-01T10:00:00Z anna@203.0.113.7 site rm a.ch: failed: no site a.ch\n2026-12-02T10:00:00Z bob app restart b-ch: ok\n")
	all := func(sys.AuditRecord) bool { return true }

	recs, err := readAudit(p, 0, all)
	if err != nil || len(recs) != 4 {
		t.Fatalf("all: %v %+v", err, recs)
	}
	if recs[0].Entry != "site add a.ch: ok" || recs[3].Entry != "app restart b-ch: ok" {
		t.Errorf("not oldest first across the rotated files: %+v", recs)
	}
	if recs, _ := readAudit(p, 3, all); len(recs) != 3 || recs[0].User != "bob" || recs[0].Entry != "fw allow --port 443: ok" {
		t.Errorf("last 3: %+v", recs)
	}
	if recs, _ := readAudit(p, 1, all); len(recs) != 1 || recs[0].Entry != "app restart b-ch: ok" {
		t.Errorf("last 1: %+v", recs)
	}
	anna, _ := readAudit(p, 0, func(r sys.AuditRecord) bool { return r.User == "anna" })
	if len(anna) != 2 || anna[1].From != "203.0.113.7" {
		t.Errorf("anna: %+v", anna)
	}

	var out bytes.Buffer
	if err := printAudit(&out, anna, true); err != nil {
		t.Fatal(err)
	}
	if want := `{"time":"2026-12-01T10:00:00Z","user":"anna","from":"203.0.113.7","entry":"site rm a.ch: failed: no site a.ch"}`; !strings.Contains(out.String(), want) {
		t.Errorf("json: %s", out.String())
	}
	out.Reset()
	_ = printAudit(&out, recs[1:2], false)
	if !strings.Contains(out.String(), "bob") || !strings.Contains(out.String(), "fw allow --port 443: ok") {
		t.Errorf("text: %q", out.String())
	}

	// after a rotation, before the next change: only the old files
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if recs, err := readAudit(p, 0, all); err != nil || len(recs) != 2 {
		t.Errorf("without the current file: %v %+v", err, recs)
	}
	if recs, err := readAudit(filepath.Join(dir, "none.log"), 0, all); err != nil || len(recs) != 0 {
		t.Errorf("no log at all: %v %+v", err, recs)
	}
}

func TestAuditUsage(t *testing.T) {
	if err := runAudit(nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no usage: %v", err)
	}
}

func TestEveryChangeLeavesARecord(t *testing.T) {
	old := auditLogPath
	auditLogPath = filepath.Join(t.TempDir(), "tuimgmt.log")
	defer func() { auditLogPath = old }()
	t.Setenv("SUDO_USER", "anna")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")

	// a command that writes no record gets one, with its secrets masked
	err := audited([]string{"user", "passwd", "bob", "--password", "s3cret"}, func(args []string) error {
		if len(args) != 4 || args[0] != "passwd" {
			t.Errorf("args: %q", args)
		}
		return errors.New("no user bob")
	})
	if err == nil {
		t.Error("the command's error is lost")
	}
	// one that writes its own doesn't get a second
	_ = audited([]string{"site", "rm", "a.ch"}, func([]string) error {
		audit(false, "site rm a.ch", nil)
		return nil
	})
	// a dry run writes none
	audit(true, "site rm b.ch", nil)

	b, _ := os.ReadFile(auditLogPath)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 records, got:\n%s", b)
	}
	if !strings.HasSuffix(lines[0], " anna user passwd bob --password ***: failed: no user bob") {
		t.Errorf("record 1: %s", lines[0])
	}
	if !strings.HasSuffix(lines[1], " anna site rm a.ch: ok") {
		t.Errorf("record 2: %s", lines[1])
	}
	if strings.Contains(string(b), "s3cret") {
		t.Error("password in the audit log")
	}
}
