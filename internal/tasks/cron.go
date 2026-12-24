package tasks

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"tuimgmt/internal/sites"
)

const (
	crontabFile = "/etc/crontab"
	cronDir     = "/etc/cron.d"
	spoolDir    = "/var/spool/cron/crontabs"
)

// CronJob is a job of cron, which tuimgmt didn't make: shown next to the
// tasks, so nobody adds it a second time, and moved to a task with Adopt.
type CronJob struct {
	File    string // /etc/cron.d/shop, or the user's crontab
	Line    int    // from 1
	User    string
	Spec    string // the five fields, or @daily
	Command string // as in the file: may hold control characters
	Env     []string

	raw string
}

// Where is file:line.
func (j CronJob) Where() string { return fmt.Sprintf("%s:%d", j.File, j.Line) }

var (
	reCronFile = regexp.MustCompile(`^[A-Za-z0-9_-]+$`) // cron skips the others
	reCronEnv  = regexp.MustCompile(`^\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?\s*=\s*(.*?)\s*$`)
	reHtdocs   = regexp.MustCompile(`/htdocs/([^/\s;&|"'<>)]+)`)
)

// parseCron reads a crontab; user is empty for the files in /etc, whose
// lines name the user.
func parseCron(file, user, text string) []CronJob {
	var out []CronJob
	var env []string
	for i, raw := range strings.Split(text, "\n") {
		l := strings.TrimLeft(raw, " \t")
		if l == "" || l[0] == '#' {
			continue
		}
		if m := reCronEnv.FindStringSubmatch(l); m != nil {
			env = append(env, m[1]+"="+strings.Trim(m[2], `"'`))
			continue
		}
		next := func() string {
			n := strings.IndexAny(l, " \t")
			if n < 0 {
				n = len(l)
			}
			w := l[:n]
			l = strings.TrimLeft(l[n:], " \t")
			return w
		}
		fields := 5
		if l[0] == '@' {
			fields = 1
		}
		var spec []string
		for range fields {
			spec = append(spec, next())
		}
		u := user
		if u == "" {
			u = next()
		}
		if l == "" {
			continue
		}
		out = append(out, CronJob{File: file, Line: i + 1, User: u, Spec: strings.Join(spec, " "), Command: l, Env: slices.Clone(env), raw: raw})
	}
	return out
}

// of tells whether the job belongs to the site: it runs as its user and
// doesn't name the folder of another site only, or it names the site's folder.
func (j CronJob) of(s sites.Site) bool {
	ms := reHtdocs.FindAllStringSubmatch(j.Command, -1)
	if j.User != s.User {
		return regexp.MustCompile(regexp.QuoteMeta(s.Dir()) + `($|[/\s;&|"'<>)])`).MatchString(j.Command)
	}
	return len(ms) == 0 || slices.ContainsFunc(ms, func(m []string) bool { return m[1] == s.Domain })
}

// CronJobs are the cron jobs of a site: in /etc/crontab, /etc/cron.d and the
// crontab of its user.
func (m *Manager) CronJobs(s sites.Site) []CronJob {
	if !s.HasFiles() {
		return nil
	}
	var all []CronJob
	read := func(file, user string) {
		if !m.F.Exists(file) {
			return
		}
		if b, err := m.F.ReadFile(file); err == nil {
			all = append(all, parseCron(file, user, string(b))...)
		}
	}
	read(crontabFile, "")
	if m.F.Exists(cronDir) {
		names, _ := m.F.ReadDir(cronDir)
		for _, n := range names {
			if reCronFile.MatchString(n) {
				read(path.Join(cronDir, n), "")
			}
		}
	}
	if s.User != "" {
		read(path.Join(spoolDir, s.User), s.User)
	}
	return slices.DeleteFunc(all, func(j CronJob) bool { return !j.of(s) })
}

const laravelRun = "artisan schedule:run"

// Task is what the job would be as a task of the site, or why it can't be
// translated. The schedule and command are meant to be looked at first.
func (j CronJob) Task(s sites.Site) (Task, error) {
	if j.User != s.User {
		return Task{}, fmt.Errorf("it runs as %s, a task would run as %s", j.User, s.User)
	}
	for _, e := range j.Env {
		k, v, _ := strings.Cut(e, "=")
		switch {
		case k == "MAILTO", k == "MAILFROM", k == "SHELL" && v == "/bin/sh", k == "PATH" && standardPath(v):
		default:
			return Task{}, fmt.Errorf("the file sets %s for it, which a task wouldn't get", k)
		}
	}
	when, err := calendar(j.Spec)
	if err != nil {
		return Task{}, err
	}
	if strings.ContainsFunc(j.Command, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
		return Task{}, errors.New("its command has control characters")
	}
	// In cron, % is a line break and \% a percent sign.
	c := strings.ReplaceAll(j.Command, `\%`, "\x00")
	if strings.Contains(c, "%") {
		return Task{}, errors.New("its command gets input after a %")
	}
	c = strings.TrimSpace(strings.ReplaceAll(c, "\x00", "%"))
	for _, q := range []string{">/dev/null 2>&1", "> /dev/null 2>&1"} { // the journal keeps the output
		c = strings.TrimSpace(strings.TrimSuffix(c, q))
	}
	// Cron starts in the home folder, a task in the site's.
	if rest, ok := strings.CutPrefix(c, "cd "+s.Dir()+" && "); ok {
		c = strings.TrimSpace(rest)
	} else if !strings.HasPrefix(c, "cd /") {
		c = "cd && " + c
	}
	name := "cron"
	if strings.Contains(c, laravelRun) {
		name = "scheduler"
	}
	return Task{Name: name, Schedule: when, Command: c}, nil
}

// standardPath: only folders that systemd's own PATH has as well.
func standardPath(v string) bool {
	for _, d := range strings.Split(v, ":") {
		if !slices.Contains([]string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}, d) {
			return false
		}
	}
	return true
}

// Adopt moves a cron job to the task t: its line becomes a comment, then the
// task is added; if that fails, the line comes back.
func (m *Manager) Adopt(ctx context.Context, s sites.Site, j CronJob, t Task) error {
	if j.User != s.User {
		return fmt.Errorf("it runs as %s, a task would run as %s", j.User, s.User)
	}
	if err := t.Validate(); err != nil {
		return err
	}
	t.Site = s.Domain
	if m.F.Exists(path.Join(m.Dir, t.Unit()+".service")) {
		return fmt.Errorf("%s already has a task %s: choose another name", s.Domain, t.Name)
	}
	b, err := m.F.ReadFile(j.File)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	if j.Line < 1 || j.Line > len(lines) || lines[j.Line-1] != j.raw {
		return fmt.Errorf("%s has changed meanwhile: look again", j.File)
	}
	lines[j.Line-1] = "# moved to the tuimgmt task " + t.Name + " of " + s.Domain + ": " + j.raw
	if err := m.writeCron(ctx, j, strings.Join(lines, "\n")); err != nil {
		return err
	}
	m.log("%s is a comment now", j.Where())
	if err := m.Add(ctx, s, t); err != nil {
		ctx := context.WithoutCancel(ctx)
		if m.F.Exists(path.Join(m.Dir, t.Unit()+".service")) {
			err = errors.Join(err, m.Remove(ctx, t))
		}
		return errors.Join(err, m.writeCron(ctx, j, string(b)))
	}
	return nil
}

// writeCron replaces a file in /etc, or a user's crontab with crontab(1),
// which knows its owner and mode.
func (m *Manager) writeCron(ctx context.Context, j CronJob, text string) error {
	if path.Dir(j.File) != spoolDir {
		_, err := m.F.WriteFile(j.File, []byte(text), 0o644)
		return err
	}
	m.log("$ crontab -u %s -", j.User)
	_, err := m.R.ExecStdin(ctx, text, "crontab", "-u", j.User, "-")
	return err
}

// laravelCron finds the cron job that already runs the site's Laravel scheduler.
func (m *Manager) laravelCron(s sites.Site) (CronJob, bool) {
	for _, j := range m.CronJobs(s) {
		if strings.Contains(j.Command, laravelRun) {
			return j, true
		}
	}
	return CronJob{}, false
}

var cronNames = map[string]string{
	"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@weekly": "0 0 * * 0",
	"@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
}

var (
	monthNames = []string{"", "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

// calendar translates a cron schedule to a systemd calendar expression.
func calendar(spec string) (string, error) {
	if strings.HasPrefix(spec, "@") {
		s, ok := cronNames[spec]
		if !ok {
			return "", fmt.Errorf("%s has no calendar expression", spec)
		}
		spec = s
	}
	f := strings.Fields(spec)
	if len(f) != 5 {
		return "", fmt.Errorf("schedule %q isn't five fields", spec)
	}
	// With both given, cron runs on either, systemd only when both match.
	if f[2][0] != '*' && f[4][0] != '*' {
		return "", errors.New("it runs on days of the month and on weekdays: make a task for each")
	}
	var part [4]string
	for i, r := range []struct {
		lo, hi int
		names  []string
	}{{0, 59, nil}, {0, 23, nil}, {1, 31, nil}, {1, 12, monthNames}} {
		rs, err := cronField(f[i], r.lo, r.hi, r.names)
		if err != nil {
			return "", err
		}
		part[i] = systemdField(rs, r.lo, r.hi)
	}
	rs, err := cronField(f[4], 0, 7, dayNames)
	if err != nil {
		return "", err
	}
	var on [7]bool
	for _, r := range rs {
		if f[4][0] == '*' {
			r.hi = 6
		}
		for d := r.lo; d <= r.hi; d += r.step {
			on[d%7] = true
		}
	}
	var days []string
	for d := 1; d <= 7; d++ {
		if on[d%7] {
			n := dayNames[d%7]
			days = append(days, strings.ToUpper(n[:1])+n[1:])
		}
	}
	minute, hour, dom, mon := part[0], part[1], part[2], part[3]
	date := ""
	if len(days) < 7 {
		date = strings.Join(days, ",") + " "
	}
	if date != "" || dom != "*" || mon != "*" || hour != "*" {
		date += "*-" + mon + "-" + dom + " "
	}
	switch out := date + hour + ":" + minute; out {
	case "*:*":
		return "minutely", nil
	case "*:00":
		return "hourly", nil
	case "*-*-* 00:00":
		return "daily", nil
	default:
		return out, nil
	}
}

type cronRange struct{ lo, hi, step int }

// cronField parses one field: *, 5, 1-5, */10, 8-18/2, mon-fri, and lists.
func cronField(s string, lo, hi int, names []string) ([]cronRange, error) {
	bad := fmt.Errorf("schedule: can't translate %q", s)
	num := func(v string) (int, bool) {
		if i := slices.Index(names, strings.ToLower(v)); i >= 0 && v != "" {
			return i, true
		}
		n, err := strconv.Atoi(v)
		return n, err == nil && n >= lo && n <= hi
	}
	var out []cronRange
	for _, p := range strings.Split(s, ",") {
		r := cronRange{lo, hi, 1}
		span, step, hasStep := strings.Cut(p, "/")
		if hasStep {
			n, err := strconv.Atoi(step)
			if err != nil || n < 1 {
				return nil, bad
			}
			r.step = n
		}
		if span != "*" {
			a, b, isRange := strings.Cut(span, "-")
			if !isRange {
				if hasStep { // crons differ on what 5/10 means
					return nil, bad
				}
				b = a
			}
			var ok1, ok2 bool
			r.lo, ok1 = num(a)
			r.hi, ok2 = num(b)
			if !ok1 || !ok2 || r.lo > r.hi {
				return nil, bad
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// systemdField writes the ranges as systemd does: *, 05, 01..05, 00/10.
func systemdField(rs []cronRange, lo, hi int) string {
	var out []string
	for _, r := range rs {
		switch {
		case r.lo == lo && r.hi == hi && r.step == 1:
			return "*"
		case r.lo == r.hi:
			out = append(out, fmt.Sprintf("%02d", r.lo))
		case r.hi == hi && r.step > 1:
			out = append(out, fmt.Sprintf("%02d/%d", r.lo, r.step))
		case r.step > 1:
			out = append(out, fmt.Sprintf("%02d..%02d/%d", r.lo, r.hi, r.step))
		default:
			out = append(out, fmt.Sprintf("%02d..%02d", r.lo, r.hi))
		}
	}
	return strings.Join(out, ",")
}
