package sys

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// Who is the person behind this session: the sudo user and the SSH client.
func Who() string {
	u := os.Getenv("SUDO_USER")
	if u == "" {
		u = os.Getenv("USER")
	}
	if ip := SSHClientIP(); ip != "" {
		u += "@" + ip
	}
	return u
}

// Audit appends one line to the audit log. Never pass secrets.
func Audit(path, action, result string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	clean := func(s string) string { return strings.ReplaceAll(s, "\n", " ") }
	who := strings.Join(strings.Fields(Who()), "") // one field, whatever the environment says
	if who == "" {
		who = "?"
	}
	// one write per record: lines of several tuimgmt at once don't mix
	_, err = f.WriteString(fmt.Sprintf("%s %s %s: %s\n", time.Now().Format(time.RFC3339), who, clean(action), clean(result)))
	if err == nil {
		audited.Add(1)
	}
	return err
}

// audited counts the records this process wrote.
var audited atomic.Int64

// Audited tells how many records this process has written to the audit log.
func Audited() int64 { return audited.Load() }

var (
	secretFlag = regexp.MustCompile(`(?i)pass|secret|token|key|webhook|url|credential|auth`)
	envPair    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=.`)
	urlArg     = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*://)(?:[^/@\s]*@)?([^/?#\s]*)`)
)

// MaskArgs turns a command line into text for the audit log: the values of
// flags that name a password, token, key or URL, of NAME=value pairs and
// everything of a URL but its host are replaced by ***. It is for commands
// that didn't write a record themselves, so it hides rather too much.
func MaskArgs(args []string) string {
	out := make([]string, 0, len(args))
	hide := false
	for _, a := range args {
		a = strings.Join(strings.Fields(a), " ")
		switch {
		case hide:
			hide = false
			a = "***"
		case strings.HasPrefix(a, "-") && len(a) > 1:
			name, _, hasValue := strings.Cut(a, "=")
			if secretFlag.MatchString(name) {
				if hasValue {
					a = name + "=***"
				} else {
					hide = true
				}
			} else if hasValue {
				a = name + "=" + MaskArgs([]string{a[len(name)+1:]})
			}
		case urlArg.MatchString(a):
			a = urlArg.ReplaceAllString(a, "$1$2") // without user, password, path and query
			if i := strings.Index(a, "://"); strings.ContainsAny(a[i+3:], "/?#") {
				a = urlArg.FindString(a)
			}
			a += "/***"
		case envPair.MatchString(a):
			a = envPair.FindStringSubmatch(a)[1] + "=***"
		}
		if r := []rune(a); len(r) > 120 {
			a = string(r[:120]) + "…"
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// AuditRecord is one line of the audit log.
type AuditRecord struct {
	Time time.Time `json:"time"`
	User string    `json:"user"`
	From string    `json:"from,omitempty"` // address of the SSH client
	// Entry is the action and its result ("site add a.ch: ok").
	Entry string `json:"entry"`
}

// ParseAuditLine reads a line Audit wrote.
func ParseAuditLine(line string) (AuditRecord, bool) {
	f := strings.SplitN(strings.TrimSpace(line), " ", 3)
	if len(f) < 3 {
		return AuditRecord{}, false
	}
	t, err := time.Parse(time.RFC3339, f[0])
	if err != nil {
		return AuditRecord{}, false
	}
	r := AuditRecord{Time: t, User: f[1], Entry: f[2]}
	if u, ip, ok := strings.Cut(f[1], "@"); ok {
		r.User, r.From = u, ip
	}
	return r, true
}
