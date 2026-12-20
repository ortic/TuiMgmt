// Package logs finds the server's logs and reads them: the end of a file
// (without loading it whole), what was appended since (surviving log
// rotation), rotated .gz files and the systemd journal.
package logs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"tuimgmt/internal/sys"
)

// Source is one log: a file or a journalctl query.
type Source struct {
	Group   string
	Name    string
	Path    string   // a file; empty for the journal
	Journal []string // journalctl matches/options, e.g. ["-u", "mariadb"]
	Access  bool     // an nginx access log (statistics)
}

// Where says where the log is, for display.
func (s Source) Where() string {
	if s.Path != "" {
		return s.Path
	}
	return "journalctl " + strings.Join(s.Journal, " ")
}

// Logs reads logs. Root is prepended to every path (tests); empty on a server.
type Logs struct {
	R    sys.Runner
	Root string
}

func (l *Logs) path(p string) string { return filepath.Join(l.Root, p) }

func (l *Logs) exists(p string) bool {
	fi, err := os.Stat(l.path(p))
	return err == nil && fi.Mode().IsRegular()
}

func (l *Logs) glob(pattern string) []string {
	m, _ := filepath.Glob(l.path(pattern))
	out := make([]string, 0, len(m))
	for _, p := range m {
		rel, _ := filepath.Rel(l.Root, p)
		if l.Root == "" {
			rel = p
		} else {
			rel = "/" + rel
		}
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

// Discover lists the logs this server has, grouped.
func (l *Logs) Discover(auditLog string) []Source {
	var out []Source
	file := func(group, name, p string, access bool) {
		if l.exists(p) {
			out = append(out, Source{Group: group, Name: name, Path: p, Access: access})
		}
	}
	file("nginx", "access (all)", "/var/log/nginx/access.log", true)
	file("nginx", "error (all)", "/var/log/nginx/error.log", false)
	for _, p := range l.glob("/var/log/nginx/*.access.log") {
		d := strings.TrimSuffix(filepath.Base(p), ".access.log")
		file("Sites", d+" access", p, true)
		file("Sites", d+" error", "/var/log/nginx/"+d+".error.log", false)
	}
	for _, p := range l.glob("/var/log/supervisor/*.out.log") {
		prog := strings.TrimSuffix(filepath.Base(p), ".out.log")
		file("Apps", prog+" stdout", p, false)
		file("Apps", prog+" stderr", "/var/log/supervisor/"+prog+".err.log", false)
	}
	file("Services", "Supervisor", "/var/log/supervisor/supervisord.log", false)
	sqlName := "MariaDB"
	if !l.exists("/usr/sbin/mariadbd") && l.exists("/usr/sbin/mysqld") {
		sqlName = "MySQL"
	}
	if l.exists("/var/log/mysql/error.log") {
		file("Services", sqlName, "/var/log/mysql/error.log", false)
	} else if l.exists("/usr/sbin/mysqld") && sqlName == "MySQL" {
		out = append(out, Source{Group: "Services", Name: "MySQL", Journal: []string{"-u", "mysql"}})
	} else if l.exists("/usr/sbin/mariadbd") {
		out = append(out, Source{Group: "Services", Name: "MariaDB", Journal: []string{"-u", "mariadb"}})
	}
	for _, p := range l.glob("/var/log/php*-fpm*.log") {
		file("Services", strings.TrimSuffix(filepath.Base(p), ".log"), p, false)
	}
	file("Services", "fail2ban", "/var/log/fail2ban.log", false)
	file("Services", "certbot", "/var/log/letsencrypt/letsencrypt.log", false)
	if l.exists("/var/log/ufw.log") {
		file("Security", "Firewall (ufw)", "/var/log/ufw.log", false)
	} else {
		out = append(out, Source{Group: "Security", Name: "Firewall (ufw)", Journal: []string{"-k", "--grep", "UFW"}})
	}
	// OpenSSH ≥ 9.8 logs from sshd-session (and sshd-auth).
	out = append(out, Source{Group: "Security", Name: "SSH logins", Journal: []string{"_COMM=sshd", "_COMM=sshd-session", "_COMM=sshd-auth"}})
	if auditLog != "" {
		file("Security", "tuimgmt audit", auditLog, false)
	}
	file("System", "syslog", "/var/log/syslog", false)
	out = append(out, Source{Group: "System", Name: "journal (all)", Journal: []string{}})
	return out
}

// Rotated lists the older files of a log, newest first: access.log.1,
// access.log.2.gz, …
func (l *Logs) Rotated(p string) []string {
	type f struct {
		n int
		p string
	}
	var fs []f
	for _, m := range l.glob(p + ".*") {
		suf := strings.TrimSuffix(strings.TrimPrefix(m, p+"."), ".gz")
		if n, err := strconv.Atoi(suf); err == nil {
			fs = append(fs, f{n, m})
		}
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].n < fs[j].n })
	out := make([]string, len(fs))
	for i, x := range fs {
		out[i] = x.p
	}
	return out
}

// Pos is how far a followed file has been read.
type Pos struct {
	Inode  uint64
	Offset int64
}

const (
	chunk    = 64 << 10
	maxBack  = 32 << 20 // never read more than this from the end of a file
	maxAhead = 4 << 20  // per poll; when more was written, skip to the last part
)

func inode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// Tail returns the last n lines of a file and the position after them.
// .gz files are decompressed (they can't be read from the end).
func (l *Logs) Tail(p string, n int) ([]string, Pos, error) {
	fh, err := os.Open(l.path(p))
	if err != nil {
		return nil, Pos{}, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return nil, Pos{}, err
	}
	if strings.HasSuffix(p, ".gz") {
		zr, err := gzip.NewReader(fh)
		if err != nil {
			return nil, Pos{}, err
		}
		lines, err := lastLines(zr, n)
		return lines, Pos{}, err
	}
	size := fi.Size()
	start := size
	var buf []byte
	for start > 0 && bytes.Count(buf, []byte{'\n'}) <= n && size-start < maxBack {
		step := min(int64(chunk), start)
		start -= step
		b := make([]byte, step)
		if _, err := fh.ReadAt(b, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, Pos{}, err
		}
		buf = append(b, buf...)
	}
	// An unfinished last line is read with the next poll.
	end := size
	if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
		end = start + int64(i) + 1
		buf = buf[:i+1]
	} else if start == 0 {
		end, buf = 0, nil
	}
	lines := split(buf)
	if start > 0 && len(lines) > 0 {
		lines = lines[1:] // cut in the middle
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, Pos{Inode: inode(fi), Offset: end}, nil
}

// Since returns the complete lines written after pos. When the file was
// rotated or truncated it starts at the beginning of the new file and
// reports rotated.
func (l *Logs) Since(p string, pos Pos) (lines []string, next Pos, rotated bool, err error) {
	fh, err := os.Open(l.path(p))
	if err != nil {
		return nil, pos, false, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return nil, pos, false, err
	}
	ino := inode(fi)
	if ino != pos.Inode || fi.Size() < pos.Offset {
		rotated, pos = true, Pos{Inode: ino}
	}
	if fi.Size() == pos.Offset {
		return nil, pos, rotated, nil
	}
	from := pos.Offset
	skipped := false
	if fi.Size()-from > maxAhead {
		from, skipped = fi.Size()-maxAhead, true
	}
	b := make([]byte, fi.Size()-from)
	if _, err := fh.ReadAt(b, from); err != nil && !errors.Is(err, io.EOF) {
		return nil, pos, rotated, err
	}
	i := bytes.LastIndexByte(b, '\n')
	if i < 0 {
		return nil, pos, rotated, nil
	}
	lines = split(b[:i+1])
	if skipped && len(lines) > 0 {
		lines[0] = "… (skipped, too much at once)"
	}
	return lines, Pos{Inode: ino, Offset: from + int64(i) + 1}, rotated, nil
}

func lastLines(r io.Reader, n int) ([]string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	ring := make([]string, 0, n)
	for sc.Scan() {
		if len(ring) == n {
			ring = ring[1:]
		}
		ring = append(ring, Clean(sc.Text()))
	}
	return ring, sc.Err()
}

func split(b []byte) []string {
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	for i, x := range lines {
		lines[i] = Clean(x)
	}
	return lines
}

// Clean makes a log line safe to print: no escape sequences or other
// control characters (a log can contain anything a client sent), tabs
// become spaces.
func Clean(s string) string {
	s = strings.TrimSuffix(s, "\r")
	ok := true
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == unicode.ReplacementChar {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			b.WriteRune('·')
		case r == unicode.ReplacementChar:
			b.WriteRune('?')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Journal returns the last n entries of a journalctl query and the cursor
// to continue from.
func (l *Logs) Journal(ctx context.Context, args []string, n int) ([]string, string, error) {
	a := append(append([]string{}, args...), "-n", strconv.Itoa(n))
	return l.journal(ctx, a)
}

// JournalSince returns the entries after cursor.
func (l *Logs) JournalSince(ctx context.Context, args []string, cursor string) ([]string, string, error) {
	if cursor == "" {
		return l.Journal(ctx, args, 200)
	}
	// journalctl takes either --since or a cursor; the cursor is later anyway
	var a []string
	for _, x := range args {
		if !strings.HasPrefix(x, "--since=") {
			a = append(a, x)
		}
	}
	lines, c, err := l.journal(ctx, append(a, "--after-cursor="+cursor))
	if c == "" {
		c = cursor
	}
	return lines, c, err
}

func (l *Logs) journal(ctx context.Context, args []string) ([]string, string, error) {
	a := append([]string{"--no-pager", "-q", "-o", "short-iso", "--show-cursor"}, args...)
	res, err := l.R.Query(ctx, "journalctl", a...)
	var lines []string
	cursor := ""
	for _, x := range strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n") {
		switch {
		case strings.HasPrefix(x, "-- cursor:"):
			cursor = strings.TrimSpace(strings.TrimPrefix(x, "-- cursor:"))
		case x == "" || x == "-- No entries --":
		default:
			lines = append(lines, Clean(x))
		}
	}
	// --grep without a match exits 1 with nothing but the cursor; that
	// isn't an error.
	var ee *sys.ExitError
	if err != nil && !(errors.As(err, &ee) && len(lines) == 0 && strings.TrimSpace(res.Stderr) == "") {
		return nil, "", err
	}
	return lines, cursor, nil
}

// Level is how a line is highlighted.
type Level int

const (
	Plain Level = iota
	Good
	Warn
	Bad
)

var (
	reStatus = regexp.MustCompile(`" ([1-5]\d\d) `)
	reBad    = regexp.MustCompile(`(?i)\b(error|errors|crit|critical|alert|emerg|fatal|panic|failed|failure|denied|refused)\b|\] Ban |\[UFW BLOCK\]|Invalid user`)
	reWarn   = regexp.MustCompile(`(?i)\b(warn|warning|notice)\b|\] Found `)
	reGood   = regexp.MustCompile(`\] Unban |Accepted (publickey|password|keyboard-interactive)|\bsuccess\b`)
)

// Classify picks the highlighting of a line: HTTP 5xx/4xx in access logs,
// errors and warnings, fail2ban bans, SSH logins.
func Classify(line string) Level {
	if m := reStatus.FindStringSubmatch(line); m != nil {
		switch m[1][0] {
		case '5':
			return Bad
		case '4':
			return Warn
		default:
			return Plain
		}
	}
	switch {
	case reGood.MatchString(line):
		return Good
	case reBad.MatchString(line):
		return Bad
	case reWarn.MatchString(line):
		return Warn
	}
	return Plain
}

// String names a level.
func (lv Level) String() string {
	return [...]string{"plain", "good", "warn", "bad"}[lv]
}

// Count is one entry of a top list.
type Count struct {
	Key string
	N   int
}

// Stats summarizes nginx access log lines (combined format).
type Stats struct {
	Lines   int
	IPs     []Count
	Paths   []Count
	Status  []Count
	Skipped int // lines that aren't in the combined format
}

var reAccess = regexp.MustCompile(`^(\S+) \S+ \S+ \[([^\]]+)\] "(?:[A-Z]+ )?(\S*)[^"]*" (\d{3}) `)

// AccessStats counts IPs, paths (without query) and status codes of the
// lines whose time passes keep (nil: all).
func AccessStats(lines []string, keep func(ts string) bool, top int) Stats {
	ips, paths, status := map[string]int{}, map[string]int{}, map[string]int{}
	var st Stats
	for _, l := range lines {
		m := reAccess.FindStringSubmatch(l)
		if m == nil {
			st.Skipped++
			continue
		}
		if keep != nil && !keep(m[2]) {
			continue
		}
		st.Lines++
		ips[m[1]]++
		p, _, _ := strings.Cut(m[3], "?")
		paths[p]++
		status[m[4]]++
	}
	st.IPs, st.Paths, st.Status = topN(ips, top), topN(paths, top), topN(status, top)
	return st
}

func topN(m map[string]int, n int) []Count {
	out := make([]Count, 0, len(m))
	for k, v := range m {
		out = append(out, Count{k, v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// AccessTime is the time format of nginx access logs.
const AccessTime = "02/Jan/2006:15:04:05 -0700"

// Size is the size of a log file; -1 for the journal or a missing file.
func (l *Logs) Size(p string) int64 {
	if p == "" {
		return -1
	}
	fi, err := os.Stat(l.path(p))
	if err != nil {
		return -1
	}
	return fi.Size()
}
