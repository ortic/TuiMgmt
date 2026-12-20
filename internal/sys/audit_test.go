package sys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaskArgs(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"site auth a.ch add bob --password s3cret", "site auth a.ch add bob --password ***"},
		{"site auth a.ch add bob --password=s3cret", "site auth a.ch add bob --password=***"},
		{"user passwd bob -pass s3cret --force", "user passwd bob -pass *** --force"},
		{"alerts set https://hooks.example.com/services/T0/B0/s3cret?x=1", "alerts set https://hooks.example.com/***"},
		{"alerts set --webhook https://hooks.example.com/s3cret", "alerts set --webhook ***"},
		{"backup remote set sftp://bob:s3cret@backup.example.com/srv", "backup remote set sftp://backup.example.com/***"},
		{"app edit a-ch --env API_TOKEN=s3cret DEBUG=1", "app edit a-ch --env API_TOKEN=*** DEBUG=***"},
		{"x --target=https://u:s3cret@h.ch/p", "x --target=https://h.ch/***"},
		{"backup restic set --repo s3:host/bucket --access-key AK --secret-key s3cret", "backup restic set --repo s3:host/bucket --access-key *** --secret-key ***"},
		{"fw allow --port 443 --from 10.0.0.0/8", "fw allow --port 443 --from 10.0.0.0/8"},
		{"site add --domain a.ch --type php", "site add --domain a.ch --type php"},
	} {
		got := MaskArgs(strings.Fields(c.in))
		if got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
		if strings.Contains(got, "s3cret") {
			t.Errorf("secret left in %q", got)
		}
	}
	if got := MaskArgs([]string{"task", "add", "a.ch", "line one\nline two"}); strings.Contains(got, "\n") {
		t.Errorf("newline kept: %q", got)
	}
	if got := MaskArgs([]string{strings.Repeat("ä", 500)}); len([]rune(got)) != 121 {
		t.Errorf("long argument not cut: %d", len([]rune(got)))
	}
}

func TestAuditAppendsParsableLines(t *testing.T) {
	t.Setenv("SUDO_USER", "anna")
	t.Setenv("SSH_CONNECTION", "203.0.113.7 50000 192.0.2.1 22")
	p := filepath.Join(t.TempDir(), "log", "tuimgmt.log")
	before := Audited()
	if err := Audit(p, "site add a.ch", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := Audit(p, "db query --write shop: insert\ninto t", "failed: no\nsuch table"); err != nil {
		t.Fatal(err)
	}
	if Audited() != before+2 {
		t.Errorf("Audited() = %d, want %d", Audited(), before+2)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	b, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines (newlines in a record become spaces), got %q", b)
	}
	r, ok := ParseAuditLine(lines[0])
	if !ok || r.User != "anna" || r.From != "203.0.113.7" || r.Entry != "site add a.ch: ok" || r.Time.IsZero() {
		t.Errorf("record 1: %+v %v", r, ok)
	}
	if r, _ := ParseAuditLine(lines[1]); r.Entry != "db query --write shop: insert into t: failed: no such table" {
		t.Errorf("record 2: %q", r.Entry)
	}
	for _, bad := range []string{"", "not a record", "yesterday anna x: ok"} {
		if _, ok := ParseAuditLine(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestAuditReportsWhatItCannotWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := Audited()
	if err := Audit(filepath.Join(dir, "file", "tuimgmt.log"), "x", "ok"); err == nil {
		t.Error("no error for a log below a file")
	}
	if Audited() != before {
		t.Error("a failed write was counted")
	}
}

func TestWhoWithoutSSH(t *testing.T) {
	t.Setenv("SUDO_USER", "")
	t.Setenv("USER", "root")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")
	if got := Who(); got != "root" {
		t.Errorf("Who() = %q", got)
	}
}
