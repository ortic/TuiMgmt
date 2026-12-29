package attacks

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/logs"
)

var t0 = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

func line(ip string, at time.Time, path, status, agent string) string {
	return fmt.Sprintf(`%s - - [%s] "GET %s HTTP/1.1" %s 153 "-" "%s"`, ip, at.Format(timeFmt), path, status, agent)
}

// run gives the paths to a detector, step apart, and returns the verdicts.
func run(t *testing.T, step time.Duration, status string, paths ...string) []Verdict {
	t.Helper()
	d := NewDetector()
	var out []Verdict
	for i, p := range paths {
		r, ok := Parse(line("192.0.2.7", t0.Add(time.Duration(i)*step), p, status, "Mozilla/5.0"))
		if !ok {
			t.Fatalf("not parsed: %s", p)
		}
		if v, ok := d.Add(r); ok {
			out = append(out, v)
		}
	}
	return out
}

func many(n int, format string) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

func TestParse(t *testing.T) {
	r, ok := Parse(`2001:db8::1 - anna b [29/Dec/2026:10:00:00 +0100] "POST /a?b=1 HTTP/2.0" 404 5 "https://x.ch/\x22" "curl \"x\""`)
	if !ok || r.IP != "2001:db8::1" || r.Path != "/a?b=1" || r.Status != "404" || !strings.HasPrefix(r.Agent, "curl") {
		t.Fatalf("%v %+v", ok, r)
	}
	for _, l := range []string{"", "x", line("127.0.0.1", t0, "/", "404", "x"), line("evil", t0, "/", "404", "x")} {
		if _, ok := Parse(l); ok {
			t.Errorf("parsed %q", l)
		}
	}
}

func TestAttacks(t *testing.T) {
	// One request every 10 minutes, under no name.
	slow := []string{"/.env", "/.git/config", "/swagger/index.html", "/?id=1%27%20or%201=1--"}
	if v := run(t, 10*time.Minute, "404", slow...); len(v) != 1 || len(v[0].Kinds) != 4 || v[0].Paths != 0 {
		t.Fatalf("mix: %+v", v)
	}
	if v := run(t, 25*time.Minute, "404", slow...); len(v) != 0 {
		t.Fatalf("mix over more than an hour: %+v", v)
	}
	// Payloads count whatever the answer is, and encoded twice.
	if v := run(t, time.Second, "200", "/?f=..%252f..%252fetc/passwd", "/?q=%3Cscript%3Ealert(1)", "/?q=1+UNION+SELECT+2", "/?q=$%7Bjndi:ldap://x%7D"); len(v) != 1 {
		t.Fatalf("payloads: %+v", v)
	}
	sweep := append([]string{"/.env", "/wp-login.php"}, many(60, "/x%d")...)
	if v := run(t, 500*time.Millisecond, "404", sweep...); len(v) != 1 || v[0].Paths < SweepPaths {
		t.Fatalf("sweep: %+v", v)
	}
}

func TestNoAttacks(t *testing.T) {
	for what, c := range map[string]struct {
		status string
		paths  []string
	}{
		"a broken site":             {"404", many(500, "/img/%d.png")},
		"a page that polls":         {"404", strings.Fields(strings.Repeat("/api/state /.env ", 200))},
		"a link checker":            {"404", append(many(200, "/old/%d"), "/wp-login.php")},
		"WordPress without images":  {"404", append(many(200, "/wp-content/uploads/%d.jpg"), "/graphql")},
		"these pages exist":         {"200", []string{"/wp-login.php", "/graphql", "/swagger/", "/phpmyadmin/", "/actuator/health", "/backup.sql"}},
		"Outlook":                   {"404", []string{"/autodiscover/autodiscover.xml", "/.well-known/autoconfig/mail/config-v1.1.xml", "/favicon.ico"}},
		"a login that comes back":   {"302", []string{"/login?next=http://localhost:3000/", "/oauth?redirect_uri=http://127.0.0.1/cb"}},
		"words that look like code": {"200", []string{"/search?q=union+of+workers", "/search?q=select+a+plan", "/search?q=it's+1", "/search?q=script+for+a+play"}},
		"three kinds aren't enough": {"404", []string{"/.env", "/.git/HEAD", "/wp-login.php"}},
	} {
		if v := run(t, 100*time.Millisecond, c.status, c.paths...); len(v) != 0 {
			t.Errorf("%s: %s", what, v[0].Why())
		}
	}
}

func TestAddressesAreJudgedAlone(t *testing.T) {
	d := NewDetector()
	for i, p := range []string{"/.env", "/.git/config", "/swagger/", "/phpmyadmin/"} {
		r, _ := Parse(line(fmt.Sprintf("192.0.2.%d", i+1), t0, p, "404", "x"))
		if _, ok := d.Add(r); ok {
			t.Fatal("four visitors made one attacker")
		}
	}
	for i := range maxIPs + 10 {
		d.Add(Request{IP: fmt.Sprint(i), Time: t0, Path: "/x", Status: "404"})
	}
	if len(d.ips) > maxIPs {
		t.Fatalf("%d addresses remembered", len(d.ips))
	}
}

func TestReplayAndWatch(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "var/log/nginx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name string, ls ...string) {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		_, _ = f.WriteString(strings.Join(ls, "\n") + "\n")
	}
	// The attack is spread over two sites, one part is in a rotated log.
	put("a.ch.access.log.1", line("192.0.2.7", t0, "/.env", "404", "x"), line("192.0.2.7", t0, "/", "200", "x"))
	put("a.ch.access.log", line("192.0.2.7", t0.Add(time.Minute), "/.git/config", "404", "x"), line("192.0.2.8", t0, "/", "200", "x"))
	put("b.ch.access.log", line("192.0.2.7", t0.Add(2*time.Minute), "/swagger/", "404", "x"), line("192.0.2.7", t0.Add(3*time.Minute), "/phpmyadmin/", "404", "x"))
	l := &logs.Logs{Root: root}
	found, n, err := Replay(l)
	if err != nil || n != 2 || len(found) != 1 || found[0].IP != "192.0.2.7" || found[0].Served != 1 || strings.Join(found[0].Sites, " ") != "a.ch b.ch" {
		t.Fatalf("%v %d %+v", err, n, found)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*poll)
	defer cancel()
	time.AfterFunc(poll/2, func() {
		put("b.ch.access.log", line("192.0.2.9", t0, "/.env", "404", "x"), line("192.0.2.9", t0, "/.git/config", "404", "x"),
			line("192.0.2.9", t0, "/swagger/", "404", "x"), line("192.0.2.9", t0, "/phpmyadmin/", "404", "x"))
	})
	var out bytes.Buffer
	if err := Watch(ctx, l, &out, "/nowhere"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, " attack from 192.0.2.9: 4 kinds of attack: API descriptions, admin tools, repositories, secrets") {
		t.Fatalf("watch wrote %q", s)
	}
}
