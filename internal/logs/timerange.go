package logs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Range is a time range of log lines; a zero From or To is open.
type Range struct {
	From, To time.Time
	Text     string // as the user wrote it
}

// Empty: no range.
func (r Range) Empty() bool { return r.From.IsZero() && r.To.IsZero() }

// Contains tells whether t is in the range (To is exclusive).
func (r Range) Contains(t time.Time) bool {
	return (r.From.IsZero() || !t.Before(r.From)) && (r.To.IsZero() || t.Before(r.To))
}

// JournalArgs are journalctl's --since/--until for the range (local time).
func (r Range) JournalArgs() []string {
	var a []string
	if !r.From.IsZero() {
		a = append(a, "--since="+r.From.Local().Format("2006-01-02 15:04:05"))
	}
	if !r.To.IsZero() {
		a = append(a, "--until="+r.To.Local().Format("2006-01-02 15:04:05"))
	}
	return a
}

var reAgo = regexp.MustCompile(`^(\d{1,4})\s*(m|min|h|d|w)$`)

// ParseRange reads what the user typed:
//
//	1h, 30m, 2d, 1w           the last …
//	today, yesterday
//	2026-12-16 10:00          from then on
//	10:00..11:30              today, between
//	2026-12-15..2026-12-16 08:00
//
// Times are local. The empty string is no range.
func ParseRange(s string, now time.Time) (Range, error) {
	s = strings.TrimSpace(s)
	r := Range{Text: s}
	if s == "" {
		return r, nil
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch strings.ToLower(s) {
	case "today":
		r.From = day
		return r, nil
	case "yesterday":
		r.From, r.To = day.AddDate(0, 0, -1), day
		return r, nil
	}
	if m := reAgo.FindStringSubmatch(strings.ToLower(s)); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := map[string]time.Duration{"m": time.Minute, "min": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour}[m[2]]
		r.From = now.Add(-time.Duration(n) * unit)
		return r, nil
	}
	from, to, isRange := strings.Cut(s, "..")
	var err error
	if from = strings.TrimSpace(from); from != "" {
		if r.From, err = parsePoint(from, day); err != nil {
			return Range{}, err
		}
	}
	if to = strings.TrimSpace(to); isRange && to != "" {
		end, err := parsePoint(to, day)
		if err != nil {
			return Range{}, err
		}
		if !strings.Contains(to, ":") {
			end = end.AddDate(0, 0, 1) // a whole day: up to its end
		}
		r.To = end
	}
	if !r.From.IsZero() && !r.To.IsZero() && !r.From.Before(r.To) {
		return Range{}, fmt.Errorf("the start must be before the end")
	}
	return r, nil
}

func parsePoint(s string, day time.Time) (time.Time, error) {
	loc := day.Location()
	for _, f := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			return t, nil
		}
	}
	for _, f := range []string{"15:04:05", "15:04"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			return time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), t.Second(), 0, loc), nil
		}
	}
	return time.Time{}, fmt.Errorf("can't read %q: use e.g. 1h, 2d, today, 10:00..11:30 or 2026-12-16 10:00", s)
}

var (
	reTSAccess = regexp.MustCompile(`\[(\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4})\]`)
	reTSISO    = regexp.MustCompile(`^\[?(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(?:[.,]\d+)?(Z|[+-]\d{2}:?\d{2})?`)
	reTSSlash  = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2})`)
	reTSSyslog = regexp.MustCompile(`^([A-Z][a-z]{2} [ \d]\d \d{2}:\d{2}:\d{2})`)
)

// LineTime finds the time of a log line: nginx access and error logs,
// ISO (journal short-iso, syslog, tuimgmt, MariaDB, fail2ban, certbot) and
// classic syslog. ok is false when the line has none.
func LineTime(line string, now time.Time) (time.Time, bool) {
	loc := now.Location()
	if m := reTSAccess.FindStringSubmatch(line); m != nil {
		if t, err := time.Parse("02/Jan/2006:15:04:05 -0700", m[1]); err == nil {
			return t, true
		}
	}
	if m := reTSISO.FindStringSubmatch(line); m != nil {
		v := strings.Replace(m[1], " ", "T", 1)
		switch z := m[2]; {
		case z == "":
			if t, err := time.ParseInLocation("2006-01-02T15:04:05", v, loc); err == nil {
				return t, true
			}
		default:
			if z != "Z" && !strings.Contains(z, ":") {
				z = z[:3] + ":" + z[3:]
			}
			if t, err := time.Parse(time.RFC3339, v+z); err == nil {
				return t, true
			}
		}
	}
	if m := reTSSlash.FindStringSubmatch(line); m != nil {
		if t, err := time.ParseInLocation("2006/01/02 15:04:05", m[1], loc); err == nil {
			return t, true
		}
	}
	if m := reTSSyslog.FindStringSubmatch(line); m != nil {
		if t, err := time.ParseInLocation("Jan _2 15:04:05", m[1], loc); err == nil {
			t = t.AddDate(now.Year(), 0, 0)
			if t.After(now.Add(24 * time.Hour)) { // December's lines read in January
				t = t.AddDate(-1, 0, 0)
			}
			return t, true
		}
	}
	return time.Time{}, false
}
