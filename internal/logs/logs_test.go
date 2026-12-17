package logs

import (
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func write(t *testing.T, root, p, content string) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, root, p, content string) {
	t.Helper()
	fh, err := os.OpenFile(filepath.Join(root, p), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	fh.WriteString(content)
}

func TestDiscover(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"/var/log/nginx/access.log", "/var/log/nginx/error.log",
		"/var/log/nginx/shop.ch.access.log", "/var/log/nginx/shop.ch.error.log",
		"/var/log/supervisor/shop-ch.out.log", "/var/log/supervisor/shop-ch.err.log", "/var/log/supervisor/supervisord.log",
		"/var/log/php8.6-fpm.log", "/var/log/fail2ban.log", "/var/log/tuimgmt.log", "/usr/sbin/mariadbd"} {
		write(t, root, p, "x\n")
	}
	l := &Logs{Root: root}
	var got []string
	for _, s := range l.Discover("/var/log/tuimgmt.log") {
		got = append(got, s.Group+"/"+s.Name+"="+s.Where())
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{
		"nginx/access (all)=/var/log/nginx/access.log",
		"Sites/shop.ch access=/var/log/nginx/shop.ch.access.log",
		"Sites/shop.ch error=/var/log/nginx/shop.ch.error.log",
		"Apps/shop-ch stderr=/var/log/supervisor/shop-ch.err.log",
		"Services/MariaDB=journalctl -u mariadb",
		"Services/php8.6-fpm=/var/log/php8.6-fpm.log",
		"Security/Firewall (ufw)=journalctl -k --grep UFW",
		"Security/SSH logins=journalctl _COMM=sshd _COMM=sshd-session _COMM=sshd-auth",
		"Security/tuimgmt audit=/var/log/tuimgmt.log",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "syslog") || strings.Contains(all, "certbot") {
		t.Errorf("listed a missing file:\n%s", all)
	}
}

func TestTailAndFollow(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 20000; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	write(t, root, "/a.log", b.String()+"partial")
	l := &Logs{Root: root}
	lines, pos, err := l.Tail("/a.log", 3)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(lines, ",") != "line 19998,line 19999,line 20000" {
		t.Fatalf("tail: %q", lines)
	}
	appendTo(t, root, "/a.log", " done\nnext\n")
	lines, pos, rot, err := l.Since("/a.log", pos)
	if err != nil || rot || strings.Join(lines, ",") != "partial done,next" {
		t.Fatalf("since: %q %v %v", lines, rot, err)
	}
	lines, _, _, _ = l.Since("/a.log", pos)
	if len(lines) != 0 {
		t.Fatalf("nothing new expected: %q", lines)
	}
	// logrotate: move away, new file.
	os.Rename(filepath.Join(root, "/a.log"), filepath.Join(root, "/a.log.1"))
	write(t, root, "/a.log", "fresh\n")
	lines, _, rot, err = l.Since("/a.log", pos)
	if err != nil || !rot || strings.Join(lines, ",") != "fresh" {
		t.Fatalf("after rotation: %q %v %v", lines, rot, err)
	}
	// copytruncate: same inode, smaller.
	write(t, root, "/b.log", "one\ntwo\nthree\n")
	_, pos, _ = l.Tail("/b.log", 10)
	os.Truncate(filepath.Join(root, "/b.log"), 0)
	appendTo(t, root, "/b.log", "four\n")
	lines, _, rot, _ = l.Since("/b.log", pos)
	if !rot || strings.Join(lines, ",") != "four" {
		t.Fatalf("after truncate: %q %v", lines, rot)
	}
}

func TestTailSmallAndGz(t *testing.T) {
	root := t.TempDir()
	write(t, root, "/s.log", "a\nb\n")
	l := &Logs{Root: root}
	lines, pos, _ := l.Tail("/s.log", 10)
	if strings.Join(lines, ",") != "a,b" || pos.Offset != 4 {
		t.Fatalf("%q %+v", lines, pos)
	}
	fh, _ := os.Create(filepath.Join(root, "/s.log.2.gz"))
	zw := gzip.NewWriter(fh)
	zw.Write([]byte("old1\nold2\nold3\n"))
	zw.Close()
	fh.Close()
	write(t, root, "/s.log.1", "older\n")
	if got := l.Rotated("/s.log"); strings.Join(got, ",") != "/s.log.1,/s.log.2.gz" {
		t.Fatalf("rotated: %q", got)
	}
	lines, _, err := l.Tail("/s.log.2.gz", 2)
	if err != nil || strings.Join(lines, ",") != "old2,old3" {
		t.Fatalf("gz: %q %v", lines, err)
	}
}

func TestClean(t *testing.T) {
	if got := Clean("GET /\x1b]52;c;evil\x07 \x1b[31mred\tx\r"); strings.ContainsAny(got, "\x1b\x07\t\r") {
		t.Fatalf("escape left in %q", got)
	}
	if Clean("plain ü") != "plain ü" {
		t.Fatal("changed a clean line")
	}
}

func TestJournal(t *testing.T) {
	r := &sys.FakeRunner{}
	r.On("journalctl --no-pager -q -o short-iso --show-cursor -u mariadb -n 100",
		sys.Result{Stdout: "2026-12-16T10:00:00+0100 h mariadbd[1]: ready\n-- cursor: s=abc\n"})
	r.On("journalctl --no-pager -q -o short-iso --show-cursor -u mariadb --after-cursor=s=abc",
		sys.Result{Stdout: ""})
	r.On("journalctl --no-pager -q -o short-iso --show-cursor -k --grep UFW -n 5",
		sys.Result{ExitCode: 1, Stdout: "-- cursor: s=x;i=1\n"})
	l := &Logs{R: r}
	if lines, _, err := l.Journal(context.Background(), []string{"-k", "--grep", "UFW"}, 5); err != nil || len(lines) != 0 {
		t.Fatalf("no match: %q %v", lines, err)
	}
	lines, c, err := l.Journal(context.Background(), []string{"-u", "mariadb"}, 100)
	if err != nil || len(lines) != 1 || c != "s=abc" {
		t.Fatalf("%q %q %v", lines, c, err)
	}
	lines, c, err = l.JournalSince(context.Background(), []string{"-u", "mariadb"}, c)
	if err != nil || len(lines) != 0 || c != "s=abc" {
		t.Fatalf("since: %q %q %v", lines, c, err)
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]Level{
		`1.2.3.4 - - [16/Dec/2026:10:00:00 +0100] "GET / HTTP/1.1" 200 12 "-" "curl"`:    Plain,
		`1.2.3.4 - - [16/Dec/2026:10:00:00 +0100] "GET /x HTTP/1.1" 404 12 "-" "curl"`:   Warn,
		`1.2.3.4 - - [16/Dec/2026:10:00:00 +0100] "GET /err HTTP/1.1" 502 12 "-" "curl"`: Bad,
		`2026/12/16 10:00:00 [error] 12#12: connect() failed`:                            Bad,
		`2026-12-16 10:00:00,1 fail2ban.actions [1]: NOTICE  [sshd] Ban 5.6.7.8`:         Bad,
		`2026-12-16 10:00:00,1 fail2ban.actions [1]: NOTICE  [sshd] Unban 5.6.7.8`:       Good,
		`Dec 16 h sshd-session[9]: Accepted publickey for root from 1.2.3.4 port 5 ssh2`: Good,
		`[Warning] Aborted connection`:                                                   Warn,
		`app started on 8001`:                                                            Plain,
	}
	for line, want := range cases {
		if got := Classify(line); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
}

func TestAccessStats(t *testing.T) {
	lines := []string{
		`1.1.1.1 - - [16/Dec/2026:10:00:00 +0100] "GET /a?x=1 HTTP/1.1" 200 1 "-" "-"`,
		`1.1.1.1 - - [16/Dec/2026:10:00:01 +0100] "GET /a HTTP/1.1" 404 1 "-" "-"`,
		`2.2.2.2 - - [16/Dec/2026:09:00:00 +0100] "POST /b HTTP/1.1" 200 1 "-" "-"`,
		`garbage`,
	}
	st := AccessStats(lines, nil, 5)
	if st.Lines != 3 || st.Skipped != 1 || st.IPs[0] != (Count{"1.1.1.1", 2}) || st.Paths[0] != (Count{"/a", 2}) || st.Status[0] != (Count{"200", 2}) {
		t.Fatalf("%+v", st)
	}
	st = AccessStats(lines, func(ts string) bool { return strings.Contains(ts, ":10:") }, 5)
	if st.Lines != 2 {
		t.Fatalf("filtered: %+v", st)
	}
}
