package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"tuimgmt/internal/backup"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/fail2ban"
	"tuimgmt/internal/sys"
)

const dashboardInterval = 5 * time.Second

// dashData is one snapshot of the server.
type dashData struct {
	host     sys.HostInfo
	hostErr  error
	services []sys.ServiceState
	svcErr   error
	firewall string
	at       time.Time
}

type (
	dashDataMsg struct {
		gen  int
		data dashData
	}
	dashTickMsg     struct{ gen int }
	dashOverviewMsg overview
	dashUpdatesMsg  struct {
		n   int
		err error
	}
)

var (
	dashRefresh = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh"))
	dashScroll  = key.NewBinding(key.WithKeys("up", "k", "down", "j"), key.WithHelp("↑↓", "scroll"))
	dashService = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "restart/reload a service"))
)

// overview counts what tuimgmt manages; slower to collect than dashData.
type overview struct {
	sites, apps, running, dbs, banned int
	expiring                          []string // "shop.ch 5d"
	renewFailed                       string
	backupFailed                      string
}

type dashboard struct {
	ov       *overview
	deps     Deps
	gen      int // tick chain; bumped on manual refresh so old ticks die
	data     *dashData
	loading  bool
	updates  *dashUpdatesMsg
	checking bool
	offset   int // first line shown when the content is taller than the panel

	form      *form // service action
	busy, msg string
	msgErr    bool
	logs      []string
}

func (d *dashboard) CapturesInput() bool { return d.form != nil }

func newDashboard(deps Deps) *dashboard { return &dashboard{deps: deps} }

func (d *dashboard) Title() string { return "Dashboard" }
func (d *dashboard) Keys() []key.Binding {
	if d.form != nil {
		return formKeys
	}
	return []key.Binding{dashRefresh, dashScroll, dashService}
}

// serviceTest is the config check run before a reload or restart.
func serviceTest(unit string) []string {
	name := strings.TrimSuffix(unit, ".service")
	switch {
	case name == "nginx":
		return []string{"nginx", "-t"}
	case strings.HasPrefix(name, "php") && strings.HasSuffix(name, "-fpm"):
		return []string{"php-fpm" + strings.TrimSuffix(strings.TrimPrefix(name, "php"), "-fpm"), "-t"}
	}
	return nil
}

func (d *dashboard) openService() {
	if d.data == nil {
		return
	}
	var units []string
	for _, s := range d.data.services {
		if s.Installed && strings.HasSuffix(s.Unit, ".service") {
			units = append(units, s.Unit)
		}
	}
	if len(units) == 0 {
		return
	}
	f := newForm("Service", "Run")
	f.intro = "nginx and PHP-FPM are checked (nginx -t, php-fpm -t) before a reload or restart. Stopping nginx takes all sites down."
	f.choice("unit", "Service", units, 0, "")
	f.choice("action", "Action", []string{"reload", "restart", "start", "stop"}, 0, "reload: re-read the config without dropping connections (where the service can)")
	d.form, d.msg = f, ""
}

func (d *dashboard) runService() tea.Cmd {
	unit, action := d.form.val("unit"), d.form.val("action")
	d.form, d.busy = nil, action+" "+unit
	return runTask(d.deps, "dashboard", action+" "+unit, func(ctx context.Context, log func(string)) error {
		if t := serviceTest(unit); t != nil && action != "stop" {
			log("$ " + sys.CommandLine(t[0], t[1:]...))
			if _, err := d.deps.Runner.Exec(ctx, t[0], t[1:]...); err != nil {
				return err
			}
		}
		verb := action
		if action == "reload" {
			verb = "reload-or-restart"
		}
		log("$ systemctl " + verb + " " + unit)
		_, err := d.deps.Runner.Exec(ctx, "systemctl", verb, unit)
		return err
	})
}

func (d *dashboard) Init() tea.Cmd {
	d.loading, d.checking = true, true
	return tea.Batch(d.collect(), d.checkUpdates(), d.overview())
}

func (d *dashboard) overview() tea.Cmd {
	deps := d.deps
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sm, sup := deps.managers(nil)
		var o overview
		ss, _ := sm.List()
		o.sites = len(ss)
		ps, _ := sup.List()
		o.apps = len(ps)
		if st, err := sup.Status(ctx); err == nil {
			for _, p := range ps {
				if x := st[p.Name]; len(x) > 0 && x[0].State == "RUNNING" {
					o.running++
				}
			}
		}
		if sm.DB != nil {
			dbs, _ := sm.DB.Databases(ctx)
			o.dbs = len(dbs)
		}
		if sm.PG != nil && sm.PG.Installed() {
			pgs, _ := sm.PG.Databases(ctx)
			o.dbs += len(pgs)
		}
		js, _ := (&fail2ban.Manager{R: deps.Runner, F: deps.Files}).Jails(ctx)
		for _, j := range js {
			o.banned += j.CurBanned
		}
		cs, _ := sm.Certs.List(ctx)
		for _, c := range cs {
			if n := c.DaysLeft(time.Now()); n < 14 {
				o.expiring = append(o.expiring, c.Name+" "+certs.Short(n))
			}
		}
		if lr := sm.Certs.LastRenewal(ctx); lr.When != "" && !lr.OK {
			o.renewFailed = lr.Summary()
		}
		if lb := backup.NewManager(deps.Runner, deps.Files, nil).Last(ctx); lb.When != "" && !lb.OK {
			o.backupFailed = lb.Summary()
		}
		return dashOverviewMsg(o)
	}
}

func (d *dashboard) collect() tea.Cmd {
	gen, r := d.gen, d.deps.Runner
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var data dashData
		data.host, data.hostErr = sys.ReadHostInfo()
		data.services, data.svcErr = sys.ServiceStates(ctx, r)
		data.firewall = sys.FirewallStatus(ctx, r)
		data.at = time.Now()
		return dashDataMsg{gen: gen, data: data}
	}
}

func (d *dashboard) checkUpdates() tea.Cmd {
	r := d.deps.Runner
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		n, err := sys.PendingUpgrades(ctx, r)
		return dashUpdatesMsg{n: n, err: err}
	}
}

func (d *dashboard) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case dashDataMsg:
		if msg.gen != d.gen {
			return d, nil
		}
		d.data, d.loading = &msg.data, false
		gen := d.gen
		return d, tea.Tick(dashboardInterval, func(time.Time) tea.Msg { return dashTickMsg{gen: gen} })
	case dashTickMsg:
		if msg.gen != d.gen {
			return d, nil
		}
		return d, d.collect()
	case BootstrapDoneMsg:
		d.deps.Bootstrapped = true
		d.gen++
		return d, tea.Batch(d.collect(), d.overview())
	case dashOverviewMsg:
		o := overview(msg)
		d.ov = &o
	case dataChangedMsg:
		return d, d.overview()
	case dashUpdatesMsg:
		d.updates, d.checking = &msg, false
	case opMsg:
		if msg.owner != "dashboard" {
			return d, nil
		}
		d.busy, d.logs = "", msg.logs
		d.msg, d.msgErr = opResult(msg)
		d.gen++
		return d, d.collect()
	case tea.KeyMsg:
		if d.form != nil {
			act, cmd := d.form.Update(msg)
			switch act {
			case formCancel:
				d.form = nil
			case formSubmit:
				return d, d.runService()
			}
			return d, cmd
		}
		switch msg.String() {
		case "s":
			if d.busy == "" {
				d.openService()
			}
			return d, nil
		case "up", "k":
			d.offset = max(0, d.offset-1)
			return d, nil
		case "down", "j":
			d.offset++ // clamped in View, which knows the height
			return d, nil
		}
		if key.Matches(msg, dashRefresh) {
			d.gen++
			d.loading = true
			cmds := []tea.Cmd{d.collect(), d.overview()}
			if !d.checking {
				d.checking = true
				cmds = append(cmds, d.checkUpdates())
			}
			return d, tea.Batch(cmds...)
		}
	}
	return d, nil
}

func (d *dashboard) View(width, height int) string {
	if d.form != nil {
		return d.form.View(width)
	}
	lines := strings.Split(strings.TrimRight(d.content(width), "\n"), "\n")
	if len(lines) <= height {
		d.offset = 0
		return strings.Join(lines, "\n")
	}
	// Scroll: keep the last line as an indicator of what is hidden.
	visible := height - 1
	d.offset = min(d.offset, len(lines)-visible)
	end := d.offset + visible
	more := fmt.Sprintf("↑↓ %d–%d of %d lines", d.offset+1, end, len(lines))
	return strings.Join(lines[d.offset:end], "\n") + "\n" + styleDim.Render(more)
}

func (d *dashboard) content(width int) string {
	var b strings.Builder
	if !d.deps.Bootstrapped {
		b.WriteString(styleWarn.Render(wrap("This server isn't set up yet. Start tuimgmt with --bootstrap to run the setup.", width)) + "\n\n")
	}
	if d.data == nil {
		b.WriteString(styleDim.Render("Loading…"))
		return b.String()
	}
	system := d.systemView(width)
	services := d.servicesView()
	if width >= 90 {
		left := lipgloss.NewStyle().Width(width/2 + 4).Render(system)
		b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, left, services))
	} else {
		b.WriteString(system + "\n" + services)
	}
	b.WriteString("\n" + d.overviewView(width) + d.footerView())
	if d.busy != "" {
		b.WriteString("\n\n" + styleWarn.Render(d.busy+" …"))
	} else if d.msg != "" {
		b.WriteString("\n\n" + strings.TrimRight(resultView(d.msg, d.msgErr, d.logs, width), "\n"))
	}
	return b.String()
}

func (d *dashboard) overviewView(width int) string {
	if d.ov == nil || !d.deps.Bootstrapped {
		return ""
	}
	o := d.ov
	apps := fmt.Sprintf("%d/%d apps running", o.running, o.apps)
	if o.running < o.apps {
		apps = styleWarn.Render(apps)
	}
	parts := []string{fmt.Sprintf("%d sites", o.sites), apps, fmt.Sprintf("%d databases", o.dbs), fmt.Sprintf("%d banned IPs", o.banned)}
	s := styleSection.Render("Managed") + "\n  " + wrap(strings.Join(parts, styleDim.Render(" · ")), width-2) + "\n"
	if o.backupFailed != "" {
		s += "  " + styleErr.Render(wrap(o.backupFailed, width-2)) + "\n"
	}
	if o.renewFailed != "" {
		s += "  " + styleErr.Render(wrap(o.renewFailed+" (see Certificates)", width-2)) + "\n"
	}
	if len(o.expiring) > 0 {
		s += "  " + styleErr.Render(wrap("certificates expiring soon: "+strings.Join(o.expiring, ", "), width-2)) + "\n"
	}
	return s + "\n"
}

func (d *dashboard) systemView(width int) string {
	h := d.data.host
	barW := 10
	if width >= 90 {
		barW = 14
	}
	row := func(k, v string) string { return "  " + styleDim.Render(fmt.Sprintf("%-9s", k)) + " " + v + "\n" }
	var b strings.Builder
	b.WriteString(styleSection.Render("System") + "\n")
	b.WriteString(row("Host", styleBold.Render(h.Hostname)))
	b.WriteString(row("OS", d.deps.OS.PrettyName))
	b.WriteString(row("Kernel", h.Kernel))
	b.WriteString(row("Uptime", humanDuration(h.Uptime)))
	load := fmt.Sprintf("%.2f %.2f %.2f", h.Load[0], h.Load[1], h.Load[2])
	if h.CPUs > 0 && h.Load[0] > float64(h.CPUs) {
		load = styleWarn.Render(load)
	}
	b.WriteString(row("Load", load+styleDim.Render(fmt.Sprintf(" (%d CPUs)", h.CPUs))))
	used := h.MemTotal - h.MemAvailable
	b.WriteString(row("Memory", bar(used, h.MemTotal, barW)+" "+humanBytes(used)+" / "+humanBytes(h.MemTotal)))
	if h.SwapTotal > 0 {
		su := h.SwapTotal - h.SwapFree
		b.WriteString(row("Swap", bar(su, h.SwapTotal, barW)+" "+humanBytes(su)+" / "+humanBytes(h.SwapTotal)))
	}
	du := h.DiskTotal - h.DiskAvail
	b.WriteString(row("Disk /", bar(du, h.DiskTotal, barW)+" "+humanBytes(du)+" / "+humanBytes(h.DiskTotal)))
	if d.data.hostErr != nil {
		b.WriteString("  " + styleErr.Render(d.data.hostErr.Error()) + "\n")
	}
	return b.String()
}

func (d *dashboard) servicesView() string {
	var b strings.Builder
	b.WriteString(styleSection.Render("Services") + "\n")
	for _, s := range d.data.services {
		b.WriteString(fmt.Sprintf("  %s %-16s %s\n", serviceDot(s), s.Label, serviceText(s)))
	}
	fw := styleDim.Render("unknown (needs root)")
	switch d.data.firewall {
	case "active":
		fw = styleOK.Render("active")
	case "inactive":
		fw = styleErr.Render("inactive")
	}
	dot := styleDim.Render("–")
	if d.data.firewall == "active" {
		dot = styleOK.Render("●")
	} else if d.data.firewall == "inactive" {
		dot = styleErr.Render("●")
	}
	b.WriteString(fmt.Sprintf("  %s %-16s %s\n", dot, "Firewall (ufw)", fw))
	if d.data.svcErr != nil {
		b.WriteString("  " + styleErr.Render("systemd: "+firstLine(d.data.svcErr.Error())) + "\n")
	}
	return b.String()
}

func serviceDot(s sys.ServiceState) string {
	switch {
	case !s.Installed:
		return styleDim.Render("–")
	case s.Active == "active":
		return styleOK.Render("●")
	case s.Active == "failed":
		return styleErr.Render("●")
	default:
		return styleWarn.Render("○")
	}
}

func serviceText(s sys.ServiceState) string {
	switch {
	case !s.Installed:
		return styleDim.Render("not installed")
	case s.Active == "active":
		return styleOK.Render(s.Sub)
	case s.Active == "failed":
		return styleErr.Render("failed")
	default:
		return styleWarn.Render(s.Active)
	}
}

func (d *dashboard) footerView() string {
	var parts []string
	switch {
	case d.updates == nil:
		parts = append(parts, styleDim.Render("checking for updates…"))
	case d.updates.err != nil:
		parts = append(parts, styleErr.Render("update check failed: "+firstLine(d.updates.err.Error())))
	case d.updates.n == 0:
		parts = append(parts, styleOK.Render("system up to date"))
	default:
		parts = append(parts, styleWarn.Render(fmt.Sprintf("%d packages can be upgraded", d.updates.n)))
	}
	if d.data.host.RebootRequired {
		parts = append(parts, styleWarn.Render("reboot required"))
	}
	when := "updated " + d.data.at.Format("15:04:05")
	if d.loading {
		when = "refreshing…"
	}
	parts = append(parts, styleDim.Render(when))
	return styleSection.Render("Updates") + "\n  " + strings.Join(parts, styleDim.Render(" · "))
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}
