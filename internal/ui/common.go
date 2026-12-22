package ui

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/certs"
	lg "tuimgmt/internal/logs"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
)

var (
	kDNSGo   = key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "check now"))
	kDNSStop = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "stop"))
)

// dataChangedMsg tells all screens to reload after a change.
type dataChangedMsg struct{}

// opMsg is the result of a change that ran in the background.
type opMsg struct {
	owner string // the screen that started it
	title string
	err   error
	logs  []string
}

// managers builds the site and app managers; log gets their command lines.
func (d Deps) managers(log func(string)) (*sites.Manager, *supervisor.Manager) {
	sup := supervisor.NewManager(d.Runner, d.Files, d.DryRun)
	sup.Log = log
	sm := sites.NewManager(d.Runner, d.Files, sup)
	sm.Log = log
	email := ""
	if st, err := bootstrap.LoadState(d.Files, d.Paths.StateFile); err == nil {
		email = st.Email
		sm.PortMin, sm.PortMax = st.Ports()
	}
	sm.Certs = certs.NewManager(d.Runner, d.Files, email)
	sm.Certs.Log = log
	sm.Certs.DNS = d.DNS
	if sm.DB = mariadb.NewIfInstalled(d.Runner, d.Files); sm.DB != nil {
		sm.DB.Log = log
	}
	sm.PG = postgres.NewManager(d.Runner, d.Files)
	sm.PG.Log = log
	sm.Redis = redis.NewManager(d.Runner, d.Files)
	sm.Redis.Log = log
	tm := tasks.NewManager(d.Runner, d.Files)
	tm.Log = log
	sm.Tasks = tm
	return sm, sup
}

// runTask runs a change in the background, audits it and reports an opMsg.
// fn gets a log function for the commands it runs. While another tuimgmt
// (the CLI) changes the server it waits.
func runTask(d Deps, owner, title string, fn func(ctx context.Context, log func(string)) error) tea.Cmd {
	return runFree(d, owner, title, func(ctx context.Context, log func(string)) error {
		if !d.DryRun {
			lock, err := sys.LockChanges(ctx, d.Paths.ChangeLock, log)
			if err != nil {
				return err
			}
			defer lock.Release()
		}
		return fn(ctx, log)
	})
}

// runFree is runTask without the lock: for what can take long and leaves
// the configuration alone (backups, dumps, SQL).
//
// There is no time limit: stopping apt or a restore halfway does more harm
// than waiting. Quitting asks first while a task runs.
func runFree(d Deps, owner, title string, fn func(ctx context.Context, log func(string)) error) tea.Cmd {
	if d.running != nil {
		d.running.Add(1)
	}
	return func() tea.Msg {
		if d.running != nil {
			defer d.running.Add(-1)
		}
		var mu sync.Mutex
		var logs []string
		log := func(l string) {
			mu.Lock()
			logs = append(logs, l)
			mu.Unlock()
		}
		dry, _ := d.Runner.(*sys.DryRunner)
		before := 0
		if dry != nil {
			before = len(dry.Planned())
		}
		err := fn(context.Background(), log)
		if dry != nil {
			for _, p := range dry.Planned()[before:] {
				log("would run: " + p)
			}
		} else {
			res := "ok"
			if err != nil {
				res = "failed: " + err.Error()
			}
			if aerr := sys.Audit(d.Paths.AuditLog, title, res); aerr != nil { // the change stands
				log("can't write the audit log: " + aerr.Error())
			}
		}
		return opMsg{owner: owner, title: title, err: err, logs: logs}
	}
}

// runOp is runTask with the site and app managers.
func runOp(d Deps, owner, title string, fn func(ctx context.Context, sm *sites.Manager, sup *supervisor.Manager) error) tea.Cmd {
	return runTask(d, owner, title, func(ctx context.Context, log func(string)) error {
		sm, sup := d.managers(log)
		return fn(ctx, sm, sup)
	})
}

// dnsTickMsg redraws a busy screen: a DNS validation may wait for records.
type dnsTickMsg struct{ owner string }

func dnsTick(owner string) tea.Cmd {
	return tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg { return dnsTickMsg{owner} })
}

// dnsKey is a key while a screen is busy.
func dnsKey(p *certs.DNSPrompt, k string) {
	if p.Records() == nil {
		return
	}
	switch k {
	case "c":
		p.Continue()
	case "x":
		p.Stop()
	}
}

// dnsKeys are the keys of a screen that is busy.
func dnsKeys(p *certs.DNSPrompt) []key.Binding {
	if p.Records() == nil {
		return nil
	}
	return []key.Binding{kDNSGo, kDNSStop}
}

// dnsView tells which TXT records to make; empty when no DNS validation waits.
func dnsView(p *certs.DNSPrompt, width int) string {
	rs := p.Records()
	if rs == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(wrap("Create these TXT records at your DNS provider. tuimgmt goes on by itself once the domain's name servers have them.", width) + "\n")
	for _, r := range rs {
		state := styleOK.Render("✓ found")
		if !r.Seen {
			state = styleWarn.Render("… " + orUnseen(r.Note))
		}
		b.WriteString("\n" + styleBold.Render(r.Name) + "\n  " + r.Value + "\n  " + fit(state, width-2, 1) + "\n")
	}
	b.WriteString("\n" + styleDim.Render(wrap("c: let Let's Encrypt check now · x: stop; the same records are good for the next try within a few days. Other changes wait meanwhile.", width)))
	return b.String()
}

func orUnseen(s string) string {
	if s == "" {
		return "checking"
	}
	return s
}

// opResult turns an opMsg into the message line of a screen.
func opResult(msg opMsg) (string, bool) {
	if msg.err != nil {
		return msg.title + ": " + msg.err.Error(), true
	}
	return msg.title + ": done", false
}

type column struct {
	title string
	width int // 0: the rest of the line
}

// table draws rows with a header; the cursor row is highlighted and the
// view scrolls so it stays visible. offset is kept between calls.
func table(cols []column, rows [][]string, cursor int, offset *int, width, height int) string {
	fixed := 0
	for _, c := range cols {
		fixed += c.width + 1
	}
	cell := func(s string, w int) string {
		s = ansi.Truncate(s, w, "…")
		return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
	}
	line := func(vals []string, style func(int, string) string) string {
		var b strings.Builder
		for i, c := range cols {
			w := c.width
			if w == 0 {
				w = max(4, width-fixed-1)
			}
			b.WriteString(style(i, cell(vals[i], w)) + " ")
		}
		return strings.TrimRight(b.String(), " ")
	}
	titles := make([]string, len(cols))
	for i, c := range cols {
		titles[i] = c.title
	}
	var b strings.Builder
	b.WriteString(line(titles, func(_ int, s string) string { return styleDim.Render(s) }) + "\n")
	if len(rows) == 0 {
		return b.String()
	}
	room := max(1, height-1)
	if cursor < *offset {
		*offset = cursor
	}
	if cursor >= *offset+room {
		*offset = cursor - room + 1
	}
	*offset = max(0, min(*offset, len(rows)-room))
	for i := *offset; i < min(len(rows), *offset+room); i++ {
		b.WriteString(rowMark(i, cursor))
		if i == cursor {
			plain := make([]string, len(rows[i]))
			for j, v := range rows[i] {
				plain[j] = ansi.Strip(v)
			}
			b.WriteString(styleMenuActive.UnsetPadding().Render(line(plain, func(_ int, s string) string { return s })) + "\n")
		} else {
			b.WriteString(line(rows[i], func(_ int, s string) string { return s }) + "\n")
		}
	}
	return b.String()
}

// stateStyle colors a Supervisor state.
func stateStyle(state string) string {
	switch state {
	case "RUNNING":
		return styleOK.Render(state)
	case "FATAL", "BACKOFF", "EXITED", "UNKNOWN":
		return styleErr.Render(state)
	case "":
		return styleDim.Render("–")
	default:
		return styleWarn.Render(state)
	}
}

// cleanLines neutralises control characters in each line of s.
func cleanLines(s string) string {
	ls := strings.Split(s, "\n")
	for i, l := range ls {
		ls[i] = lg.Clean(l)
	}
	return strings.Join(ls, "\n")
}

// resultView shows the outcome of the last change.
// notePrefix marks a log line that is shown after a successful operation
// too (e.g. a generated password).
const notePrefix = "note: "

func resultView(msg string, isErr bool, logs []string, width int) string {
	if msg == "" {
		return ""
	}
	// Command output can carry escape sequences (from users' files, apps).
	msg = cleanLines(msg)
	logs = slices.Clone(logs)
	for i, l := range logs {
		logs[i] = lg.Clean(l)
	}
	var b strings.Builder
	if isErr {
		b.WriteString(styleErr.Render(wrap(msg, width)) + "\n")
		start := max(0, len(logs)-6)
		for _, l := range logs[start:] {
			b.WriteString(styleDim.Render(l) + "\n")
		}
	} else {
		b.WriteString(styleOK.Render(wrap(msg, width)) + "\n")
		for _, l := range logs {
			if strings.HasPrefix(l, "would run: ") {
				b.WriteString(styleDim.Render(l) + "\n")
			} else if n, ok := strings.CutPrefix(l, notePrefix); ok {
				b.WriteString(wrap(n, width) + "\n")
			}
		}
	}
	return b.String()
}
