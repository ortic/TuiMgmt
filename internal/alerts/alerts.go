// Package alerts watches the server and tells a webhook (Slack, Discord,
// Mattermost, Rocket.Chat, ntfy, …) when something goes wrong: a service
// or app that is down, a disk that fills up, a certificate about to
// expire, a failed backup or scheduled task. A systemd timer runs the check every 5 minutes;
// a message goes out only when a problem appears or is resolved.
//
// The webhook URL holds a token, so it lives in a root-only file and is
// sent by tuimgmt itself (net/http), never on a command line.
package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"tuimgmt/internal/backup"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
)

const (
	ConfFile    = "/etc/tuimgmt/alerts.json"
	StateFile   = "/var/lib/tuimgmt/alerts-state.json"
	ServiceFile = "/etc/systemd/system/tuimgmt-alerts.service"
	TimerFile   = "/etc/systemd/system/tuimgmt-alerts.timer"

	DiskPercent = 90 // alert from this much of / used
	CertDays    = 10 // alert when a certificate has fewer days left (renewal starts at 30)
	// CertDaysDNS: with DNS validation a person has to renew it.
	CertDaysDNS = 21
)

// Config is where the alerts go.
type Config struct {
	URL    string `json:"url"`
	Format string `json:"format"` // json: {"text","content"} (Slack, Discord, Mattermost …); text: plain body (ntfy)
}

// Formats a webhook can take.
var Formats = []string{"json", "text"}

// Validate checks the URL and the format.
func (c Config) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(c.URL, " \n\t") {
		return errors.New("webhook: an http(s) URL")
	}
	if !slices.Contains(Formats, c.Format) {
		return fmt.Errorf("format: %s", strings.Join(Formats, " or "))
	}
	return nil
}

// Host is the URL's host, to show it without its token.
func (c Config) Host() string {
	if u, err := url.Parse(c.URL); err == nil {
		return u.Host
	}
	return "?"
}

// Problem is one thing that is wrong. Key stays the same while it lasts.
type Problem struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// Inputs are what a check looks at.
type Inputs struct {
	Services        []sys.ServiceState
	Apps            map[string][]supervisor.Status
	DiskTotal       uint64
	DiskAvail       uint64
	Certs           []certs.Cert
	BackupScheduled bool
	Backup          backup.LastRun
	Tasks           []tasks.Task
	Now             time.Time
}

// Problems finds what is wrong, sorted by key.
func Problems(in Inputs) []Problem {
	var out []Problem
	for _, s := range in.Services {
		if s.Installed && s.Active != "active" && s.Active != "activating" && s.Active != "reloading" {
			out = append(out, Problem{"service:" + s.Unit, fmt.Sprintf("service %s is %s", s.Label, s.Active)})
		}
	}
	for _, ps := range in.Apps {
		for _, p := range ps {
			switch p.State {
			case "FATAL", "BACKOFF", "EXITED", "UNKNOWN":
				out = append(out, Problem{"app:" + p.Name, fmt.Sprintf("app %s is %s", p.Name, p.State)})
			}
		}
	}
	if in.DiskTotal > 0 {
		used := 100 - int(in.DiskAvail*100/in.DiskTotal)
		if used >= DiskPercent {
			out = append(out, Problem{"disk:/", fmt.Sprintf("disk / is %d%% full", used)})
		}
	}
	for _, c := range in.Certs {
		n := c.DaysLeft(in.Now)
		if c.DNS && n < CertDaysDNS {
			out = append(out, Problem{"cert:" + c.Name, fmt.Sprintf("certificate %s expires in %d days and needs new DNS records: tuimgmt cert renew %s", c.Name, n, c.Name)})
		} else if n < CertDays {
			out = append(out, Problem{"cert:" + c.Name, fmt.Sprintf("certificate %s expires in %d days", c.Name, n)})
		}
	}
	for _, t := range in.Tasks {
		if t.Enabled && t.Failed() {
			out = append(out, Problem{"task:" + t.Unit(), fmt.Sprintf("task %s of %s failed (%s)", t.Name, t.Site, t.Result)})
		}
	}
	if in.BackupScheduled && in.Backup.When != "" && !in.Backup.OK {
		out = append(out, Problem{"backup", "the daily backup failed (" + in.Backup.When + ")"})
	}
	slices.SortFunc(out, func(a, b Problem) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// Gather looks at the server: services, apps, disk, certificates, backups.
func Gather(ctx context.Context, r sys.Runner, sup *supervisor.Manager, cm *certs.Manager, bm *backup.Manager) Inputs {
	in := Inputs{Now: time.Now()}
	in.Services, _ = sys.ServiceStates(ctx, r)
	in.Apps, _ = sup.Status(ctx)
	if h, err := sys.ReadHostInfo(); err == nil || h.DiskTotal > 0 {
		in.DiskTotal, in.DiskAvail = h.DiskTotal, h.DiskAvail
	}
	in.Certs, _ = cm.List(ctx)
	in.BackupScheduled = bm.Scheduled()
	in.Backup = bm.Last(ctx)
	in.Tasks, _ = tasks.NewManager(r, bm.F).List(ctx, "")
	return in
}

// Diff is what appeared and what went away since the last check.
func Diff(prev, cur []Problem) (added, resolved []Problem) {
	has := func(ps []Problem, k string) bool {
		return slices.ContainsFunc(ps, func(p Problem) bool { return p.Key == k })
	}
	for _, p := range cur {
		if !has(prev, p.Key) {
			added = append(added, p)
		}
	}
	for _, p := range prev {
		if !has(cur, p.Key) {
			resolved = append(resolved, p)
		}
	}
	return added, resolved
}

// Message is the text sent for a change.
func Message(host string, added, resolved []Problem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "tuimgmt on %s:", host)
	for _, p := range added {
		b.WriteString("\n⚠ " + p.Text)
	}
	for _, p := range resolved {
		b.WriteString("\n✓ resolved: " + p.Text)
	}
	return b.String()
}

// Manager reads the settings and the state and sends messages.
type Manager struct {
	R      sys.Runner
	F      sys.Files
	Log    func(string)
	Client *http.Client
	Host   string
}

// NewManager uses the server's host name.
func NewManager(r sys.Runner, f sys.Files) *Manager {
	h, _ := os.Hostname()
	return &Manager{R: r, F: f, Client: &http.Client{Timeout: 15 * time.Second}, Host: h}
}

func (m *Manager) log(f string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(f, a...))
	}
}

// Config reads the settings; ok is false when alerts are off.
func (m *Manager) Config() (Config, bool) {
	var c Config
	b, err := m.F.ReadFile(ConfFile)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Validate() != nil {
		return c, false
	}
	return c, true
}

// Send posts a message to the webhook.
func (m *Manager) Send(ctx context.Context, c Config, msg string) error {
	var body []byte
	ctype := "text/plain; charset=utf-8"
	if c.Format == "json" {
		body, _ = json.Marshal(map[string]string{"text": msg, "content": msg})
		ctype = "application/json"
	} else {
		body = []byte(msg)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ctype)
	if c.Format == "text" {
		req.Header.Set("Title", "tuimgmt on "+m.Host) // ntfy
	}
	m.log("POST to %s (%s)", c.Host(), c.Format)
	res, err := m.Client.Do(req)
	if err != nil {
		// the error holds the URL with its token
		return fmt.Errorf("sending to %s failed", c.Host())
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s answered %s", c.Host(), res.Status)
	}
	return nil
}

func (m *Manager) state() []Problem {
	var ps []Problem
	if b, err := m.F.ReadFile(StateFile); err == nil {
		_ = json.Unmarshal(b, &ps)
	}
	return ps
}

// Check compares the problems with the last check and sends what changed.
// The state is only saved once the message went out, so a webhook that is
// down gets the message on a later check.
func (m *Manager) Check(ctx context.Context, cur []Problem) (added, resolved []Problem, err error) {
	c, ok := m.Config()
	if !ok {
		return nil, nil, errors.New("alerts are off: tuimgmt alerts set <webhook URL>")
	}
	added, resolved = Diff(m.state(), cur)
	if len(added)+len(resolved) == 0 {
		return nil, nil, nil
	}
	if err := m.Send(ctx, c, Message(m.Host, added, resolved)); err != nil {
		return added, resolved, err
	}
	if cur == nil {
		cur = []Problem{}
	}
	b, _ := json.Marshal(cur)
	_, err = m.F.WriteFile(StateFile, b, 0o600)
	return added, resolved, err
}

const unit = `# Managed by tuimgmt
[Unit]
Description=tuimgmt: check the server and send alerts

[Service]
Type=oneshot
ExecStart=%s alerts check
`

const timer = `# Managed by tuimgmt
[Unit]
Description=tuimgmt: check the server every 5 minutes

[Timer]
OnBootSec=2min
OnUnitActiveSec=5min

[Install]
WantedBy=timers.target
`

// Set saves the settings and turns the timer on.
func (m *Manager) Set(ctx context.Context, c Config, exe string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	if _, err := m.F.WriteFile(ConfFile, b, 0o600); err != nil {
		return err
	}
	if _, err := m.F.WriteFile(ServiceFile, []byte(fmt.Sprintf(unit, exe)), 0o644); err != nil {
		return err
	}
	if _, err := m.F.WriteFile(TimerFile, []byte(timer), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "--now", "--quiet", "tuimgmt-alerts.timer"}} {
		m.log("$ systemctl %s", strings.Join(args, " "))
		if _, err := m.R.Exec(ctx, "systemctl", args...); err != nil {
			return err
		}
	}
	return nil
}

// Off stops the checks and forgets the webhook and the state.
func (m *Manager) Off(ctx context.Context) error {
	if m.F.Exists(TimerFile) {
		m.log("$ systemctl disable --now tuimgmt-alerts.timer")
		if _, err := m.R.Exec(ctx, "systemctl", "disable", "--now", "--quiet", "tuimgmt-alerts.timer"); err != nil {
			return err
		}
	}
	for _, f := range []string{TimerFile, ServiceFile, ConfFile, StateFile} {
		if _, err := m.F.Remove(f); err != nil {
			return err
		}
	}
	_, err := m.R.Exec(ctx, "systemctl", "daemon-reload")
	return err
}
