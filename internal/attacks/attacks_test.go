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
		"downloads":                 {"200", many(60, "/files/tool-%d.zip")},
		"a site built wrongly":      {"404", strings.Fields(strings.Repeat("/@vite/client /js/main.dist.js ", 100))},
		"an old WordPress":          {"404", many(60, "/wp-content/uploads/2020/%d/")},
		"a dev server":              {"200", append(many(60, "/@fs/home/me/app/src/%d.ts"), "/@vite/client", "/@vite/env.mjs", "/@id/__vite-browser-external:fs", "/@id/__x00__x")},
		"ASP.NET sessions":          {"404", many(60, "/(X(1)S(abc%d))/default.aspx")},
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
	found, n, err := Replay(l, nil)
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
	if err := Watch(ctx, l, nil, &out, "/nowhere"); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, " attack from 192.0.2.9: 4 kinds of attack: API descriptions, admin tools, repositories, secrets") {
		t.Fatalf("watch wrote %q", s)
	}
}

func TestLogsElsewhere(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "home/shop/logs/nginx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for name, path := range map[string]string{"shop_access.log-20261130": "/.env", "shop_access.log": "/.git/config", "shop_error.log": "/swagger/"} {
		// RunCloud's format has two more fields
		l := strings.TrimSuffix(line("192.0.2.7", t0, path, "404", "x"), "\n") + ` "-" "https://shop.ch"` + "\n"
		if name == "shop_access.log" {
			l += line("192.0.2.7", t0, "/phpmyadmin/", "404", "x") + "\n" + line("192.0.2.7", t0, "/actuator/env", "404", "x") + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(l), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	found, n, err := Replay(&logs.Logs{Root: root}, []string{"/home/*/logs/nginx/*_access.log"})
	if err != nil || n != 1 || len(found) != 1 || strings.Join(found[0].Sites, " ") != "shop" || len(found[0].Kinds) != 4 {
		t.Fatalf("%+v %d %v", found, n, err)
	}
	if found, _, _ := Replay(&logs.Logs{Root: root}, nil); len(found) != 0 {
		t.Fatalf("found without the glob: %+v", found)
	}
}

func TestRefusedForms(t *testing.T) {
	forms := strings.Fields(strings.Repeat("/login ", 200))
	v := run(t, 500*time.Millisecond, "419", forms...)
	if len(v) != 1 || v[0].Why() != "40 refused forms in a minute" {
		t.Fatalf("flood: %+v", v)
	}
	// An expired tab that posts every two seconds, all day.
	if v := run(t, 2*time.Second, "419", forms...); len(v) != 0 {
		t.Fatalf("expired tab: %+v", v)
	}
}

func TestOneKindOften(t *testing.T) {
	if v := run(t, 20*time.Second, "404", many(25, "/wp-content/plugins/x%d/index.php")...); len(v) != 1 || v[0].Why() != "20 attack requests in 10 minutes: WordPress" {
		t.Fatalf("WordPress: %+v", v)
	}
	if v := run(t, time.Minute, "404", many(60, "/wp-content/plugins/x%d/index.php")...); len(v) != 0 {
		t.Fatalf("slowly: %+v", v)
	}
}

// An app that answers every path with its start page and a 200.
func TestSamePage(t *testing.T) {
	names := func(n int, format string) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf(format, string(rune('a'+i%26))+string(rune('a'+i/26))))
		}
		return out
	}
	send := func(size func(i int) int, paths ...string) string {
		d := NewDetector()
		for i, p := range paths {
			r, ok := Parse(strings.Replace(line("192.0.2.7", t0.Add(time.Duration(i)*time.Second), p, "200", "x"), " 153 ", fmt.Sprintf(" %d ", size(i)), 1))
			if !ok {
				t.Fatal("not parsed")
			}
			if v, ok := d.Add(r); ok {
				return v.Why()
			}
		}
		return ""
	}
	page := func(i int) int { return 28108 + i%4*20 }
	const why = "20 backups or WordPress folders in 10 minutes, all answered with the same page"
	for _, f := range []string{"/%s.zip", "/%s.sql", "/%s.sql.gz", "/%s.tar.gz", "/wp-includes/%s/", "/wp-content/plugins/%s/"} {
		if s := send(page, names(30, f)...); s != why {
			t.Errorf("%s: %q", f, s)
		}
	}
	// Sent packed and unpacked in turn.
	if s := send(func(i int) int { return []int{28108, 2590}[i%2] }, names(50, "/%s.sql")...); s != why {
		t.Errorf("packed: %q", s)
	}
	for what, s := range map[string]string{
		"few":            send(page, names(19, "/%s.zip")...),
		"real archives":  send(func(i int) int { return 5000 + i*400 }, names(60, "/%s.zip")...),
		"nightly dumps":  send(page, many(60, "/dumps/shop-2026-%d.sql.gz")...),
		"one, often":     send(page, strings.Fields(strings.Repeat("/setup.zip ", 60))...),
		"only asked for": send(func(int) int { return 0 }, names(60, "/%s.zip")...),
		"normal pages":   send(page, names(60, "/%s")...),
		"WordPress":      send(page, names(60, "/wp-admin/%s.php")...),
		"its files":      send(page, names(60, "/wp-content/uploads/%s.jpg")...),
	} {
		if s != "" {
			t.Errorf("%s: %s", what, s)
		}
	}
}

func TestNewPayloads(t *testing.T) {
	for p, want := range map[string]string{
		"/admin/@fs/proc/self/environ?raw??":                                                         "file access",
		"/@id/__vite-browser-external:%60);%7D%7D;import.meta.glob('./*')":                           "file access",
		"/(X(A))/oroE:%E2%80%9D,1)%E2%80%A8%23If%20P=0%E2%80%A8End%20Sub%E2%80%A8Shared%20Sub%20New": "code injection",
	} {
		if k := (Request{Path: p, Status: "200"}).Kinds(); len(k) != 1 || k[0] != want {
			t.Errorf("%s: %v", p, k)
		}
	}
	if v := run(t, time.Second, "404", many(25, "/(X(A))/%d:%%E2%%80%%9D,1)%%E2%%80%%A8%%23If%%20P=0")...); len(v) != 1 {
		t.Errorf("ASP.NET: %+v", v)
	}
}

func TestBackDoors(t *testing.T) {
	shells := many(40, "/x%d.php")
	if v := run(t, 500*time.Millisecond, "404", append([]string{"/wp-content/admin.php"}, shells...)...); len(v) != 1 || v[0].Why() != "30 missing PHP files in a minute, 1 kind of attack: WordPress" {
		t.Fatalf("%+v", v)
	}
	// A crawler on a site that was once made with PHP.
	if v := run(t, 500*time.Millisecond, "404", shells...); len(v) != 0 {
		t.Fatalf("crawler: %+v", v)
	}
}

func TestHeaders(t *testing.T) {
	send := func(agent, referer string) int {
		d, n := NewDetector(), 0
		for i := range 60 {
			q := strings.NewReplacer("#", fmt.Sprint(1000+i))
			r, ok := Parse(fmt.Sprintf(`192.0.2.7 - - [%s] "POST /login%d HTTP/1.1" 200 5 "%s" "%s"`, t0.Add(time.Duration(i)*time.Second).Format(timeFmt), i, q.Replace(referer), q.Replace(agent)))
			if !ok {
				t.Fatal("not parsed")
			}
			if _, ok := d.Add(r); ok {
				n++
			}
		}
		return n
	}
	const ref = "https://x.ch/login"
	for _, p := range []string{
		"') AND #=DBMS_UTILITY.SQLID_TO_SQLHASH((CHR(113)",
		"',(SELECT (CASE WHEN (#=#) THEN (SELECT # FROM PG_SLEEP(15)) ELSE 1/(SELECT 0) END))-- x",
		"';DECLARE @x# NVARCHAR(4000);SET @x=(SELECT 1)",
	} {
		if send("Mozilla/5.0"+p, ref) != 1 || send("Mozilla/5.0", ref+p) != 1 {
			t.Errorf("not found: %s", p)
		}
	}
	for _, a := range [][2]string{
		{"Mozilla/5.0 (Linux; U; Android 4.4.2; id; SM-#) AppleWebKit/534.30", ref},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/#", "https://x.ch/?q=the+case+when+#+and+#"},
		// one odd search, and the page's 60 files after it
		{"Mozilla/5.0", "https://x.ch/?q=%27%20or%201=1"},
	} {
		if send(a[0], a[1]) != 0 {
			t.Errorf("a visitor was taken for an attacker: %v", a)
		}
	}
}
