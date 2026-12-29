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

	quiet   = 10 * time.Minute // between two verdicts on an address
	maxIPs  = 50000            // addresses remembered at once
	timeFmt = "02/Jan/2006:15:04:05 -0700"
)

// Request is one line of an access log (combined format).
type Request struct {
	IP     string
	Time   time.Time
	Path   string // with the query, as sent
	Status string
	Agent  string
}

// The user name may hold spaces; nginx escapes quotes in the rest.
var reLine = regexp.MustCompile(`^(\S+) - .*? \[(\d\d/[A-Z][a-z]{2}/\d{4}:\d\d:\d\d:\d\d [+-]\d{4})\] "(?:[A-Z]+ )?((?:[^"\\ ]|\\.)*)(?:[^"\\]|\\.)*" (\d{3}) \S+ "(?:[^"\\]|\\.)*" "((?:[^"\\]|\\.)*)"`)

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
	return Request{IP: ip.String(), Time: t, Path: m[3], Status: m[4], Agent: m[5]}, true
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
	{"WordPress", regexp.MustCompile(`/wp-(?:login|config|cron|signup)\.php|/wp-admin(?:/|$)|/wp-(?:includes|content)/(?:.*\.php)?$|/xmlrpc\.php|/wlwmanifest\.xml`)},
	{"admin tools", regexp.MustCompile(`/(?:phpmyadmin|mysqladmin|myadmin|pma)(?:/|$)|/adminer[\w.-]*\.php|/manager/html|/solr/|/jenkins(?:/|$)|/server-status$`)},
	{"debug pages", regexp.MustCompile(`/actuator(?:/|$)|/_ignition/|/_profiler|/telescope(?:/|$)|/phpinfo(?:\.php|$)|/debug/(?:default|pprof|vars)|/elmah\.axd|/trace\.axd|/heapdump$`)},
	{"API descriptions", regexp.MustCompile(`/swagger|/openapi\.(?:json|ya?ml)$|/api-docs|/graphi?ql(?:/|$)`)},
	{"backups", regexp.MustCompile(`/[^/]*(?:backup|dump|database|db|www|site|htdocs|public_html)[^/]*\.(?:sql|zip|rar|7z|tar|t?gz|bak)(?:\.gz)?$|\.(?:php|env|config|conf|ini)\.(?:bak|old|save|swp|orig)$|\.php~$`)},
	{"device holes", regexp.MustCompile(`/cgi-bin/|eval-stdin\.php|/boaform/|/hnap1|/setup\.cgi|/goform/|/vendor/phpunit/|/owa/auth|/remote/login`)},
	{"probe markers", regexp.MustCompile(`zzz[-_]nonexistent|notexist-xyz|artex[-_](?:write_probe|control_marker|probe-)|artx_persist_ok`)},
}

// payloads give an attack away whatever the server answers.
var payloads = []kind{
	{"file access", regexp.MustCompile(`(?:\.\.[/\\]){2,}|/etc/(?:passwd|shadow)\b|win\.ini\b|php://(?:filter|input)|/proc/self/`)},
	{"SQL injection", regexp.MustCompile(`\bunion\s+(?:all\s+)?select\b|['"]\s*(?:or|and)\s+['"]?\d+['"]?\s*=\s*['"]?\d|\b(?:pg_)?sleep\(\d|\bbenchmark\(\d|\binformation_schema\b|\bwaitfor\s+delay\b|\bextractvalue\(`)},
	{"script injection", regexp.MustCompile(`<script\b|<svg[^>]*onload|<img[^>]*onerror|javascript:alert`)},
	{"code injection", regexp.MustCompile(`\$\{jndi:|\{\{\s*\d+\s*\*\s*\d+\s*\}\}|\$\{\s*\d+\s*\*\s*\d+\s*\}|[;|` + "`" + `&]\s*(?:id|whoami|uname -a|cat /\S+)\s*(?:$|[;|` + "`" + `&])|\$\((?:id|whoami|curl|wget)\b|/bin/(?:ba)?sh\b|invokefunction|allow_url_include`)},
	{"internal addresses", regexp.MustCompile(`=(?:https?|gopher|dict|file)://(?:169\.254\.169\.254|metadata\.google|/)`)},
}

// suspicious is what every payload has some of: most requests have none, and
// need no closer look.
var suspicious = regexp.MustCompile(`[<{(;|` + "`" + `&'"]|\.\.|/etc/|/proc/|win\.ini|://|/bin/|\b(?:union|information_schema|waitfor|invokefunction|allow_url_include)\b`)

var scanner = regexp.MustCompile(`sqlmap|nuclei|ffuf|fuzz faster|dalfox|nikto|gobuster|feroxbuster|dirbuster|wpscan|masscan|wfuzz|hexstrike|\$\{jndi:`)

// Kinds are the kinds of attack a request belongs to.
func (r Request) Kinds() []string {
	var out []string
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
	if scanner.MatchString(strings.ToLower(r.Agent)) {
		out = append(out, "scanners")
	}
	return out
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
}

type addr struct {
	last  time.Time
	quiet time.Time // no verdict before
	kinds map[string]time.Time
	fails []fail
}

// Verdict is an address that attacks, and why.
type Verdict struct {
	IP    string
	Time  time.Time
	Paths int // different failed paths, when it was a sweep
	Kinds []string
}

// Why is for people; it holds nothing the attacker wrote.
func (v Verdict) Why() string {
	s := fmt.Sprintf("%d kinds of attack: %s", len(v.Kinds), strings.Join(v.Kinds, ", "))
	if v.Paths > 0 {
		s = fmt.Sprintf("%d missing paths in a minute, ", v.Paths) + s
	}
	return s
}

// Detector remembers what each address did lately.
type Detector struct{ ips map[string]*addr }

func NewDetector() *Detector { return &Detector{ips: map[string]*addr{}} }

// Add takes the next request; ok tells that it gave the address away.
func (d *Detector) Add(r Request) (v Verdict, ok bool) {
	kinds, failed := r.Kinds(), refused(r.Status)
	if len(kinds) == 0 && !failed {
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
		h := fnv.New64a()
		_, _ = h.Write([]byte(path))
		a.fails = slices.DeleteFunc(a.fails, func(f fail) bool { return r.Time.Sub(f.at) > SweepWindow || f.path == h.Sum64() })
		a.fails = append(a.fails, fail{r.Time, h.Sum64()})
		if len(a.fails) > 4*SweepPaths {
			a.fails = a.fails[1:]
		}
	}
	for k, t := range a.kinds {
		if r.Time.Sub(t) > MixWindow {
			delete(a.kinds, k)
		}
	}
	sweep := failed && len(a.fails) >= SweepPaths && len(a.kinds) >= SweepKinds
	if !sweep && len(a.kinds) < MixKinds || r.Time.Before(a.quiet) {
		return v, false
	}
	v = Verdict{IP: r.IP, Time: r.Time}
	for k := range a.kinds {
		v.Kinds = append(v.Kinds, k)
	}
	slices.Sort(v.Kinds)
	if sweep {
		v.Paths = len(a.fails)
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
