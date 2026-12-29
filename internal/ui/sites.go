package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/docker"
	lg "tuimgmt/internal/logs"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/validate"
)

type screenMode int

const (
	modeList screenMode = iota
	modeForm
	modeConfirm
	modeBusy
)

type sitesLoadedMsg struct {
	list   []sites.Site
	status map[string][]supervisor.Status
	php    []string
	certs  []certs.Cert
	err    error
}

var (
	kNew     = key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new"))
	kToggle  = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "enable/disable"))
	kDelete  = key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "delete"))
	kRefresh = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh"))
	kHTTPS   = key.NewBinding(key.WithKeys("h"), key.WithHelp("h", "HTTPS"))
	kEdit    = key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "change"))
	kLimits  = key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "limits"))
	kAttach  = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "add database/Redis"))
	kAuth    = key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "password"))
	kSitePHP = key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "PHP version"))
	kSiteLog = key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "access log"))
	kSiteErr = key.NewBinding(key.WithKeys("L"), key.WithHelp("L", "error log"))
	kMove    = key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "select"))
)

type sitesScreen struct {
	all            []sites.Site
	filter         listFilter
	deps           Deps
	list           []sites.Site
	status         map[string][]supervisor.Status
	php            []string
	certs          []certs.Cert
	loadErr        error
	loaded         bool
	cursor, offset int

	mode   screenMode
	form   *form
	target sites.Site
	busy   string
	msg    string
	msgErr bool
	logs   []string

	bk           *siteBackups // backups view of one site
	tk           *siteTasks   // scheduled tasks view of one site
	restoreStamp string
}

func newSitesScreen(deps Deps) *sitesScreen { return &sitesScreen{deps: deps} }

func (s *sitesScreen) Title() string { return "Sites" }
func (s *sitesScreen) Init() tea.Cmd { return s.load() }
func (s *sitesScreen) CapturesInput() bool {
	return s.mode == modeForm || s.mode == modeConfirm || s.filter.typing
}
func (s *sitesScreen) InSubView() bool {
	return s.mode == modeList && (s.bk != nil || s.tk != nil || s.filter.active())
}

func (s *sitesScreen) applyFilter() {
	s.list = keep(s.all, func(x sites.Site) bool {
		return s.filter.match(x.Domain, strings.Join(x.Aliases, " "), x.User, string(x.Type))
	})
	s.cursor = max(0, min(s.cursor, len(s.list)-1))
}

func (s *sitesScreen) Keys() []key.Binding {
	if s.filter.typing {
		return []key.Binding{kFilterIn}
	}
	switch s.mode {
	case modeForm, modeConfirm:
		return formKeys
	case modeBusy:
		return dnsKeys(s.deps.DNS)
	}
	if s.bk != nil {
		return []key.Binding{kMove, kBackupNow, kRestFiles, kRestDB, kRestTo, kBack}
	}
	if s.tk != nil {
		if _, ok := s.tk.cronJob(); ok {
			return []key.Binding{kMove, kTaskNew, kTaskCron, kBack}
		}
		return []key.Binding{kMove, kTaskNew, kTaskEdit, kTaskRun, kTaskLog, kTaskOnOff, kTaskDel, kBack}
	}
	// Most used first (the status bar shows those that fit), and only what
	// the selected site can do.
	site, ok := s.selected()
	ks := []key.Binding{kMove}
	if !ok {
		return append(ks, kNew, kListFilter, kRefresh)
	}
	if site.Managed {
		ks = append(ks, kEdit, kHTTPS)
	}
	toggle := "disable"
	if !site.Enabled {
		toggle = "enable"
	}
	ks = append(ks, withDesc(kToggle, toggle), kNew, kSiteLog, kSiteErr)
	if site.Managed {
		if site.Type == sites.PHP && s.otherPHP(site) {
			ks = append(ks, kSitePHP)
		}
		if site.Type != sites.Static && site.HasFiles() {
			ks = append(ks, kAttach)
		}
		ks = append(ks, kAuth, kLimits, kNginx)
		if site.HasFiles() {
			ks = append(ks, kBackups, kTasks)
		}
	}
	ks = append(ks, kListFilter)
	if site.Managed {
		ks = append(ks, kDelete)
	}
	return append(ks, kRefresh)
}

// otherPHP tells whether another PHP version than the site's is installed.
func (s *sitesScreen) otherPHP(site sites.Site) bool {
	for _, v := range s.php {
		if v != site.PHPVersion {
			return true
		}
	}
	return false
}

func (s *sitesScreen) Selection() string {
	if site, ok := s.selected(); ok {
		return site.Domain
	}
	return ""
}

func (s *sitesScreen) load() tea.Cmd {
	d := s.deps
	return func() tea.Msg {
		sm, sup := d.managers(nil)
		list, err := sm.List()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, _ := sup.Status(ctx)
		cs, _ := sm.Certs.List(ctx)
		return sitesLoadedMsg{list: list, status: st, php: sm.PHPVersions(), certs: cs, err: err}
	}
}

func (s *sitesScreen) selected() (sites.Site, bool) {
	if s.cursor < 0 || s.cursor >= len(s.list) {
		return sites.Site{}, false
	}
	return s.list[s.cursor], true
}

func (s *sitesScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case sitesLoadedMsg:
		s.all, s.status, s.php, s.certs, s.loadErr, s.loaded = msg.list, msg.status, msg.php, msg.certs, msg.err, true
		s.applyFilter()
		s.cursor = max(0, min(s.cursor, len(s.list)-1))
	case dataChangedMsg:
		return s, s.load()
	case dnsTickMsg:
		if msg.owner == "sites" && s.mode == modeBusy {
			return s, dnsTick("sites")
		}
	case opMsg:
		if msg.owner != "sites" {
			return s, nil
		}
		s.mode, s.logs, s.msgErr = modeList, msg.logs, msg.err != nil
		if msg.err != nil {
			s.msg = msg.title + ": " + msg.err.Error()
		} else {
			s.msg = msg.title + ": done"
		}
		s.reloadBackups()
		s.reloadTasks()
		return s, func() tea.Msg { return dataChangedMsg{} }
	case siteCustomMsg:
		return s, s.customDone(msg)
	case tea.KeyMsg:
		return s, s.key(msg)
	}
	return s, nil
}

func (s *sitesScreen) key(msg tea.KeyMsg) tea.Cmd {
	if s.mode == modeList && s.bk == nil && s.tk == nil {
		if h, ch, cmd := s.filter.key(msg); h {
			if ch {
				s.applyFilter()
			}
			return cmd
		}
	}
	switch s.mode {
	case modeForm:
		act, cmd := s.form.Update(msg)
		switch act {
		case formCancel:
			s.mode = modeList
		case formSubmit:
			if s.form.title == "New site" {
				return s.submitNew()
			}
			if strings.HasPrefix(s.form.title, "Change ") {
				return s.submitEdit()
			}
			if strings.HasPrefix(s.form.title, "Restore ") {
				return s.submitRestore()
			}
			if strings.HasPrefix(s.form.title, "Limits of ") {
				site, f := s.target, s.form
				up, err1 := atoiOrZero(f.val("upload"))
				mem := 0
				var err2 error
				if site.Type == sites.PHP {
					mem, err2 = atoiOrZero(f.val("memory"))
				}
				rate := 0
				var err3 error
				if site.HasFiles() {
					rate, err3 = atoiOrZero(f.val("rate"))
				}
				if err1 != nil || err2 != nil || err3 != nil {
					f.err = "numbers only, or empty for the default"
					return nil
				}
				return s.start("limits of "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
					return sm.SetLimits(ctx, site, up, mem, rate)
				})
			}
			if s.tk != nil && strings.HasPrefix(s.form.title, "Delete task ") {
				return s.submitDeleteTask()
			}
			if s.tk != nil && strings.HasPrefix(s.form.title, "Move cron job ") {
				return s.submitAdopt()
			}
			if strings.HasPrefix(s.form.title, "Task for ") {
				return s.submitTask()
			}
			if strings.HasPrefix(s.form.title, "Add to ") {
				site, what := s.target, s.form.val("what")
				kind := map[string]string{"MariaDB": "mariadb", "MySQL": "mariadb", "PostgreSQL": "postgres", "Redis": "redis"}[what]
				return s.start(what+" for "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
					_, err := sm.Attach(ctx, site, kind)
					return err
				})
			}
			if strings.HasPrefix(s.form.title, "Password protection of ") {
				return s.submitAuth()
			}
			if strings.HasPrefix(s.form.title, "PHP version of ") {
				site, v := s.target, s.form.val("version")
				return s.start("PHP "+v+" for "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
					return sm.SetPHPVersion(ctx, site, v)
				})
			}
			return s.submitHTTPS()
		}
		return cmd
	case modeConfirm:
		act, cmd := s.form.Update(msg)
		switch act {
		case formCancel:
			s.mode = modeList
		case formSubmit:
			return s.submitDelete()
		}
		return cmd
	case modeBusy:
		dnsKey(s.deps.DNS, msg.String())
		return nil
	}
	if s.bk != nil {
		return s.backupsKey(msg.String())
	}
	if s.tk != nil {
		return s.tasksKey(msg.String())
	}
	switch msg.String() {
	case "up", "k":
		s.cursor = max(0, s.cursor-1)
	case "down", "j":
		s.cursor = max(0, min(len(s.list)-1, s.cursor+1))
	case "r":
		return s.load()
	case "n":
		s.openNew()
	case "p":
		if site, ok := s.selected(); ok {
			if !site.Managed || site.Type != sites.PHP {
				s.msg, s.msgErr, s.logs = site.Domain+" isn't a PHP site", true, nil
				return nil
			}
			var others []string
			for _, v := range s.php {
				if v != site.PHPVersion {
					others = append(others, v)
				}
			}
			if len(others) == 0 {
				s.msg, s.msgErr, s.logs = "no other PHP version is installed (Settings, i)", true, nil
				return nil
			}
			f := newForm("PHP version of "+site.Domain, "Switch")
			f.intro = "Now PHP " + site.PHPVersion + ". The site's pool moves to the other PHP-FPM; it is down for a moment."
			f.choice("version", "Version", others, 0, "")
			s.form, s.target, s.mode = f, site, modeForm
		}
	case "a":
		site, ok := s.selected()
		if !ok {
			return nil
		}
		if !site.Managed || site.Type == sites.Static || !site.HasFiles() {
			s.msg, s.msgErr, s.logs = "only proxy and PHP sites made by tuimgmt get a database or Redis", true, nil
			return nil
		}
		var opts []string
		if site.DB == "" && site.PG == "" {
			if n := sqlName(s.deps.Files, ""); n != "" {
				opts = append(opts, n)
			}
			if s.deps.Files.Exists(postgres.Marker) {
				opts = append(opts, "PostgreSQL")
			}
		}
		if site.Redis == "" && s.deps.Files.Exists(redis.Binary) {
			opts = append(opts, "Redis")
		}
		if len(opts) == 0 {
			s.msg, s.msgErr, s.logs = "nothing to add (PostgreSQL and Redis are installed in Settings)", true, nil
			return nil
		}
		f := newForm("Add to "+site.Domain, "Add")
		f.intro = "Makes it for the site and appends its URL to " + site.EnvFile() + "; a running app restarts to read it."
		f.choice("what", "Add", opts, 0, "")
		s.form, s.target, s.mode = f, site, modeForm
	case "u":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain, true, nil
				return nil
			}
			s.openAuth(site)
		}
	case "c":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain, true, nil
				return nil
			}
			s.openEdit(site)
		}
	case "b":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain, true, nil
				return nil
			}
			if !site.HasFiles() {
				s.msg, s.msgErr, s.logs = site.Domain+" is a redirect: no folder for backups", true, nil
				return nil
			}
			s.bk, s.msg = &siteBackups{site: site}, ""
			s.reloadBackups()
		}
	case "t":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain, true, nil
				return nil
			}
			if !site.HasFiles() {
				s.msg, s.msgErr, s.logs = site.Domain+" is a redirect: no folder for scheduled tasks", true, nil
				return nil
			}
			s.tk, s.msg = &siteTasks{site: site}, ""
			s.reloadTasks()
		}
	case "x":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain, true, nil
				return nil
			}
			return s.editCustom(site)
		}
	case "m":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain, true, nil
				return nil
			}
			f := newForm("Limits of "+site.Domain, "Save")
			f.intro = "Empty: the default (uploads 64 MB; PHP memory as in php.ini; any number of requests)."
			f.text("upload", "Upload (MB)", zeroEmpty(site.UploadMB), "largest request body nginx (and PHP) accept")
			if site.Type == sites.PHP {
				f.text("memory", "PHP memory (MB)", zeroEmpty(site.MemoryMB), "memory_limit of the site's pool")
			}
			if site.HasFiles() {
				f.text("rate", "Requests/second", zeroEmpty(site.Rate), "per address, e.g. 10")
				f.intro += " Leave requests/second empty behind a CDN, unless nginx's real_ip is set up: its visitors would share one limit."
			}
			s.form, s.target, s.mode = f, site, modeForm
		}
	case "l", "L":
		if site, ok := s.selected(); ok {
			kind := "access"
			if msg.String() == "L" {
				kind = "error"
			}
			path := "/var/log/nginx/" + site.Domain + "." + kind + ".log"
			return func() tea.Msg { return openLogMsg{path: path, title: site.Domain + " " + kind} }
		}
	case "e":
		if site, ok := s.selected(); ok {
			verb := "enable"
			if site.Enabled {
				verb = "disable"
			}
			return s.start(verb+" "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
				return sm.SetEnabled(ctx, site, !site.Enabled)
			})
		}
	case "h":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain+"; use certbot by hand", true, nil
				return nil
			}
			s.openHTTPS(site)
		}
	case "d":
		if site, ok := s.selected(); ok {
			if !site.Managed {
				s.msg, s.msgErr, s.logs = "tuimgmt didn't make "+site.Domain+"; remove it by hand ("+site.Conf+")", true, nil
				return nil
			}
			s.openDelete(site)
		}
	}
	return nil
}

func (s *sitesScreen) start(title string, fn func(context.Context, *sites.Manager, *supervisor.Manager) error) tea.Cmd {
	s.mode, s.busy, s.msg = modeBusy, title, ""
	return tea.Batch(runOp(s.deps, "sites", title, fn), dnsTick("sites"))
}

func (s *sitesScreen) openNew() {
	sm, _ := s.deps.managers(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	port, _ := sm.FreePort(ctx)
	cancel()
	types := []string{string(sites.Proxy), string(sites.Static)}
	if len(s.php) > 0 {
		types = append(types, string(sites.PHP))
	}
	types = append(types, string(sites.Redirect))
	f := newForm("New site", "Create")
	f.intro = "The site goes to /home/<user>/htdocs/<domain>/. A reverse proxy passes the requests to your app on 127.0.0.1:<port>; Supervisor runs the app."
	f.text("domain", "Domain", "", "e.g. shop.example.com")
	f.text("aliases", "More domains", "", "comma-separated, e.g. www.shop.example.com")
	typ := f.choice("type", "Type", types, 0, "proxy: your app · static: files in public/ · php: PHP-FPM · redirect: to another address")
	isProxy := func() bool { return typ.options[typ.sel] == string(sites.Proxy) }
	isRedirect := func() bool { return typ.options[typ.sel] == string(sites.Redirect) }
	hasFiles := func() bool { return !isRedirect() }
	f.text("target", "Redirect to", "", "e.g. https://new.example.com; the requested path is appended").show = isRedirect
	f.check("droppath", "Drop the path", false, "every page goes to the target itself").show = isRedirect
	f.check("temporary", "Temporary", false, "302 instead of 301 (browsers don't remember it)").show = isRedirect
	f.text("user", "Linux user", "", "empty: made from the domain; a new user gets no login shell").show = hasFiles
	f.text("port", "App port", strconv.Itoa(port), "the app gets it as PORT and must listen on 127.0.0.1").show = isProxy
	f.text("static", "Static path", "", "optional: URL path served from public/ without the app, e.g. /static/").show = isProxy
	app := f.check("app", "Create the app", true, "a Supervisor program for the binary in app/")
	app.show = isProxy
	withApp := func() bool { return isProxy() && app.on }
	kinds := []string{"Rust binary", "Node.js"}
	if s.deps.Files.Exists(docker.Binary) {
		kinds = append(kinds, kindDocker)
	}
	kind := f.choice("kind", "App", kinds, 0, "Node.js: node runs a script in app/ (nodejs is installed if needed); Docker: a container with the host's network")
	kind.show = withApp
	isDocker := func() bool { return withApp() && kind.options[kind.sel] == kindDocker }
	f.text("binary", "File name", "", "in app/; empty: the user name (Rust) or server.js (Node)").show = func() bool { return withApp() && !isDocker() }
	f.text("image", "Image", "", "e.g. ki:latest; deploy it later with docker save … | tuimgmt app deploy <app> -").show = isDocker
	f.text("health", "Health check", "/", "path that must answer below 500 after a deploy").show = withApp
	notStatic := func() bool { return typ.options[typ.sel] != string(sites.Static) && !isRedirect() }
	dbs := []string{"none"}
	if n := sqlName(s.deps.Files, ""); n != "" {
		dbs = append(dbs, n)
	}
	if s.deps.Files.Exists(postgres.Marker) {
		dbs = append(dbs, "PostgreSQL")
	}
	if len(dbs) > 1 {
		f.choice("db", "Database", dbs, 0, "a database + user named after the domain; DATABASE_URL goes into .env").show = notStatic
	}
	if s.deps.Files.Exists(redis.Binary) {
		f.check("redis", "Redis", false, "a Redis user for keys <name>:*; REDIS_URL and REDIS_PREFIX go into .env").show = notStatic
	}
	https := f.check("https", "HTTPS", false, "get a Let's Encrypt certificate right away (the DNS must point here, or DNS validation)")
	validationFields(f, false, func() bool { return https.on })
	perDomainField(f, false, func() bool { return https.on && f.val("aliases") != "" })
	if len(s.php) > 0 {
		f.choice("php", "PHP version", s.php, len(s.php)-1, "").show = func() bool { return typ.options[typ.sel] == string(sites.PHP) }
	}
	s.form, s.mode = f, modeForm
}

// splitNames splits "a.ch, b.ch c.ch" into lower-case names.
func splitNames(v string) []string {
	return strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return r == ',' || r == ' ' })
}

const kindDocker = "Docker image"

func (s *sitesScreen) submitNew() tea.Cmd {
	f := s.form
	site := sites.Site{
		Domain:  strings.ToLower(f.val("domain")),
		Aliases: splitNames(f.val("aliases")),
		User:    f.val("user"),
		Type:    sites.Type(f.val("type")),
	}
	if site.Type == sites.Redirect {
		t, err := sites.NormTarget(f.val("target"))
		if err != nil {
			f.err = err.Error()
			return nil
		}
		site.User, site.Target, site.DropPath, site.Temporary = "", t, f.on("droppath"), f.on("temporary")
	} else if site.User == "" && site.Domain != "" {
		site.User = validate.UserFromDomain(site.Domain)
	}
	dyn := site.Type != sites.Static && site.Type != sites.Redirect
	db := ""
	if f.has("db") {
		db = f.val("db")
	}
	opts := sites.CreateOptions{DB: dyn && (db == "MariaDB" || db == "MySQL"), PG: dyn && db == "PostgreSQL",
		Redis: dyn && f.has("redis") && f.on("redis"), HTTPS: f.on("https"), TLS: httpsOptions(f)}
	switch site.Type {
	case sites.Proxy:
		p, err := strconv.Atoi(f.val("port"))
		if err != nil {
			f.err = "port must be a number"
			return nil
		}
		site.Port, site.StaticPath = p, f.val("static")
		opts.App, opts.Binary, opts.Health = f.on("app"), f.val("binary"), f.val("health")
		opts.Node = opts.App && f.val("kind") == "Node.js"
		if opts.App && f.val("kind") == kindDocker {
			opts.Binary, opts.Docker = "", f.val("image")
			if opts.Docker == "" {
				f.err = "image: e.g. ki:latest"
				return nil
			}
		}
	case sites.PHP:
		site.PHPVersion = f.val("php")
	}
	if err := site.Validate(); err != nil {
		f.err = err.Error()
		return nil
	}
	for _, e := range s.all {
		for _, n := range site.Names() {
			for _, en := range e.Names() {
				if n == en {
					f.err = n + " is already used by the site " + e.Domain
					return nil
				}
			}
		}
	}
	return s.start("create "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		return sm.Create(ctx, site, opts)
	})
}

func (s *sitesScreen) openHTTPS(site sites.Site) {
	if site.HTTPS {
		f := newForm("HTTPS of "+site.Domain, "Apply")
		f.intro = "Get the certificate again (e.g. after the domains changed), or go back to HTTP only."
		f.choice("action", "Action", []string{"renew certificate", "turn HTTPS off"}, 0, "")
		f.check("hsts", "HSTS", site.HSTS, "browsers then use only HTTPS for a year")
		validationFields(f, s.usesDNS(site), func() bool { return true })
		if len(site.Aliases) > 0 || site.CertPerName {
			perDomainField(f, site.CertPerName, func() bool { return true })
		}
		f.check("delcert", "Delete certificate", true, "when turning HTTPS off")
		s.form, s.target, s.mode = f, site, modeForm
		return
	}
	f := newForm("HTTPS for "+site.Domain, "Request")
	f.intro = "Let's Encrypt checks over HTTP that these domains point to this server: " + strings.Join(site.Names(), ", ") + ". Then HTTP redirects to HTTPS; certbot renews the certificate by itself. With DNS validation you create DNS records instead."
	httpsFields(f, false)
	if len(site.Aliases) > 0 {
		perDomainField(f, site.CertPerName, func() bool { return true })
	}
	s.form, s.target, s.mode = f, site, modeForm
}

// usesDNS tells whether the site's certificate has DNS validation.
func (s *sitesScreen) usesDNS(site sites.Site) bool {
	c, ok := certs.Lookup(s.certs, site.Domain)
	return ok && c.DNS
}

func (s *sitesScreen) submitHTTPS() tea.Cmd {
	site, f := s.target, s.form
	o := httpsOptions(f)
	if site.HTTPS && f.val("action") == "turn HTTPS off" {
		del := f.on("delcert")
		return s.start("HTTPS off for "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.DisableHTTPS(ctx, site, del)
		})
	}
	return s.start("HTTPS for "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		return sm.EnableHTTPS(ctx, site, o)
	})
}

func (s *sitesScreen) openDelete(site sites.Site) {
	f := newForm("Delete "+site.Domain, "Delete")
	f.intro = "Removes the nginx config, the app (Supervisor program), the PHP pool and the certificate of the site."
	if site.HasFiles() {
		f.check("files", "Delete the files", false, site.Dir())
		f.check("user", "Delete the user", false, "the Linux user "+site.User+" with its whole home, if no other site uses it")
	}
	var drop []string
	if site.DB != "" {
		drop = append(drop, "the "+sqlName(s.deps.Files, "MariaDB")+" database "+site.DB+" with its user")
	}
	if site.PG != "" {
		drop = append(drop, "the PostgreSQL database "+site.PG+" with its role")
	}
	if site.Redis != "" {
		drop = append(drop, "the Redis user "+site.Redis+" with its keys")
	}
	if len(drop) > 0 {
		f.check("db", "Drop the data", false, strings.Join(drop, "; "))
	}
	f.text("confirm", "Type the domain", "", "to confirm: "+site.Domain)
	s.form, s.target, s.mode = f, site, modeConfirm
}

func (s *sitesScreen) submitDelete() tea.Cmd {
	site, f := s.target, s.form
	if f.val("confirm") != site.Domain {
		f.err = "type " + site.Domain + " to confirm"
		return nil
	}
	o := sites.DeleteOptions{Files: f.has("files") && f.on("files"), User: f.has("user") && f.on("user"), DB: f.has("db") && f.on("db")}
	return s.start("delete "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		return sm.Delete(ctx, site, o)
	})
}

func (s *sitesScreen) appState(site sites.Site) string {
	if site.Type != sites.Proxy {
		return ""
	}
	if st := s.status[site.ProgramName()]; len(st) > 0 {
		return st[0].State
	}
	return ""
}

func (s *sitesScreen) View(width, height int) string {
	switch s.mode {
	case modeForm, modeConfirm:
		return s.form.View(width)
	case modeBusy:
		if v := dnsView(s.deps.DNS, width); v != "" {
			return styleSection.Render("Sites: "+s.busy) + "\n\n" + v
		}
		return styleSection.Render("Sites") + "\n\n" + styleWarn.Render(s.busy+" …")
	}
	if s.bk != nil {
		return s.backupsView(width, height)
	}
	if s.tk != nil {
		return s.tasksView(width, height)
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Sites") + "\n")
	if !s.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	if s.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("Can't read the nginx sites: "+s.loadErr.Error(), width)) + "\n")
	}
	if fl := s.filter.line(width, len(s.list), len(s.all)); fl != "" {
		b.WriteString(fl + "\n")
	}
	if len(s.all) == 0 {
		b.WriteString("\nNo sites yet. Press " + styleBold.Render("n") + " to create one.\n")
		b.WriteString(resultView(s.msg, s.msgErr, s.logs, width))
		return b.String()
	}
	if len(s.list) == 0 {
		return b.String() + styleDim.Render("nothing matches")
	}
	rows := make([][]string, len(s.list))
	for i, site := range s.list {
		on := styleOK.Render("on")
		if !site.Enabled {
			on = styleDim.Render("off")
		}
		typ, target := string(site.Type), ""
		switch site.Type {
		case sites.Proxy:
			target = fmt.Sprintf(":%d ", site.Port) + stateStyle(s.appState(site))
		case sites.PHP:
			target = "PHP " + site.PHPVersion
		case sites.Redirect:
			target = "→ " + site.Target
		}
		if !site.Managed {
			typ = styleDim.Render("unmanaged")
		}
		tls := styleDim.Render("–")
		if site.HTTPS {
			tls = styleWarn.Render("?")
			first := true
			left := 0 // of the one that expires first
			for _, n := range site.CertNames() {
				if c, ok := certs.Lookup(s.certs, n); ok {
					if d := c.DaysLeft(time.Now()); first || d < left {
						first, left = false, d
					}
				}
			}
			if !first {
				tls = daysStyle(left)
			}
			if len(site.NoCert) > 0 {
				tls = styleWarn.Render("partly")
			}
		}
		rows[i] = []string{site.Domain, on, tls, typ, site.User, target}
	}
	result := resultView(s.msg, s.msgErr, s.logs, width)
	detail := s.detailView(width)
	tableH := max(3, height-1-countLines(detail)-countLines(result)-1)
	b.WriteString(table([]column{{"DOMAIN", 0}, {"ON", 3}, {"HTTPS", 7}, {"TYPE", 9}, {"USER", 10}, {"APP / PHP", 15}}, rows, s.cursor, &s.offset, width, min(tableH, len(rows)+1)))
	b.WriteString("\n" + detail + result)
	return b.String()
}

func (s *sitesScreen) detailView(width int) string {
	site, ok := s.selected()
	if !ok {
		return ""
	}
	row := func(k, v string) string { return styleDim.Render(fmt.Sprintf("%-9s", k)) + " " + v + "\n" }
	var b strings.Builder
	if len(site.Aliases) > 0 {
		b.WriteString(row("Domains", strings.Join(site.Names(), " ")))
	}
	if !site.Managed {
		b.WriteString(row("Config", site.Conf))
		b.WriteString(styleDim.Render(wrap("Not made by tuimgmt: it can be switched on and off, but not changed or deleted here.", width)) + "\n")
		return b.String()
	}
	if site.HasFiles() {
		b.WriteString(row("Folder", site.Dir()))
	} else {
		b.WriteString(row("Target", fmt.Sprintf("%d → %s", site.RedirectCode(), strings.ReplaceAll(site.RedirectURL(), "$request_uri", "<path>"))))
	}
	if site.HTTPS {
		hsts := ""
		if site.HSTS {
			hsts = ", HSTS"
		}
		what := "certificate " + site.Domain
		if site.CertPerName {
			what = "one certificate per domain"
		}
		if len(site.NoCert) > 0 {
			b.WriteString(row("HTTP only", styleWarn.Render(strings.Join(site.NoCert, " "))+styleDim.Render(" (no certificate; h tries again)")))
		}
		b.WriteString(row("HTTPS", what+hsts+styleDim.Render(" (h to renew or turn off)")))
	} else {
		b.WriteString(row("HTTPS", styleDim.Render("off (h to get a certificate)")))
	}
	if site.Type == sites.Proxy {
		b.WriteString(row("App", fmt.Sprintf("127.0.0.1:%d, program %s (see Apps)", site.Port, site.ProgramName())))
		if site.StaticPath != "" {
			b.WriteString(row("Static", site.StaticPath+" → public/"))
		}
	}
	if site.Canonical != "" {
		b.WriteString(row("Redirect", "other names → "+site.Canonical))
	}
	if site.DB != "" {
		b.WriteString(row("Database", site.DB+" (user "+site.DB+"@localhost, DATABASE_URL in .env)"))
	}
	if site.PG != "" {
		b.WriteString(row("Postgres", site.PG+" (role "+site.PG+", DATABASE_URL in .env)"))
	}
	if site.Redis != "" {
		b.WriteString(row("Redis", "user "+site.Redis+", keys "+site.Redis+":* (REDIS_URL, REDIS_PREFIX in .env)"))
	}
	if site.Rate > 0 {
		b.WriteString(row("Limit", fmt.Sprintf("%d requests/second from one address", site.Rate)+styleDim.Render(" (m to change)")))
	}
	if site.Auth {
		b.WriteString(row("Password", "on, HTTP basic auth"+styleDim.Render(" (u to change)")))
	}
	if len(site.Allow) > 0 {
		how := "only from "
		if site.Auth {
			how = "without password from "
		}
		b.WriteString(row("Access", how+strings.Join(site.Allow, " ")+styleDim.Render(" (c to change)")))
	}
	b.WriteString(row("Logs", "/var/log/nginx/"+site.Domain+".{access,error}.log"))
	return b.String()
}

// openAuth: add a user or change its password, take one off, or turn the
// protection off.
func (s *sitesScreen) openAuth(site sites.Site) {
	us, _ := (&sites.Manager{F: s.deps.Files}).AuthUsers(site)
	f := newForm("Password protection of "+site.Domain, "Apply")
	f.intro = "Browsers ask for a user and password before anything of the site is shown (HTTP basic auth; use it with HTTPS). Certificate checks still get through."
	if len(us) > 0 {
		f.intro += " Users: " + lg.Clean(strings.Join(us, ", ")) + "."
	}
	acts := []string{"set a password"}
	if len(us) > 0 {
		acts = append(acts, "remove a user", "turn off")
	}
	act := f.choice("action", "Action", acts, 0, "set: adds the user or gives it a new password")
	f.text("user", "User", "", "letters, digits, . _ @ -").show = func() bool { return act.options[act.sel] != "turn off" }
	f.text("password", "Password", "", "empty: generate one (shown once)").show = func() bool { return act.options[act.sel] == "set a password" }
	f.get("password").input.EchoMode = textinput.EchoPassword
	s.form, s.target, s.mode = f, site, modeForm
}

func (s *sitesScreen) submitAuth() tea.Cmd {
	site, f := s.target, s.form
	act, user := f.val("action"), f.val("user")
	if act == "turn off" {
		return s.start("password protection of "+site.Domain+" off", func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.AuthOff(ctx, site)
		})
	}
	if err := sites.ValidAuthUser(user); err != nil {
		f.err = err.Error()
		return nil
	}
	if act == "remove a user" {
		return s.start("remove "+user+" from "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			return sm.RemoveAuthUser(ctx, site, user)
		})
	}
	pw, shown := f.get("password").input.Value(), false
	if pw == "" {
		pw, shown = mariadb.Password(), true
	}
	return s.start("password of "+user+" for "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		err := sm.SetAuthUser(ctx, site, user, pw)
		if err == nil && shown && sm.Log != nil {
			sm.Log(notePrefix + "Password of " + user + ": " + pw + "  (shown only now)")
		}
		return err
	})
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimRight(s, "\n"), "\n") + 1
}

func zeroEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func atoiOrZero(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	return strconv.Atoi(v)
}

// redirectChoices: no redirect, or one of the names.
func redirectChoices(names []string) []string { return append([]string{"no redirect"}, names...) }

func (s *sitesScreen) openEdit(site sites.Site) {
	f := newForm("Change "+site.Domain, "Save")
	f.intro = "Domain, user and type stay. With HTTPS, new names get a certificate too (their DNS must point here)."
	f.text("aliases", "More domains", strings.Join(site.Aliases, ", "), "comma-separated, e.g. www."+site.Domain)
	opts := redirectChoices(site.Names())
	f.choice("redirect", "Redirect to", opts, max(0, slices.Index(opts, site.Canonical)), "the other names answer 301 to this one (www ↔ non-www); names you add can be picked after saving")
	if site.Type == sites.Proxy {
		f.text("port", "App port", strconv.Itoa(site.Port), "the app is restarted with the new PORT")
		f.text("static", "Static path", site.StaticPath, "URL path served from public/, e.g. /static/; empty: none")
	}
	if site.Type == sites.Redirect {
		f.text("target", "Redirect to", site.Target, "")
		f.check("droppath", "Drop the path", site.DropPath, "every page goes to the target itself")
		f.check("temporary", "Temporary", site.Temporary, "302 instead of 301")
	}
	f.text("allow", "Allowed IPs", strings.Join(site.Allow, ", "), "only these addresses/networks may open the site; with a password (u) they skip it; empty: everyone. Behind a proxy like Cloudflare nginx sees the proxy's address")
	if site.HTTPS {
		f.check("skipdns", "Skip DNS check", false, "if the server is behind NAT or a proxy like Cloudflare").show = func() bool { return !s.usesDNS(site) }
	}
	s.form, s.target, s.mode = f, site, modeForm
}

func (s *sitesScreen) submitEdit() tea.Cmd {
	old, f := s.target, s.form
	ns := old
	ns.Aliases = splitNames(f.val("aliases"))
	ns.Canonical = ""
	if r := f.val("redirect"); r != "no redirect" {
		ns.Canonical = r
	}
	if ns.Canonical != "" && !slices.Contains(ns.Names(), ns.Canonical) {
		ns.Canonical = "" // the name was removed from the list
	}
	skip := false
	if old.Type == sites.Proxy {
		p, err := strconv.Atoi(f.val("port"))
		if err != nil {
			f.err = "port: a number"
			return nil
		}
		ns.Port, ns.StaticPath = p, f.val("static")
	}
	if old.HTTPS {
		skip = f.on("skipdns")
	}
	if old.Type == sites.Redirect {
		t, err := sites.NormTarget(f.val("target"))
		if err != nil {
			f.err = err.Error()
			return nil
		}
		ns.Target, ns.DropPath, ns.Temporary = t, f.on("droppath"), f.on("temporary")
	}
	allow, err := sites.ParseAllow(f.val("allow"))
	if err != nil {
		f.err = err.Error()
		return nil
	}
	ns.Allow = allow
	if err := ns.Validate(); err != nil {
		f.err = err.Error()
		return nil
	}
	return s.start("change "+old.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		return sm.Edit(ctx, old, ns, skip)
	})
}
