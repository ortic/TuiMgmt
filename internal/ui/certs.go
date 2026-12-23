package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/certs"
	lg "tuimgmt/internal/logs"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
)

type certsLoadedMsg struct {
	list  []certs.Cert
	sites []sites.Site
	timer certs.Timer
	last  certs.LastRun
	err   error
}

var (
	kRenew = key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "renew if due"))
	kTest  = key.NewBinding(key.WithKeys("T"), key.WithHelp("T", "test renewal"))
	kAll   = key.NewBinding(key.WithKeys("A"), key.WithHelp("A", "renew all due"))
	kForce = key.NewBinding(key.WithKeys("F"), key.WithHelp("F", "force renewal"))
)

// daysStyle colors the days a certificate has left.
func daysStyle(days int) string {
	s := certs.Short(days)
	switch {
	case days < 7:
		return styleErr.Render(s)
	case days < 14:
		return styleWarn.Render(s)
	}
	return styleOK.Render(s)
}

type certsScreen struct {
	deps           Deps
	list           []certs.Cert
	sites          []sites.Site
	timer          certs.Timer
	last           certs.LastRun
	loadErr        error
	loaded         bool
	cursor, offset int

	mode     screenMode
	form     *form
	formKind string // new, delete
	target   certs.Cert
	eligible []sites.Site
	busy     string
	msg      string
	msgErr   bool
	logs     []string
}

func newCertsScreen(deps Deps) *certsScreen { return &certsScreen{deps: deps} }

func (c *certsScreen) Title() string       { return "Certificates" }
func (c *certsScreen) Init() tea.Cmd       { return c.load() }
func (c *certsScreen) CapturesInput() bool { return c.mode == modeForm || c.mode == modeConfirm }

func (c *certsScreen) Keys() []key.Binding {
	switch c.mode {
	case modeForm, modeConfirm:
		return formKeys
	case modeBusy:
		return dnsKeys(c.deps.DNS)
	}
	return []key.Binding{kMove, kNew, kRenew, kTest, kAll, kForce, kDelete, kRefresh}
}

func (c *certsScreen) load() tea.Cmd {
	d := c.deps
	return func() tea.Msg {
		sm, _ := d.managers(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		list, err := sm.Certs.List(ctx)
		ss, _ := sm.List()
		return certsLoadedMsg{list: list, sites: ss, timer: sm.Certs.TimerState(ctx), last: sm.Certs.LastRenewal(ctx), err: err}
	}
}

func (c *certsScreen) selected() (certs.Cert, bool) {
	if c.cursor < 0 || c.cursor >= len(c.list) {
		return certs.Cert{}, false
	}
	return c.list[c.cursor], true
}

// siteOf is the site that uses the certificate.
func (c *certsScreen) siteOf(cert certs.Cert) (sites.Site, bool) {
	for _, s := range c.sites {
		if slices.Contains(s.CertNames(), cert.Name) {
			return s, true
		}
	}
	return sites.Site{}, false
}

func (c *certsScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case certsLoadedMsg:
		c.list, c.sites, c.timer, c.last, c.loadErr, c.loaded = msg.list, msg.sites, msg.timer, msg.last, msg.err, true
		c.cursor = max(0, min(c.cursor, len(c.list)-1))
	case dataChangedMsg:
		return c, c.load()
	case dnsTickMsg:
		if msg.owner == "certs" && c.mode == modeBusy {
			return c, dnsTick("certs")
		}
	case opMsg:
		if msg.owner != "certs" {
			return c, nil
		}
		c.mode, c.logs, c.msgErr = modeList, msg.logs, msg.err != nil
		if msg.err != nil {
			c.msg = msg.title + ": " + msg.err.Error()
		} else {
			c.msg = msg.title + ": done"
		}
		return c, func() tea.Msg { return dataChangedMsg{} }
	case tea.KeyMsg:
		return c, c.key(msg)
	}
	return c, nil
}

func (c *certsScreen) start(title string, fn func(context.Context, *sites.Manager, *supervisor.Manager) error) tea.Cmd {
	c.mode, c.busy, c.msg = modeBusy, title, ""
	return tea.Batch(runOp(c.deps, "certs", title, fn), dnsTick("certs"))
}

func (c *certsScreen) key(msg tea.KeyMsg) tea.Cmd {
	switch c.mode {
	case modeForm, modeConfirm:
		act, cmd := c.form.Update(msg)
		switch act {
		case formCancel:
			c.mode = modeList
		case formSubmit:
			return c.submit()
		}
		return cmd
	case modeBusy:
		dnsKey(c.deps.DNS, msg.String())
		return nil
	}
	switch msg.String() {
	case "up", "k":
		c.cursor = max(0, c.cursor-1)
	case "down", "j":
		c.cursor = max(0, min(len(c.list)-1, c.cursor+1))
	case "r":
		return c.load()
	case "n":
		c.openNew()
	case "w", "T":
		cert, ok := c.selected()
		if !ok {
			return nil
		}
		test := msg.String() == "T"
		title := "renew " + cert.Name
		if test {
			title = "test renewal of " + cert.Name
		}
		return c.start(title, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.Certs.Renew(ctx, cert.Name, test)
		})
	case "A":
		return c.start("renew all certificates that are due", func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.Certs.RenewOpts(ctx, "", certs.RenewOptions{})
		})
	case "F":
		cert, ok := c.selected()
		if !ok {
			return nil
		}
		// Let's Encrypt allows 5 certificates per set of names a week:
		// forcing is for a changed key or a broken certificate only.
		return c.start("force renewal of "+cert.Name, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.Certs.RenewOpts(ctx, cert.Name, certs.RenewOptions{Force: true})
		})
	case "d":
		if cert, ok := c.selected(); ok {
			c.openDelete(cert)
		}
	}
	return nil
}

func (c *certsScreen) openNew() {
	c.eligible = nil
	var names []string
	for _, s := range c.sites {
		if s.Managed && s.Enabled && !s.HTTPS {
			c.eligible = append(c.eligible, s)
			names = append(names, s.Domain)
		}
	}
	if len(names) == 0 {
		c.msg, c.msgErr, c.logs = "no site without HTTPS: create a site first (Sites, n); it must be switched on", true, nil
		return
	}
	f := newForm("New certificate", "Request")
	f.intro = "Let's Encrypt checks over HTTP that the domains of the site point to this server, or, for an internal one, a DNS record you create. Then the site is served over HTTPS and HTTP redirects to it."
	f.choice("site", "Site", names, 0, "")
	httpsFields(f, false)
	perDomainField(f, false, func() bool { return len(c.eligible[f.get("site").sel].Aliases) > 0 })
	c.form, c.formKind, c.mode = f, "new", modeForm
}

// httpsFields are the HTTPS options, shared with the Sites screen.
func httpsFields(f *form, dns bool) {
	f.check("hsts", "HSTS", false, "browsers then use only HTTPS for a year; turn it on once HTTPS works")
	validationFields(f, dns, func() bool { return true })
}

// validationFields: how Let's Encrypt checks the domains.
func validationFields(f *form, dns bool, show func() bool) {
	v := f.check("dns", "DNS validation", dns, "for a server the internet doesn't reach: you create TXT records, also for every renewal")
	v.show = show
	f.check("skipdns", "Skip DNS check", false, "if the server is behind NAT or a proxy like Cloudflare").show = func() bool { return show() && !v.on }
}

// perDomainField: one certificate for all domains, or one for each.
func perDomainField(f *form, on bool, show func() bool) {
	f.check("perdomain", "One per domain", on, "a certificate for each domain: one with wrong DNS doesn't hold up the others").show = func() bool { return show() && !f.on("dns") }
}

// httpsOptions reads the fields above.
func httpsOptions(f *form) sites.HTTPSOptions {
	o := sites.HTTPSOptions{HSTS: f.has("hsts") && f.on("hsts"), SkipDNS: f.on("skipdns"), DNS: f.on("dns")}
	if f.has("perdomain") {
		per := f.on("perdomain") && !o.DNS
		o.PerName = &per
	}
	return o
}

func (c *certsScreen) openDelete(cert certs.Cert) {
	f := newForm("Delete certificate "+cert.Name, "Delete")
	f.intro = "Removes the certificate from this server (it isn't revoked)."
	if s, ok := c.siteOf(cert); ok {
		if len(s.CertNames()) > 1 {
			f.intro += " " + cert.Name + " goes back to HTTP only; the other domains of the site " + s.Domain + " keep theirs."
		} else {
			f.intro += " The site " + s.Domain + " uses it: it goes back to HTTP only."
		}
	}
	f.text("confirm", "Type the name", "", "to confirm: "+cert.Name)
	c.form, c.formKind, c.target, c.mode = f, "delete", cert, modeConfirm
}

func (c *certsScreen) submit() tea.Cmd {
	f := c.form
	switch c.formKind {
	case "new":
		site := c.eligible[f.get("site").sel]
		o := httpsOptions(f)
		return c.start("HTTPS for "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.EnableHTTPS(ctx, site, o)
		})
	case "delete":
		cert := c.target
		if f.val("confirm") != cert.Name {
			f.err = "type " + cert.Name + " to confirm"
			return nil
		}
		site, used := c.siteOf(cert)
		return c.start("delete certificate "+cert.Name, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			if used {
				return sm.DropCert(ctx, site, cert.Name)
			}
			return sm.Certs.Delete(ctx, cert.Name)
		})
	}
	return nil
}

func (c *certsScreen) View(width, height int) string {
	switch c.mode {
	case modeForm, modeConfirm:
		return c.form.View(width)
	case modeBusy:
		if v := dnsView(c.deps.DNS, width); v != "" {
			return styleSection.Render("Certificates: "+c.busy) + "\n\n" + v
		}
		return styleSection.Render("Certificates") + "\n\n" + styleWarn.Render(c.busy+" … (Let's Encrypt can take a minute)")
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Certificates (Let's Encrypt)") + "\n")
	if !c.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	timer := styleErr.Render("renewal timer: " + orUnknown(c.timer.Active))
	if c.timer.Active == "active" {
		timer = styleOK.Render("renewal timer active") + styleDim.Render(", next run "+c.timer.Next)
	}
	b.WriteString(timer + "\n")
	if c.last.When == "" || c.last.OK {
		b.WriteString(styleDim.Render(fit(c.last.Summary(), width, 1)) + "\n")
	} else {
		b.WriteString(styleErr.Render(wrap(c.last.Summary(), width)) + "\n")
		for _, l := range c.last.Lines {
			b.WriteString(styleDim.Render(fit("  "+lg.Clean(l), width, 1)) + "\n")
		}
	}
	if c.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("certbot: "+firstLine(c.loadErr.Error()), width)) + "\n")
	}
	if len(c.list) == 0 {
		b.WriteString("\nNo certificates yet. Press " + styleBold.Render("n") + " to get one for a site.\n")
		b.WriteString(resultView(c.msg, c.msgErr, c.logs, width))
		return b.String()
	}
	now := time.Now()
	rows := make([][]string, len(c.list))
	for i, cert := range c.list {
		rows[i] = []string{cert.Name, daysStyle(cert.DaysLeft(now)), cert.Expiry.Format("2006-01-02"), strings.Join(cert.Domains, " ")}
	}
	result := resultView(c.msg, c.msgErr, c.logs, width)
	detail := c.detailView()
	tableH := max(3, height-2-countLines(detail)-countLines(result)-1)
	b.WriteString(table([]column{{"NAME", 22}, {"LEFT", 7}, {"EXPIRES", 10}, {"DOMAINS", 0}}, rows, c.cursor, &c.offset, width, min(tableH, len(rows)+1)))
	b.WriteString("\n" + detail + result)
	return b.String()
}

func (c *certsScreen) detailView() string {
	cert, ok := c.selected()
	if !ok {
		return ""
	}
	row := func(k, v string) string { return styleDim.Render(fmt.Sprintf("%-9s", k)) + " " + v + "\n" }
	var b strings.Builder
	if s, ok := c.siteOf(cert); ok {
		hsts := ""
		if s.HSTS {
			hsts = ", HSTS"
		}
		b.WriteString(row("Site", s.Domain+hsts))
	} else {
		b.WriteString(row("Site", styleDim.Render("no site uses it")))
	}
	b.WriteString(row("Status", cert.Valid))
	if cert.DNS {
		b.WriteString(row("Renewal", fmt.Sprintf("by hand (w) from %d days on: DNS validation needs new TXT records", certs.DNSDueDays)))
	}
	b.WriteString(row("File", cert.Path))
	return b.String()
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
