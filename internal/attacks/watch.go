package attacks

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"tuimgmt/internal/logs"
)

// Command is the hidden subcommand the service runs.
const Command = "attack-watch"

const (
	poll     = 2 * time.Second
	discover = time.Minute // new sites, a new tuimgmt
)

// Line is a verdict as fail2ban reads it (see its filter tuimgmt-attacks).
func (v Verdict) Line(now time.Time) string {
	return fmt.Sprintf("%s attack from %s: %s\n", now.Format("2006-01-02 15:04:05 -0700"), v.IP, v.Why())
}

// accessLogs are the access logs of tuimgmt's sites or, on a server without
// them, the files that match globs (RunCloud: /home/*/logs/nginx/*_access.log).
func accessLogs(l *logs.Logs, globs []string) []string {
	var out []string
	if len(globs) > 0 {
		for _, g := range globs {
			out = append(out, glob(l, g)...)
		}
		return out
	}
	for _, s := range l.Discover("") {
		if s.Access {
			out = append(out, s.Path)
		}
	}
	return out
}

func glob(l *logs.Logs, pattern string) []string {
	m, _ := filepath.Glob(filepath.Join(l.Root, pattern))
	for i, p := range m {
		m[i] = "/" + strings.TrimPrefix(strings.TrimPrefix(p, l.Root), "/")
	}
	return m
}

// Watch follows the access logs (see accessLogs for globs) and writes the verdicts to out. It starts at
// their ends, so an address someone unbanned isn't banned again for the past.
// It ends when exe was replaced: systemd then starts the new one.
func Watch(ctx context.Context, l *logs.Logs, globs []string, out io.Writer, exe string) error {
	d, pos := NewDetector(), map[string]logs.Pos{}
	for _, p := range accessLogs(l, globs) {
		if _, at, err := l.Tail(p, 0); err == nil {
			pos[p] = at
		}
	}
	was, _ := os.Stat(exe)
	files, next := accessLogs(l, globs), time.Now().Add(discover)
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			if now.After(next) {
				files, next = accessLogs(l, globs), now.Add(discover)
				if is, err := os.Stat(exe); err == nil && was != nil && !os.SameFile(was, is) {
					return nil
				}
			}
			for _, p := range files {
				lines, at, _, err := l.Since(p, pos[p])
				if err != nil {
					continue // rotated just now, or removed with its site
				}
				pos[p] = at
				for _, line := range lines {
					if r, ok := Parse(line); ok {
						if v, ok := d.Add(r); ok {
							if _, err := io.WriteString(out, v.Line(now)); err != nil {
								return err
							}
						}
					}
				}
			}
		}
	}
}

// Found is an address that Replay says would have been banned.
type Found struct {
	Verdict          // the first one
	Sites   []string // whose logs it is in
	Served  int      // its requests that were answered with a page or file
}

// Replay judges what the logs still hold, the rotated ones too.
func Replay(l *logs.Logs, globs []string) (found []Found, addresses int, err error) {
	var rs []Request
	served, sites := map[string]int{}, map[string][]string{}
	for _, p := range accessLogs(l, globs) {
		site := strings.TrimRight(strings.TrimSuffix(filepath.Base(p), "access.log"), "._")
		old := append(l.Rotated(p), glob(l, p+"-[0-9]*")...) // logrotate's dateext
		for _, f := range append(old, p) {
			if err := each(filepath.Join(l.Root, f), func(line string) {
				r, ok := Parse(line)
				if !ok {
					return
				}
				n := 0
				if r.Status == "200" || r.Status == "304" {
					n = 1
				}
				served[r.IP] += n
				if refused(r.Status) || len(r.Kinds()) > 0 {
					rs = append(rs, r)
					if !slices.Contains(sites[r.IP], site) {
						sites[r.IP] = append(sites[r.IP], site)
					}
				}
			}); err != nil {
				return nil, 0, err
			}
		}
	}
	slices.SortStableFunc(rs, func(a, b Request) int { return a.Time.Compare(b.Time) })
	d, seen := NewDetector(), map[string]bool{}
	for _, r := range rs {
		if v, ok := d.Add(r); ok && !seen[v.IP] {
			seen[v.IP] = true
			found = append(found, Found{Verdict: v, Sites: sites[v.IP], Served: served[v.IP]})
		}
	}
	return found, len(served), nil
}

func each(path string, fn func(string)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		fn(sc.Text())
	}
	return sc.Err()
}
