package sites

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"tuimgmt/internal/validate"
)

var reTargetPath = regexp.MustCompile(`^(/[A-Za-z0-9._~!*+,=:@%/-]*)?$`)

// NormTarget checks the target of a redirect site and gives its canonical
// form: http(s)://host[:port][/path], lower-case scheme and host, no
// query, fragment or user. Nothing in it is special to nginx.
func NormTarget(v string) (string, error) {
	v = strings.TrimSpace(v)
	bad := fmt.Errorf("%q isn't a redirect target like https://new.example.com or https://example.com/blog", v)
	u, err := url.Parse(v)
	if err != nil || v == "" {
		return "", bad
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" ||
		strings.ContainsAny(v, "?#\"'`;{}$\\ \t\r\n") {
		return "", bad
	}
	host := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(host); err != nil {
		if validate.Domain(host) != nil {
			return "", bad
		}
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", bad
		}
		host += ":" + p
	}
	path := u.EscapedPath()
	if !reTargetPath.MatchString(path) || strings.Contains(path, "..") {
		return "", bad
	}
	if path == "/" {
		path = ""
	}
	return scheme + "://" + host + path, nil
}

// RedirectURL is what the vhost answers with: the target, with the
// requested path appended unless DropPath.
func (s Site) RedirectURL() string {
	if s.DropPath {
		if !strings.Contains(strings.TrimPrefix(strings.TrimPrefix(s.Target, "https://"), "http://"), "/") {
			return s.Target + "/"
		}
		return s.Target
	}
	return strings.TrimSuffix(s.Target, "/") + "$request_uri"
}

// targetHost is the host of a normalized target (without port).
func targetHost(t string) string {
	u, err := url.Parse(t)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

var errLoop = errors.New("the redirect would point at the site itself")
