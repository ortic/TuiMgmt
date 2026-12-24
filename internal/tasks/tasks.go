// Package tasks runs scheduled commands of sites (cron jobs, the Laravel
// scheduler) as systemd timers: tuimgmt-task-<domain>--<name>.service and
// .timer. A task runs as the site user in the site's folder with its .env
// loaded: the unit starts `tuimgmt env-run` as that user (see Exec), so
// root never reads the user's files; a run doesn't start while the previous one still runs; its output goes
// to the journal. What tuimgmt needs to know is a JSON comment in the
// service file, like the sites' metadata in their nginx config.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

const (
	Dir    = "/etc/systemd/system"
	prefix = "tuimgmt-task-"
	marker = "# tuimgmt-task: "
)

// Task is one scheduled command of a site.
type Task struct {
	Site     string `json:"site"`
	User     string `json:"user"`
	Name     string `json:"name"`
	Schedule string `json:"schedule"` // systemd OnCalendar, e.g. minutely, hourly, *:0/5, Mon *-*-* 04:00
	Command  string `json:"command"`
	Dir      string `json:"dir"` // the site folder

	Enabled bool   `json:"-"`
	Last    string `json:"-"` // when it last ran, "" never
	Result  string `json:"-"` // success, exit-code, … of the last run
	Next    string `json:"-"`
	Running bool   `json:"-"`
}

// Unit is the name of the service and timer (without .service/.timer). The
// domain stays as it is: with dashes, my-shop.ch and my.shop.ch would share it.
func (t Task) Unit() string {
	return prefix + t.Site + "--" + t.Name
}

// Failed tells whether the last run failed.
func (t Task) Failed() bool { return t.Result != "" && t.Result != "success" }

var reName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Presets are common schedules shown in the form.
var Presets = []string{"minutely", "*:0/5", "hourly", "daily", "weekly"}

// Validate checks the name and the command (the schedule is checked by
// systemd-analyze in Add).
func (t Task) Validate() error {
	if !reName.MatchString(t.Name) || strings.Contains(t.Name, "--") {
		return errors.New("name: lower-case letters, digits and - (up to 32)")
	}
	if strings.TrimSpace(t.Command) == "" || strings.ContainsAny(t.Command, "\n\r\x00") {
		return errors.New("command: one line")
	}
	if t.Schedule == "" || strings.ContainsAny(t.Schedule, "\n\r\x00\"'\\;") {
		return errors.New("schedule: a systemd calendar expression, e.g. minutely, hourly, *:0/5, Mon *-*-* 04:00")
	}
	return nil
}

// Laravel is the Laravel scheduler of a PHP site.
func Laravel(s sites.Site) Task {
	return Task{Name: "scheduler", Schedule: "minutely", Command: "/usr/bin/php" + s.PHPVersion + " artisan schedule:run"}
}

// systemdEscape makes s one word inside "…" of an Exec line: no specifier
// (%) or variable ($) expansion, quotes and backslashes kept.
func systemdEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return r.Replace(s)
}

// killMode leaves alone what a run started in the background, as cron does:
// Laravel's runInBackground jobs outlive schedule:run, and systemd would
// kill them at its end.
const killMode = "KillMode=process"

func renderService(t Task, exe string) string {
	meta, _ := json.Marshal(t)
	return marker + string(meta) + `
# Managed by tuimgmt: change it with tuimgmt (Sites, t)
[Unit]
Description=tuimgmt task ` + t.Name + ` of ` + t.Site + `

[Service]
Type=oneshot
` + killMode + `
User=` + t.User + `
Group=` + t.User + `
TimeoutStartSec=infinity
Nice=5
ExecStart="` + exe + `" env-run "` + systemdEscape(t.Dir) + `" "` + systemdEscape(t.Command) + `"
`
}

func renderTimer(t Task) string {
	return `# Managed by tuimgmt
[Unit]
Description=tuimgmt task ` + t.Name + ` of ` + t.Site + `: ` + t.Schedule + `

[Timer]
OnCalendar=` + t.Schedule + `
AccuracySec=1s

[Install]
WantedBy=timers.target
`
}

// Manager adds, lists and removes tasks.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Dir string
	Exe string // the tuimgmt binary the units start
	Log func(string)
}

// NewManager uses /etc/systemd/system.
func NewManager(r sys.Runner, f sys.Files) *Manager {
	return &Manager{R: r, F: f, Dir: Dir, Exe: sys.Executable()}
}

func (m *Manager) log(f string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(f, a...))
	}
}

func (m *Manager) systemctl(ctx context.Context, args ...string) error {
	m.log("$ systemctl %s", strings.Join(args, " "))
	_, err := m.R.Exec(ctx, "systemctl", args...)
	return err
}

// List returns the tasks, of one site if domain isn't empty, with their state.
func (m *Manager) List(ctx context.Context, domain string) ([]Task, error) {
	if !m.F.Exists(m.Dir) {
		return nil, nil
	}
	names, err := m.F.ReadDir(m.Dir)
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, n := range names {
		if !strings.HasPrefix(n, prefix) || !strings.HasSuffix(n, ".service") {
			continue
		}
		b, err := m.F.ReadFile(path.Join(m.Dir, n))
		if err != nil {
			continue
		}
		line, _, _ := strings.Cut(string(b), "\n")
		var t Task
		if !strings.HasPrefix(line, marker) || json.Unmarshal([]byte(strings.TrimPrefix(line, marker)), &t) != nil {
			continue
		}
		if domain == "" || t.Site == domain {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return strings.Compare(a.Unit(), b.Unit()) })
	if len(out) > 0 {
		m.state(ctx, out)
	}
	return out, nil
}

// state fills in Enabled, Last, Result, Next, Running from systemd.
func (m *Manager) state(ctx context.Context, ts []Task) {
	args := []string{"show", "--property=Id,UnitFileState,LastTriggerUSec,NextElapseUSecRealtime,Result,ActiveState,ExecMainStartTimestamp"}
	for _, t := range ts {
		args = append(args, t.Unit()+".timer", t.Unit()+".service")
	}
	res, err := m.R.Query(ctx, "systemctl", args...)
	if err != nil {
		return
	}
	blocks := sys.ParseSystemctlShow(res.Stdout)
	for i := range ts {
		if 2*i+1 >= len(blocks) {
			break
		}
		tm, sv := blocks[2*i], blocks[2*i+1]
		ts[i].Enabled = tm["UnitFileState"] == "enabled"
		ts[i].Last = clean(sv["ExecMainStartTimestamp"]) // also runs started by hand
		if ts[i].Last == "" {
			ts[i].Last = clean(tm["LastTriggerUSec"])
		}
		ts[i].Next = clean(tm["NextElapseUSecRealtime"])
		ts[i].Running = sv["ActiveState"] == "activating"
		if ts[i].Last != "" {
			ts[i].Result = sv["Result"]
		}
	}
}

func clean(s string) string {
	if s == "n/a" || s == "0" {
		return ""
	}
	return s
}

// Get finds a task of a site.
func (m *Manager) Get(ctx context.Context, domain, name string) (Task, error) {
	ts, err := m.List(ctx, domain)
	if err != nil {
		return Task{}, err
	}
	for _, t := range ts {
		if t.Name == name {
			return t, nil
		}
	}
	return Task{}, fmt.Errorf("no task %s of %s", name, domain)
}

// Add makes a task of a site and turns its timer on. An existing task of
// that name is replaced (that is how a task is changed); if it is off, it
// stays off.
func (m *Manager) Add(ctx context.Context, s sites.Site, t Task) error {
	if !s.Managed {
		return errors.New("tuimgmt didn't make this site")
	}
	if !s.HasFiles() {
		return errors.New("a redirect has no folder to run tasks in")
	}
	t.Site, t.User, t.Dir = s.Domain, s.User, s.Dir()
	if err := t.Validate(); err != nil {
		return err
	}
	m.log("$ systemd-analyze calendar %s", t.Schedule)
	if _, err := m.R.Query(ctx, "systemd-analyze", "calendar", "--", t.Schedule); err != nil {
		return fmt.Errorf("schedule %q isn't a systemd calendar expression (e.g. minutely, hourly, *:0/5, Mon *-*-* 04:00)", t.Schedule)
	}
	off := false
	if strings.Contains(t.Command, laravelRun) && !m.F.Exists(path.Join(m.Dir, t.Unit()+".timer")) {
		if j, ok := m.laravelCron(s); ok {
			return fmt.Errorf("cron already runs the Laravel scheduler (%s); move that job here instead: c in the site's tasks, or tuimgmt task adopt %s %s --cron %s", j.Where(), s.Domain, t.Name, j.Where())
		}
	}
	if m.F.Exists(path.Join(m.Dir, t.Unit()+".timer")) { // exits 1 when disabled
		res, _ := m.R.Query(ctx, "systemctl", "is-enabled", t.Unit()+".timer")
		off = strings.TrimSpace(res.Stdout) == "disabled"
	}
	if err := m.write(ctx, t); err != nil {
		return err
	}
	if off {
		m.log("the task is off and stays off")
		return nil
	}
	return m.systemctl(ctx, "enable", "--now", "--quiet", t.Unit()+".timer")
}

// write writes both units of a task and makes systemd read them.
func (m *Manager) write(ctx context.Context, t Task) error {
	svc, tmr := path.Join(m.Dir, t.Unit()+".service"), path.Join(m.Dir, t.Unit()+".timer")
	tx := sys.NewTxn(m.F)
	if _, err := tx.WriteFile(svc, []byte(renderService(t, m.Exe)), 0o644); err != nil {
		return err
	}
	if _, err := tx.WriteFile(tmr, []byte(renderTimer(t)), 0o644); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := m.systemctl(ctx, "daemon-reload"); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return nil
}

// Repair writes the units of older versions again, which killed what a run
// left in the background.
func (m *Manager) Repair(ctx context.Context) (int, error) {
	ts, err := m.List(ctx, "")
	n := 0
	for _, t := range ts {
		b, err := m.F.ReadFile(path.Join(m.Dir, t.Unit()+".service"))
		if err != nil || strings.Contains(string(b), "\n"+killMode+"\n") {
			continue
		}
		if err := m.write(ctx, t); err != nil {
			return n, err
		}
		m.log("task %s of %s: background processes may outlive a run", t.Name, t.Site)
		n++
	}
	return n, err
}

// phpRe finds calls of PHP version v in a command: php8.6, /usr/bin/php8.6.
func phpRe(v string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[\s;&|("'` + "`" + `])((?:/usr/bin/)?php)` + regexp.QuoteMeta(v) + `($|[\s;&|)"'` + "`" + `])`)
}

// ChangePHP makes the tasks of a site that call PHP from call PHP to.
func (m *Manager) ChangePHP(ctx context.Context, domain, from, to string) error {
	ts, err := m.List(ctx, domain)
	if err != nil {
		return err
	}
	re := phpRe(from)
	for _, t := range ts {
		c := re.ReplaceAllString(t.Command, "${1}${2}"+to+"${3}")
		if c == t.Command {
			continue
		}
		t.Command = c
		if err := m.write(ctx, t); err != nil {
			return err
		}
		m.log("task %s: %s", t.Name, c)
	}
	return nil
}

// PHPUsers names the tasks that call PHP version v.
func (m *Manager) PHPUsers(ctx context.Context, v string) ([]string, error) {
	ts, err := m.List(ctx, "")
	var out []string
	for _, t := range ts {
		if phpRe(v).MatchString(t.Command) {
			out = append(out, t.Name+" of "+t.Site)
		}
	}
	return out, err
}

// Remove stops and deletes a task.
func (m *Manager) Remove(ctx context.Context, t Task) error {
	_ = m.systemctl(ctx, "disable", "--now", "--quiet", t.Unit()+".timer")
	_ = m.systemctl(ctx, "kill", t.Unit()+".service") // background processes too, which stop leaves
	_ = m.systemctl(ctx, "stop", "--quiet", t.Unit()+".service")
	for _, f := range []string{t.Unit() + ".timer", t.Unit() + ".service"} {
		if _, err := m.F.Remove(path.Join(m.Dir, f)); err != nil {
			return err
		}
	}
	_ = m.systemctl(ctx, "reset-failed", t.Unit()+".service")
	return m.systemctl(ctx, "daemon-reload")
}

// RemoveSite removes all tasks of a site (when the site is deleted).
func (m *Manager) RemoveSite(ctx context.Context, domain string) error {
	ts, err := m.List(ctx, domain)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if err := m.Remove(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// Enable turns the timer on or off; the task stays.
func (m *Manager) Enable(ctx context.Context, t Task, on bool) error {
	if on {
		return m.systemctl(ctx, "enable", "--now", "--quiet", t.Unit()+".timer")
	}
	return m.systemctl(ctx, "disable", "--now", "--quiet", t.Unit()+".timer")
}

// RunNow starts a run in the background (it doesn't wait for the end).
func (m *Manager) RunNow(ctx context.Context, t Task) error {
	return m.systemctl(ctx, "start", "--no-block", t.Unit()+".service")
}

// Logs are the last lines the task printed.
func (m *Manager) Logs(ctx context.Context, t Task, lines int) (string, error) {
	res, err := m.R.Query(ctx, "journalctl", "--no-pager", "-o", "short-iso", "-n", fmt.Sprint(lines), "-u", t.Unit()+".service")
	return res.Stdout, err
}
