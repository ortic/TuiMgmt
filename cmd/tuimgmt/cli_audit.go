package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"tuimgmt/internal/sys"
)

// runAudit is `tuimgmt audit show`: the changes made with tuimgmt, oldest first.
func runAudit(args []string) error {
	if len(args) == 0 || args[0] != "show" {
		return fmt.Errorf("usage: tuimgmt audit show [-n N] [--user name] [--grep text] [--json]\n       the changes made with the TUI and the commands: when, who (and from where), what, result")
	}
	fs := flag.NewFlagSet("audit show", flag.ExitOnError)
	n := fs.Int("n", 50, "the last N records (0: all, with the rotated files)")
	user := fs.String("user", "", "only this user's")
	grep := fs.String("grep", "", "only records that contain this text")
	asJSON := fs.Bool("json", false, "one JSON object per line")
	_ = fs.Parse(args[1:])
	recs, err := readAudit(auditLogPath, *n, func(r sys.AuditRecord) bool {
		return (*user == "" || r.User == *user) && strings.Contains(strings.ToLower(r.Entry), strings.ToLower(*grep))
	})
	if err != nil {
		return err
	}
	return printAudit(os.Stdout, recs, *asJSON)
}

func printAudit(w io.Writer, recs []sys.AuditRecord, asJSON bool) error {
	enc := json.NewEncoder(w)
	for _, r := range recs {
		if asJSON {
			if err := enc.Encode(r); err != nil {
				return err
			}
			continue
		}
		who := r.User
		if r.From != "" {
			who += "@" + r.From
		}
		fmt.Fprintf(w, "%s  %-20s  %s\n", r.Time.Local().Format("2006-01-02 15:04:05"), who, r.Entry)
	}
	return nil
}

// readAudit returns the last n records keep accepts (all for n <= 0), oldest
// first. It reads the log and, as far as needed, the files logrotate made of
// it (path.1, path.2.gz, …).
func readAudit(path string, n int, keep func(sys.AuditRecord) bool) ([]sys.AuditRecord, error) {
	files := []string{path}
	old, _ := filepath.Glob(path + ".*")
	sort.Slice(old, func(i, j int) bool { return rotation(path, old[i]) < rotation(path, old[j]) })
	files = append(files, old...)
	var out []sys.AuditRecord // newest file first, each oldest first
	for i, f := range files {
		recs, err := readAuditFile(f, keep)
		if err != nil {
			if i == 0 && os.IsNotExist(err) {
				continue // nothing was changed since the rotation
			}
			return nil, err
		}
		out = append(recs, out...)
		if n > 0 && len(out) >= n {
			break
		}
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out, nil
}

// rotation is the number in path.N or path.N.gz.
func rotation(path, f string) int {
	var i int
	_, _ = fmt.Sscanf(strings.TrimSuffix(strings.TrimPrefix(f, path+"."), ".gz"), "%d", &i)
	return i
}

func readAuditFile(path string, keep func(sys.AuditRecord) bool) ([]sys.AuditRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		z, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		defer z.Close()
		r = z
	}
	var out []sys.AuditRecord
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if rec, ok := sys.ParseAuditLine(sc.Text()); ok && keep(rec) {
			out = append(out, rec)
		}
	}
	return out, sc.Err()
}
