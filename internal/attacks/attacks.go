// Package attacks finds addresses that attack the sites, from what they
// request (nginx's access logs), whatever they call themselves.
//
// A ban must be right, so no single sign is enough: missing pages alone may
// be a broken site, one probed path an old bookmark. What people, crawlers
// and link checkers don't do is look for several unrelated kinds of holes.
package attacks

import (
	"fmt"
	"hash/fnv"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MixKinds kinds of attack within MixWindow are an attack.
	MixKinds  = 4
	MixWindow = time.Hour
	// So are SweepPaths different paths that fail within SweepWindow, with
	// at least SweepKinds kinds of attack among the requests.
	SweepPaths  = 50
	SweepWindow = time.Minute
	SweepKinds  = 2
	// SignCount different requests within SignWindow that look for holes,
	// even of one kind: WordPress scanners, SQL injection tools.
	SignCount  = 20
	SignWindow = 10 * time.Minute
	// ScriptCount different PHP files that aren't there, within SweepWindow
	// and with a kind of attack among the requests: a search for back doors
	// others left (/a.php, /class.php …).
	ScriptCount = 30
	// FormCount forms within FormWindow that the site refused for their
	// token (Laravel's 419): password guessing, injection tools. A tab left
	// open that posts every few seconds stays below.
	FormCount  = 40
	FormWindow = time.Minute
	// FakeCount different backups or WordPress folders within SignWindow that
	// all got the same page: apps that answer every path with their start page
	// and a 200 hide what isn't there, but nobody has 20 backups of one size.
	FakeCount = 20

	quiet   = 10 * time.Minute // between two verdicts on an address
	maxIPs  = 50000            // addresses remembered at once
	timeFmt = "02/Jan/2006:15:04:05 -0700"
)

// Request is one line of an access log (combined format).
type Request struct {
	IP      string
	Time    time.Time
	Path    string // with the query, as sent
	Status  string
	Size    int // of the answer's body
	Agent   string
	Referer string
}

// The user name may hold spaces; nginx escapes quotes in the rest.
var reLine = regexp.MustCompile(`^(\S+) - .*? \[(\d\d/[A-Z][a-z]{2}/\d{4}:\d\d:\d\d:\d\d [+-]\d{4})\] "(?:[A-Z]+ )?((?:[^"\\ ]|\\.)*)(?:[^"\\]|\\.)*" (\d{3}) (\S+) "((?:[^"\\]|\\.)*)" "((?:[^"\\]|\\.)*)"`)

// Parse reads a line; ok is false for other formats and for this server's
// own requests.
func Parse(line string) (r Request, ok bool) {
	m := reLine.FindStringSubmatch(line)
	if m == nil {
		return r, false
	}
	ip := net.ParseIP(m[1])
	t, err := time.Parse(timeFmt, m[2])
	if err != nil || ip == nil || ip.IsLoopback() {
		return r, false
	}
	size, _ := strconv.Atoi(m[5]) // "-" is 0
	return Request{IP: ip.String(), Time: t, Path: m[3], Status: m[4], Size: size, Referer: m[6], Agent: m[7]}, true
}

type kind struct {
	name string
	re   *regexp.Regexp
}

// missing are paths that say something only when they aren't there: a site
// may well have a /graphql or a WordPress login. Left out is what programs of
// normal visitors ask for as well: Outlook's /autodiscover, or the images of a
// WordPress site that lost them.
var missing = []kind{
	{"secrets", regexp.MustCompile(`/\.env\b|/\.aws/|/\.ssh/|/id_(?:rsa|ed25519)\b|/\.ht(?:passwd|access)\b|/\.npmrc\b|/\.docker/|/credentials(?:\.json)?$|/secrets\.(?:json|ya?ml)$|/appsettings\.json$`)},
	{"repositories", regexp.MustCompile(`/\.(?:git|svn|hg|bzr)(?:/|$)`)},
	{"assistant files", regexp.MustCompile(`/\.(?:claude|cursor|vscode|mcp)(?:/|\.json$)|/\.mcp\.json$`)},
	{"WordPress", regexp.MustCompile(`/wp-(?:login|config|cron|signup)\.php|/wp-admin(?:/|$)|/wp-(?:includes|content)/(?:.*\.php)?$|/wp-(?:includes|content/(?:plugins|themes))/(?:[\w-]+/)*$|/xmlrpc\.php|/wlwmanifest\.xml`)},
	{"admin tools", regexp.MustCompile(`/(?:phpmyadmin|mysqladmin|myadmin|pma)(?:/|$)|/adminer[\w.-]*\.php|/manager/html|/solr/|/jenkins(?:/|$)|/server-status$`)},
	{"debug pages", regexp.MustCompile(`/actuator(?:/|$)|/_ignition/|/_profiler|/telescope(?:/|$)|/phpinfo(?:\.php|$)|/debug/(?:default|pprof|vars)|/elmah\.axd|/trace\.axd|/heapdump$`)},
	{"API descriptions", regexp.MustCompile(`/swagger|/openapi\.(?:json|ya?ml)$|/api-docs|/graphi?ql(?:/|$)`)},
	{"backups", regexp.MustCompile(`/[^/]*(?:backup|dump|database|db|www|site|htdocs|public_html)[^/]*\.(?:sql|zip|rar|7z|tar|t?gz|bak)(?:\.gz)?$|\.(?:php|env|config|conf|ini)\.(?:bak|old|save|swp|orig)$|\.php~$`)},
	{"device holes", regexp.MustCompile(`/cgi-bin/|eval-stdin\.php|/boaform/|/hnap1|/setup\.cgi|/goform/|/vendor/phpunit/|/owa/auth|/remote/login`)},
	{"dev servers", regexp.MustCompile(`/@fs/|/@vite/env|/@id/`)},
	{"probe markers", regexp.MustCompile(`zzz[-_]nonexistent|notexist-xyz|artex[-_](?:write_probe|control_marker|probe-)|artx_persist_ok`)},
}

// faked are paths that count although they were answered, see FakeCount.
var faked = regexp.MustCompile(`/[^/]+\.(?:sql|bak|zip|rar|7z|tar|t?gz)(?:\.\w+)?$|/wp-(?:includes|content/(?:plugins|themes))/(?:[\w-]+/)*$`)

// Nightly dumps differ in their numbers only.
var digits = regexp.MustCompile(`\d+`)

// payloads give an attack away whatever the server answers.
var payloads = []kind{
	{"file access", regexp.MustCompile(`(?:\.\.[/\\]){2,}|/etc/(?:passwd|shadow)\b|win\.ini\b|php://(?:filter|input)|/proc/self/|/@fs/(?:proc|etc)/|__vite-browser-external:\W`)},
	{"SQL injection", regexp.MustCompile(`\bunion\s+(?:all\s+)?select\b|['"]\s*(?:or|and)\s+['"]?\d+['"]?\s*=\s*['"]?\d|\b(?:pg_)?sleep\(\d|\bbenchmark\(\d|\binformation_schema\b|\bwaitfor\s+delay\b|\bextractvalue\(|\bcase\s+when\s*\(?\s*\d+\s*=\s*\d|\bdbms_\w+\.\w|\band\s+\d+\s*=\s*(?:\d|\(select\b|dbms_)|;\s*declare\s+@\w`)},
	{"script injection", regexp.MustCompile(`<script\b|<svg[^>]*onload|<img[^>]*onerror|javascript:alert`)},
	{"code injection", regexp.MustCompile(`\$\{jndi:|\{\{\s*\d+\s*\*\s*\d+\s*\}\}|\$\{\s*\d+\s*\*\s*\d+\s*\}|[;|` + "`" + `&]\s*(?:id|whoami|uname -a|cat /\S+)\s*(?:$|[;|` + "`" + `&])|\$\((?:id|whoami|curl|wget)\b|/bin/(?:ba)?sh\b|invokefunction|allow_url_include|\x{2028}\s*(?:#if|end sub|shared sub)\b`)},
	{"internal addresses", regexp.MustCompile(`=(?:https?|gopher|dict|file)://(?:169\.254\.169\.254|metadata\.google|/)`)},
}

// inHeaders are the payloads looked for in the user agent and the referer too.
// Not code injection: old Android browsers send "; id;", Indonesian.
var inHeaders = []string{"file access", "SQL injection", "script injection"}

// suspicious is what every payload has some of: most requests have none, and
// need no closer look.
var suspicious = regexp.MustCompile(`[<{(;|` + "`" + `&'"]|\.\.|/etc/|/proc/|win\.ini|://|/bin/|\b(?:union|information_schema|waitfor|invokefunction|allow_url_include)\b`)

var scanner = regexp.MustCompile(`sqlmap|nuclei|ffuf|fuzz faster|dalfox|nikto|gobuster|feroxbuster|dirbuster|wpscan|masscan|wfuzz|hexstrike|\$\{jndi:`)

// Kinds are the kinds of attack a request belongs to.
func (r Request) Kinds() []string {
	kinds, _ := r.judge()
	return kinds
}

// judge also returns what gave the request away: its path or a header.
func (r Request) judge() (out []string, sign string) {
	p := decode(r.Path)
	path, _, _ := strings.Cut(p, "?")
	if refused(r.Status) {
		for _, k := range missing {
			if k.re.MatchString(path) {
				out = append(out, k.name)
			}
		}
	}
	if suspicious.MatchString(p) {
		for _, k := range payloads {
			if k.re.MatchString(p) {
				out = append(out, k.name)
			}
		}
	}
	if len(out) > 0 {
		sign = path
		if suspicious.MatchString(p) {
			sign = p
		}
	}
	for _, h := range []string{r.Agent, r.Referer} {
		h = decode(h)
		if !suspicious.MatchString(h) {
			continue
		}
		for _, k := range payloads {
			if slices.Contains(inHeaders, k.name) && k.re.MatchString(h) {
				if !slices.Contains(out, k.name) {
					out = append(out, k.name)
				}
				sign = h
			}
		}
	}
	if scanner.MatchString(strings.ToLower(r.Agent)) {
		out = append(out, "scanners")
	}
	return out, sign
}

// refusedForm: Laravel's answer to a form without a valid token.
func (r Request) refusedForm() bool { return r.Status == "419" }

// fake returns what was looked for when the answer may be an app's page for
// everything ("" when it isn't). Without a size there is nothing to compare.
func (r Request) fake() string {
	if r.Status != "200" || r.Size == 0 {
		return ""
	}
	path, _, _ := strings.Cut(decode(r.Path), "?")
	if !faked.MatchString(path) {
		return ""
	}
	return digits.ReplaceAllString(path, "0")
}

// counts tells whether the request says anything about its address.
func (r Request) counts() bool {
	return refused(r.Status) || r.refusedForm() || r.fake() != "" || len(r.Kinds()) > 0
}

// refused: not there, or nginx didn't want to answer.
func refused(status string) bool {
	switch status {
	case "403", "404", "410", "444":
		return true
	}
	return false
}

// decode undoes up to two levels of URL encoding.
func decode(s string) string {
	for range 2 {
		d, err := url.PathUnescape(strings.ReplaceAll(s, "+", " "))
		if err != nil || d == s {
			break
		}
		s = d
	}
	return strings.ToLower(s)
}

type fail struct {
	at   time.Time
	path uint64
	size int // of the answer, for fakes
}

type addr struct {
	last    time.Time
	quiet   time.Time // no verdict before
	kinds   map[string]time.Time
	fails   []fail // failed paths
	signs   []fail // what gave requests away
	scripts []fail // failed PHP files
	forms   []time.Time
	fakes   []fail // answered, but maybe with the page for everything
}

// remember adds s to what was seen within the window, once, and at most n.
func remember(l []fail, at time.Time, s string, window time.Duration, n int) []fail {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	l = slices.DeleteFunc(l, func(f fail) bool { return at.Sub(f.at) > window || f.path == h.Sum64() })
	l = append(l, fail{at: at, path: h.Sum64()})
	if len(l) > n {
		l = l[1:]
	}
	return l
}

// alike counts the answers as large as the last one, give or take 2 %: the
// page holds a token or two, and packs a little better or worse.
func alike(l []fail) (n int) {
	last := l[len(l)-1].size
	for _, f := range l {
		if d := f.size - last; 50*max(d, -d) <= last {
			n++
		}
	}
	return n
}

// Verdict is an address that attacks, and why.
type Verdict struct {
	IP      string
	Time    time.Time
	Paths   int // different failed paths, when it was a sweep
	Signs   int // different attack requests, when it was their number
	Scripts int // different missing PHP files, when it was their number
	Forms   int // refused forms, when it was their number
	Fakes   int // backups and folders that got the same page, when it was their number
	Kinds   []string
}

// Why is for people; it holds nothing the attacker wrote.
func (v Verdict) Why() string {
	s := fmt.Sprintf("%d %s of attack: %s", len(v.Kinds), map[bool]string{true: "kind", false: "kinds"}[len(v.Kinds) == 1], strings.Join(v.Kinds, ", "))
	switch {
	case v.Fakes > 0:
		return fmt.Sprintf("%d backups or WordPress folders in 10 minutes, all answered with the same page", v.Fakes)
	case v.Forms > 0:
		return fmt.Sprintf("%d refused forms in a minute", v.Forms)
	case v.Scripts > 0:
		return fmt.Sprintf("%d missing PHP files in a minute, %s", v.Scripts, s)
	case v.Signs > 0:
		return fmt.Sprintf("%d attack requests in 10 minutes: %s", v.Signs, strings.Join(v.Kinds, ", "))
	case v.Paths > 0:
		s = fmt.Sprintf("%d missing paths in a minute, ", v.Paths) + s
	}
	return s
}

// Detector remembers what each address did lately.
type Detector struct{ ips map[string]*addr }

func NewDetector() *Detector { return &Detector{ips: map[string]*addr{}} }

// Add takes the next request; ok tells that it gave the address away.
func (d *Detector) Add(r Request) (v Verdict, ok bool) {
	kinds, sign := r.judge()
	failed, form, fake := refused(r.Status), r.refusedForm(), r.fake()
	if len(kinds) == 0 && !failed && !form && fake == "" {
		return v, false
	}
	a := d.ips[r.IP]
	if a == nil {
		if len(d.ips) >= maxIPs {
			d.forget(r.Time)
		}
		a = &addr{kinds: map[string]time.Time{}}
		d.ips[r.IP] = a
	}
	a.last = r.Time
	for _, k := range kinds {
		a.kinds[k] = r.Time
	}
	if failed {
		path, _, _ := strings.Cut(r.Path, "?")
		a.fails = remember(a.fails, r.Time, path, SweepWindow, 4*SweepPaths)
		if strings.HasSuffix(strings.ToLower(path), ".php") {
			a.scripts = remember(a.scripts, r.Time, path, SweepWindow, ScriptCount)
		}
	}
	if sign != "" {
		a.signs = remember(a.signs, r.Time, sign, SignWindow, SignCount)
	}
	if form {
		a.forms = slices.DeleteFunc(a.forms, func(t time.Time) bool { return r.Time.Sub(t) > FormWindow })
		a.forms = append(a.forms, r.Time)
	}
	if fake != "" {
		// Room for a page that is sent packed and unpacked in turn.
		a.fakes = remember(a.fakes, r.Time, fake, SignWindow, 4*FakeCount)
		a.fakes[len(a.fakes)-1].size = r.Size
	}
	for k, t := range a.kinds {
		if r.Time.Sub(t) > MixWindow {
			delete(a.kinds, k)
		}
	}
	sweep := failed && len(a.fails) >= SweepPaths && len(a.kinds) >= SweepKinds
	scripts := failed && len(a.scripts) >= ScriptCount && len(a.kinds) > 0
	mix := len(a.kinds) >= MixKinds
	signs := sign != "" && len(a.signs) >= SignCount
	forms := form && len(a.forms) >= FormCount
	fakes := fake != "" && len(a.fakes) >= FakeCount && alike(a.fakes) >= FakeCount
	if !sweep && !mix && !signs && !scripts && !forms && !fakes {
		return v, false
	}
	if r.Time.Before(a.quiet) {
		// Not judged, so don't let it grow either.
		a.forms = nil
		return v, false
	}
	v = Verdict{IP: r.IP, Time: r.Time}
	for k := range a.kinds {
		v.Kinds = append(v.Kinds, k)
	}
	slices.Sort(v.Kinds)
	switch {
	case sweep:
		v.Paths = len(a.fails)
	case mix:
	case scripts:
		v.Scripts = len(a.scripts)
	case signs:
		v.Signs = len(a.signs)
	case forms:
		v.Forms = len(a.forms)
	case fakes:
		v.Fakes = alike(a.fakes)
	}
	*a = addr{last: r.Time, quiet: r.Time.Add(quiet), kinds: map[string]time.Time{}}
	return v, true
}

// forget makes room: what was quiet for an hour, else half of the addresses.
func (d *Detector) forget(now time.Time) {
	for ip, a := range d.ips {
		if now.Sub(a.last) > MixWindow {
			delete(d.ips, ip)
		}
	}
	if len(d.ips) < maxIPs {
		return
	}
	n := 0
	for ip := range d.ips {
		if n++; n%2 == 0 {
			delete(d.ips, ip)
		}
	}
}
