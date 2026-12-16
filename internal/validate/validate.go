// Package validate checks names typed by the user before they reach a
// command line, a config file or a path.
package validate

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	domainRe  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	userRe    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	programRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	urlPathRe = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
	envKeyRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// reservedUsers can't be used for sites.
var reservedUsers = map[string]bool{
	"root": true, "daemon": true, "bin": true, "sys": true, "sync": true, "games": true, "man": true,
	"lp": true, "mail": true, "news": true, "uucp": true, "proxy": true, "www-data": true, "backup": true,
	"list": true, "irc": true, "nobody": true, "mysql": true, "nginx": true, "sshd": true, "messagebus": true,
	"systemd-network": true, "systemd-resolve": true, "_apt": true, "supervisor": true, "admin": true,
	"sudo": true, "adm": true, "staff": true, "users": true,
}

// Domain checks a host name like example.com (lower case, no trailing dot).
func Domain(s string) error {
	if s == "" {
		return fmt.Errorf("domain is empty")
	}
	if len(s) > 253 || !domainRe.MatchString(s) {
		return fmt.Errorf("%q isn't a valid domain name", s)
	}
	return nil
}

// User checks a Linux user name for a site.
func User(s string) error {
	if !userRe.MatchString(s) {
		return fmt.Errorf("user name: lower case letters, digits, - and _, at most 32, starting with a letter")
	}
	if reservedUsers[s] {
		return fmt.Errorf("%q is a system name", s)
	}
	return nil
}

// Port checks a port an app may listen on.
func Port(p int) error {
	if p < 1024 || p > 65535 {
		return fmt.Errorf("port must be between 1024 and 65535")
	}
	return nil
}

// Program checks a Supervisor program name.
func Program(s string) error {
	if !programRe.MatchString(s) {
		return fmt.Errorf("name: letters, digits, - and _, at most 64")
	}
	return nil
}

// URLPath checks a path like /static/ or /health.
func URLPath(s string) error {
	if !urlPathRe.MatchString(s) || strings.Contains(s, "..") {
		return fmt.Errorf("%q isn't a valid URL path", s)
	}
	return nil
}

// EnvKey checks the name of an environment variable.
func EnvKey(s string) error {
	if !envKeyRe.MatchString(s) {
		return fmt.Errorf("%q isn't a valid variable name", s)
	}
	return nil
}

// OneLine refuses text with line breaks or NUL (it goes into config files).
func OneLine(s string) error {
	if strings.ContainsAny(s, "\n\r\x00") {
		return fmt.Errorf("must be on one line")
	}
	return nil
}

// UserFromDomain suggests a user name: example.com → example, my-shop.co.uk → my-shop.
func UserFromDomain(d string) string {
	d = strings.TrimPrefix(d, "www.")
	first, _, _ := strings.Cut(d, ".")
	var b strings.Builder
	for _, r := range first {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	u := b.String()
	if u == "" || u[0] < 'a' || u[0] > 'z' {
		u = "site" + u
	}
	if len(u) > 32 {
		u = u[:32]
	}
	if reservedUsers[u] {
		u += "-site"
	}
	return u
}
