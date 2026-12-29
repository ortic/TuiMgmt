package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/postgres"
	"tuimgmt/internal/redis"
	"tuimgmt/internal/runcloud"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
)

// managers builds the site and app managers for the CLI.
// baseRunner runs commands for real; while a RunCloud import is staged
// (RunCloud serves, nginx isn't installed yet) it is the import's
// StageRunner, so site changes test their nginx config with the unpacked
// binary instead of failing on a missing nginx.
func baseRunner(f sys.Files, logf func(string)) sys.Runner {
	if runcloud.LoadState(f).Phase == runcloud.PhaseStaged {
		return runcloud.StageRunner{Runner: sys.ExecRunner{}, Nginx: runcloud.NginxBin, Log: logf}
	}
	return sys.ExecRunner{}
}

// dnsPrompt: enter goes on before tuimgmt sees the TXT records.
func dnsPrompt() *certs.DNSPrompt {
	p := &certs.DNSPrompt{}
	p.Shown = func() {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return
		}
		fmt.Println("  (enter: let Let's Encrypt check now; ctrl+c: stop, the records stay good for the next try)")
		go func() {
			if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err == nil {
				p.Continue()
			}
		}()
	}
	return p
}

func managers(dryRun bool) (*sites.Manager, *supervisor.Manager, *sys.DryRunner) {
	paths := sys.DefaultPaths()
	logf := func(l string) { fmt.Println("  " + l) }
	var f sys.Files = sys.NewRealFiles("", paths.BackupDir)
	r := baseRunner(f, logf)
	var d *sys.DryRunner
	if dryRun {
		d = &sys.DryRunner{Inner: r}
		r, f = d, sys.DryFiles{Rec: d}
	}
	sup := supervisor.NewManager(r, f, dryRun)
	sup.Log = logf
	sm := sites.NewManager(r, f, sup)
	sm.Log = logf
	email := ""
	if st, err := bootstrap.LoadState(f, paths.StateFile); err == nil {
		email = st.Email
		sm.PortMin, sm.PortMax = st.Ports()
	}
	sm.Certs = certs.NewManager(r, f, email)
	sm.Certs.Log = logf
	sm.Certs.DNS = dnsPrompt()
	if sm.DB = mariadb.NewIfInstalled(r, f); sm.DB != nil {
		sm.DB.Log = logf
	}
	sm.PG = postgres.NewManager(r, f)
	sm.PG.Log = logf
	sm.Redis = redis.NewManager(r, f)
	sm.Redis.Log = logf
	tm := tasks.NewManager(r, f)
	tm.Log = logf
	sm.Tasks = tm
	return sm, sup, d
}

func audit(dryRun bool, action string, err error) {
	if dryRun {
		return
	}
	res := "ok"
	if err != nil {
		res = "failed: " + err.Error()
	}
	if err := sys.Audit(auditLogPath, action, res); err != nil && !auditWarned {
		auditWarned = true // the change itself goes on
		fmt.Fprintln(os.Stderr, "tuimgmt: can't write the audit log:", err)
	}
}

var (
	auditLogPath = sys.DefaultPaths().AuditLog
	auditWarned  bool
)

func printPlanned(d *sys.DryRunner) {
	if d == nil {
		return
	}
	fmt.Println("Dry run, these changes would be made:")
	for _, p := range d.Planned() {
		fmt.Println("  " + p)
	}
}

func signalCtx() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// runSite is `tuimgmt site list|add|rm|enable|disable`.
func runSite(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tuimgmt site list|add|rm|enable|disable|https|nohttps [flags]\n       tuimgmt site php <domain> <version> | limits <domain> [--upload MB] [--memory MB] [--rate N]\n       tuimgmt site edit <domain> [--aliases a,b] [--redirect-to name|none] [--port N] [--static-path P] [--target URL] [--allow ips|none]\n       tuimgmt site nginx <domain> [--set file|-]   the site's own nginx directives\n       tuimgmt site attach <domain> mariadb|mysql|postgres|redis   a database or Redis user for an existing site\n       tuimgmt site auth <domain> [list | add <user> [--password p|-] | rm <user> | off]   password protection")
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("site "+args[0], flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change, change nothing")
	switch args[0] {
	case "attach":
		pos := parseInterspersed(fs, args[1:])
		sm, _, d := managers(*dryRun)
		if len(pos) != 2 {
			return fmt.Errorf("usage: tuimgmt site attach <domain> %s", strings.Join(sites.Services, "|"))
		}
		st, ok := sm.Get(pos[0])
		if !ok {
			return fmt.Errorf("no site %s", pos[0])
		}
		_, err := sm.Attach(ctx, st, pos[1])
		audit(*dryRun, "site attach "+st.Domain+" "+pos[1], err)
		printPlanned(d)
		if err == nil && !*dryRun {
			fmt.Printf("%s is set up for %s; the values are at the end of %s\n", pos[1], st.Domain, st.EnvFile())
		}
		return err
	case "list":
		_ = fs.Parse(args[1:])
		sm, _, _ := managers(false)
		ss, err := sm.List()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "DOMAIN\tTYPE\tUSER\tPORT\tENABLED\tHTTPS\tMANAGED")
		for _, s := range ss {
			https := strconv.FormatBool(s.HTTPS)
			if s.HTTPS && len(s.NoCert) > 0 {
				https = "partly"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%t\t%s\t%t\n", s.Domain, s.Type, s.User, s.Port, s.Enabled, https, s.Managed)
		}
		return w.Flush()
	case "add":
		var (
			domain  = fs.String("domain", "", "primary domain (required)")
			aliases = fs.String("aliases", "", "more domains, comma-separated")
			user    = fs.String("user", "", "Linux user (default: from the domain)")
			typ     = fs.String("type", "proxy", "proxy, static, php or redirect")
			target  = fs.String("target", "", "redirect: where to, e.g. https://new.example.com (the path is appended)")
			drop    = fs.Bool("drop-path", false, "redirect: don't append the requested path")
			temp    = fs.Bool("temporary", false, "redirect: 302 instead of 301")
			port    = fs.Int("port", 0, "proxy: port of the app (default: next free)")
			static  = fs.String("static-path", "", "proxy: URL path served from public/, e.g. /static/")
			php     = fs.String("php", "", "php: PHP version (default: the newest installed)")
			noApp   = fs.Bool("no-app", false, "proxy: don't create the Supervisor program")
			db      = fs.Bool("db", false, "create a MariaDB/MySQL database + user and put DATABASE_URL into .env")
			pg      = fs.Bool("pg", false, "create a PostgreSQL database + role instead (DATABASE_URL)")
			rds     = fs.Bool("redis", false, "create a Redis user (REDIS_URL, REDIS_PREFIX; keys <prefix>*)")
			https   = fs.Bool("https", false, "get a Let's Encrypt certificate right away")
			hsts    = fs.Bool("hsts", false, "with --https: send HSTS")
			skipDNS = fs.Bool("skip-dns-check", false, "with --https: don't check the DNS records first")
			dnsVal  = fs.Bool("dns", false, "with --https: DNS validation, for a server the internet doesn't reach (shows TXT records to create)")
			perDom  = fs.Bool("per-domain", false, "with --https: a certificate for each domain instead of one for all")
			binary  = fs.String("binary", "", "proxy: file name of the app in app/ (default: the user name; with --node: server.js)")
			node    = fs.Bool("node", false, "proxy: the app is a Node.js script in app/ (installs nodejs if needed)")
			dockerI = fs.String("docker", "", "proxy: the app is this Docker image, e.g. ki:latest (needs: tuimgmt settings docker on)")
			health  = fs.String("health", "", "proxy: health check path for deploys, e.g. /health")
			webRoot = fs.String("web-root", "", "php, static: folder in the site's folder nginx serves (default: public), e.g. dist")
		)
		_ = fs.Parse(args[1:])
		sm, _, d := managers(*dryRun)
		s := sites.Site{Domain: strings.ToLower(*domain), User: *user, Type: sites.Type(*typ), StaticPath: *static, PHPVersion: *php, WebRoot: *webRoot}
		if *aliases != "" {
			for _, a := range strings.Split(*aliases, ",") {
				s.Aliases = append(s.Aliases, strings.ToLower(strings.TrimSpace(a)))
			}
		}
		if s.Type == sites.Redirect {
			t, err := sites.NormTarget(*target)
			if err != nil {
				return err
			}
			s.Target, s.DropPath, s.Temporary = t, *drop, *temp
		} else if s.User == "" {
			s.User = userFromDomain(s.Domain)
		}
		if s.Type == sites.Proxy {
			s.Port = *port
			if s.Port == 0 {
				p, err := sm.FreePort(ctx)
				if err != nil {
					return err
				}
				s.Port = p
			}
		}
		if s.Type == sites.PHP && s.PHPVersion == "" {
			if vs := sm.PHPVersions(); len(vs) > 0 {
				s.PHPVersion = vs[len(vs)-1]
			}
		}
		s, err := sm.WithProgram(s)
		if err != nil {
			return err
		}
		err = sm.Create(ctx, s, sites.CreateOptions{App: !*noApp, Binary: *binary, Node: *node, Docker: *dockerI, Health: *health, DB: *db, PG: *pg, Redis: *rds,
			HTTPS: *https, TLS: sites.HTTPSOptions{HSTS: *hsts, SkipDNS: *skipDNS, DNS: *dnsVal, PerName: perDom}})
		audit(*dryRun, "site add "+s.Domain, err)
		if err != nil {
			return err
		}
		printPlanned(d)
		if !s.HasFiles() {
			fmt.Printf("%s redirects (%d) to %s\n", s.Domain, s.RedirectCode(), strings.ReplaceAll(s.RedirectURL(), "$request_uri", "<path>"))
			return nil
		}
		fmt.Printf("Site %s (%s) is set up in %s\n", s.Domain, s.Type, s.Dir())
		if s.Type == sites.Proxy && *dockerI != "" && !*noApp {
			fmt.Printf("The container gets PORT=%d and %s, and uses the host's network (databases on 127.0.0.1).\n", s.Port, s.EnvFile())
			fmt.Printf("Deploy the image: docker save %s | ssh <server> sudo tuimgmt app deploy %s -   (or a file, an image built on the server, or one to pull)\n", *dockerI, s.ProgramName())
		} else if s.Type == sites.Proxy && *node {
			fmt.Printf("The app gets PORT=%d. Put it into %s, then: tuimgmt app start %s\n", s.Port, s.AppDir(), s.ProgramName())
		} else if s.Type == sites.Proxy {
			fmt.Printf("The app gets PORT=%d. Deploy it with: tuimgmt app deploy %s <binary>\n", s.Port, s.ProgramName())
		}
		return nil
	case "edit":
		aliases := fs.String("aliases", "\x00", "the other names, comma-separated (\"\" for none)")
		redirect := fs.String("redirect-to", "\x00", "the name the others redirect to; none: no redirect")
		port := fs.Int("port", 0, "proxy: new app port")
		static := fs.String("static-path", "\x00", "proxy: URL path served from public/ (\"\" for none)")
		skipDNS := fs.Bool("skip-dns-check", false, "https: don't check that new names point here")
		target := fs.String("target", "", "redirect: new target")
		drop := fs.String("drop-path", "", "redirect: yes: don't append the requested path; no: append it")
		temp := fs.String("temporary", "", "redirect: yes: 302; no: 301")
		allow := fs.String("allow", "\x00", "only these IPs/networks, comma-separated (with a password: these without it); none: everyone")
		pos := parseInterspersed(fs, args[1:])
		if len(pos) != 1 {
			return fmt.Errorf("usage: tuimgmt site edit <domain> [--aliases a,b] [--redirect-to name|none] [--port N] [--static-path P] [--target URL] [--allow ips|none]\n       tuimgmt site nginx <domain> [--set file|-]   the site's own nginx directives")
		}
		sm, _, d := managers(*dryRun)
		old, ok := sm.Get(pos[0])
		if !ok {
			return fmt.Errorf("no site %s", pos[0])
		}
		ns := old
		if *aliases != "\x00" {
			ns.Aliases = nil
			for _, a := range strings.Split(*aliases, ",") {
				if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
					ns.Aliases = append(ns.Aliases, a)
				}
			}
		}
		if *redirect != "\x00" {
			ns.Canonical = strings.ToLower(*redirect)
			if ns.Canonical == "none" {
				ns.Canonical = ""
			}
		}
		if *port != 0 || *static != "\x00" {
			if old.Type != sites.Proxy {
				return errors.New("--port and --static-path are for proxy sites")
			}
		}
		if *port != 0 {
			ns.Port = *port
		}
		if *static != "\x00" {
			ns.StaticPath = *static
		}
		if old.Type == sites.Redirect {
			if *target != "" {
				t, err := sites.NormTarget(*target)
				if err != nil {
					return err
				}
				ns.Target = t
			}
			for _, b := range []struct {
				v   string
				dst *bool
			}{{*drop, &ns.DropPath}, {*temp, &ns.Temporary}} {
				switch b.v {
				case "":
				case "yes":
					*b.dst = true
				case "no":
					*b.dst = false
				default:
					return errors.New("--drop-path and --temporary take yes or no")
				}
			}
		} else if *target != "" || *drop != "" || *temp != "" {
			return errors.New("--target, --drop-path and --temporary are for redirects")
		}
		if *allow != "\x00" {
			if strings.Trim(*allow, ", \t\n") == "" { // an empty variable in a script, say
				return errors.New("--allow: addresses, or none to let everyone in")
			}
			a, err := sites.ParseAllow(*allow)
			if err != nil {
				return err
			}
			ns.Allow = a
		}
		err := sm.Edit(ctx, old, ns, *skipDNS)
		audit(*dryRun, "site edit "+old.Domain, err)
		printPlanned(d)
		return err
	case "limits":
		upload := fs.Int("upload", 0, "largest upload in MB (0: the default 64)")
		memory := fs.Int("memory", 0, "PHP memory_limit in MB (0: PHP's default)")
		rate := fs.Int("rate", 0, "requests per second from one address, more get a 429 (0: no limit; not behind a CDN without real_ip)")
		pos := parseInterspersed(fs, args[1:])
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		if len(pos) != 1 {
			return fmt.Errorf("usage: tuimgmt site limits <domain> [--upload MB] [--memory MB] [--rate N]\n  what isn't given stays; without any of them all go back to the defaults")
		}
		sm, _, d := managers(*dryRun)
		s, ok := sm.Get(pos[0])
		if !ok {
			return fmt.Errorf("no site %s", pos[0])
		}
		if given["upload"] || given["memory"] || given["rate"] {
			if !given["upload"] {
				*upload = s.UploadMB
			}
			if !given["memory"] {
				*memory = s.MemoryMB
			}
			if !given["rate"] {
				*rate = s.Rate
			}
		}
		err := sm.SetLimits(ctx, s, *upload, *memory, *rate)
		audit(*dryRun, fmt.Sprintf("site limits %s upload=%d memory=%d rate=%d", s.Domain, *upload, *memory, *rate), err)
		printPlanned(d)
		return err
	case "php":
		pos := parseInterspersed(fs, args[1:])
		if len(pos) != 2 {
			return fmt.Errorf("usage: tuimgmt site php <domain> <version>")
		}
		sm, _, d := managers(*dryRun)
		s, ok := sm.Get(pos[0])
		if !ok {
			return fmt.Errorf("no site %s", pos[0])
		}
		err := sm.SetPHPVersion(ctx, s, pos[1])
		audit(*dryRun, "site php "+s.Domain+" "+pos[1], err)
		printPlanned(d)
		return err
	case "auth":
		usage := errors.New("usage: tuimgmt site auth <domain> [list | add <user> [--password p|-] | rm <user> | off]\n  password protection (HTTP basic auth); add without --password generates one")
		pass := fs.String("password", "", "add: the password; - reads it from stdin (default: generated)")
		pos := parseInterspersed(fs, args[1:])
		if len(pos) < 1 {
			return usage
		}
		sm, _, d := managers(*dryRun)
		st, ok := sm.Get(pos[0])
		if !ok {
			return fmt.Errorf("no site %s", pos[0])
		}
		op := "list"
		if len(pos) > 1 {
			op = pos[1]
		}
		var err error
		switch {
		case op == "list" && len(pos) <= 2:
			us, err := sm.AuthUsers(st)
			if err == nil && len(us) == 0 {
				fmt.Println(st.Domain, "isn't password protected")
			}
			for _, u := range us {
				fmt.Println(u)
			}
			return err
		case op == "add" && len(pos) == 3:
			pw := *pass
			if pw == "-" {
				l, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				pw = strings.TrimRight(l, "\r\n")
			}
			gen := pw == ""
			if gen {
				pw = mariadb.Password()
			}
			if err = sm.SetAuthUser(ctx, st, pos[2], pw); err == nil && gen && !*dryRun {
				fmt.Printf("password of %s: %s\n", pos[2], pw)
			}
		case op == "rm" && len(pos) == 3:
			err = sm.RemoveAuthUser(ctx, st, pos[2])
		case op == "off" && len(pos) == 2:
			err = sm.AuthOff(ctx, st)
		default:
			return usage
		}
		audit(*dryRun, "site auth "+strings.Join(pos[:min(len(pos), 3)], " "), err)
		printPlanned(d)
		return err
	case "nginx":
		set := fs.String("set", "", "a file (or - for stdin) with the site's own nginx directives; an empty file removes them")
		pos := parseInterspersed(fs, args[1:])
		sm, _, d := managers(*dryRun)
		if len(pos) != 1 {
			return fmt.Errorf("usage: tuimgmt site nginx <domain> [--set file|-]")
		}
		st, ok := sm.Get(pos[0])
		if !ok {
			return fmt.Errorf("no site %s", pos[0])
		}
		if *set == "" {
			c, err := sm.Custom(st)
			fmt.Print(c)
			return err
		}
		var b []byte
		var err error
		if *set == "-" {
			b, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		} else {
			b, err = os.ReadFile(*set)
		}
		if err != nil {
			return err
		}
		err = sm.SetCustom(ctx, st, string(b))
		audit(*dryRun, "site nginx "+st.Domain, err)
		printPlanned(d)
		return err
	case "rm", "enable", "disable", "https", "nohttps":
		files := fs.Bool("files", false, "rm: delete the site's folder too")
		user := fs.Bool("user", false, "rm: delete the Linux user and its home too")
		dropDB := fs.Bool("db", false, "rm: drop the site's database and its user too")
		hsts := fs.Bool("hsts", false, "https: send HSTS (browsers keep to HTTPS for a year)")
		skipDNS := fs.Bool("skip-dns-check", false, "https: don't check that the domains point to this server")
		dnsVal := fs.Bool("dns", false, "https: DNS validation, for a server the internet doesn't reach (shows TXT records to create; renewed by hand). --dns=false goes back to HTTP")
		perDom := fs.Bool("per-domain", false, "https: a certificate for each domain, so that one with wrong DNS doesn't hold up the others. --per-domain=false goes back to one for all")
		delCert := fs.Bool("delete-cert", false, "nohttps: delete the certificate too")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: tuimgmt site %s [flags] <domain>", args[0])
		}
		sm, _, d := managers(*dryRun)
		s, ok := sm.Get(fs.Arg(0))
		if !ok {
			return fmt.Errorf("no site %s", fs.Arg(0))
		}
		var err error
		switch args[0] {
		case "rm":
			err = sm.Delete(ctx, s, sites.DeleteOptions{Files: *files, User: *user, DB: *dropDB})
		case "enable":
			err = sm.SetEnabled(ctx, s, true)
		case "https":
			o := sites.HTTPSOptions{HSTS: *hsts, SkipDNS: *skipDNS, DNS: sm.Certs.UsesDNS(s.Domain)}
			fs.Visit(func(f *flag.Flag) {
				if f.Name == "dns" {
					o.DNS = *dnsVal
				}
				if f.Name == "per-domain" {
					o.PerName = perDom
				}
			})
			err = sm.EnableHTTPS(ctx, s, o)
		case "nohttps":
			err = sm.DisableHTTPS(ctx, s, *delCert)
		default:
			err = sm.SetEnabled(ctx, s, false)
		}
		audit(*dryRun, "site "+args[0]+" "+s.Domain, err)
		printPlanned(d)
		return err
	}
	return fmt.Errorf("unknown command site %s", args[0])
}

// runApp is `tuimgmt app list|start|stop|restart|deploy|queue|edit`.
func runApp(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf(`usage: tuimgmt app list | start|stop|restart <name> | deploy <name> [file|-] | rollback <name>
  queue <php site> [--procs 1] [--queue default]        Laravel queue worker
  edit <name> [--command c] [--dir d] [--user u] [--procs n] [--stop-wait s]`)
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("app "+args[0], flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change, change nothing")
	procs := fs.Int("procs", 0, "queue/edit: number of processes")
	queue := fs.String("queue", "", "queue: queues to work, comma-separated (default: default)")
	command := fs.String("command", "", "edit: new command")
	dir := fs.String("dir", "", "edit: new working directory")
	user := fs.String("user", "", "edit: run as this user")
	stopWait := fs.Int("stop-wait", 0, "edit: seconds a stop waits before killing")
	pos := parseInterspersed(fs, args[1:])
	_ = fs.Parse(pos)
	sm, sup, d := managers(*dryRun)
	switch args[0] {
	case "list":
		st, stErr := sup.Status(ctx)
		if errors.Is(stErr, supervisor.ErrNotInstalled) {
			return stErr
		}
		ps, err := sup.List()
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tSTATE\tSITE\tPORT\tCOMMAND")
		for _, p := range ps {
			state := "?"
			if ss := st[p.Name]; len(ss) > 0 {
				state = ss[0].State
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", p.Name, state, p.Site, p.Port, p.Command)
		}
		_ = w.Flush()
		if stErr != nil {
			fmt.Fprintln(os.Stderr, "supervisorctl:", stErr)
		}
		return nil
	case "start", "stop", "restart":
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: tuimgmt app %s <name>", args[0])
		}
		err := sup.Control(ctx, args[0], fs.Arg(0))
		audit(*dryRun, "app "+args[0]+" "+fs.Arg(0), err)
		return err
	case "deploy":
		if fs.NArg() < 1 || fs.NArg() > 2 {
			return fmt.Errorf("usage: tuimgmt app deploy <name> [new binary, default <binary>.new; - reads it from stdin]\n" +
				"  container apps: [- (docker save output on stdin) | /path/image.tar | image on this server or to pull, default: the app's image]")
		}
		p, ok := sup.Get(fs.Arg(0))
		if !ok {
			return fmt.Errorf("no app %s", fs.Arg(0))
		}
		var err error
		var data []byte
		if fs.Arg(1) == "-" { // before the lock: an upload can take a while
			if data, err = io.ReadAll(io.LimitReader(os.Stdin, 2<<30)); err != nil {
				return err
			}
		}
		if !*dryRun {
			unlock, err := lockChanges()
			if err != nil {
				return err
			}
			defer unlock()
		}
		if fs.Arg(1) == "-" {
			err = sup.DeployData(ctx, p, data)
		} else {
			err = sup.Deploy(ctx, p, fs.Arg(1))
		}
		audit(*dryRun, "app deploy "+p.Name, err)
		printPlanned(d)
		if err == nil {
			fmt.Println("Deployed", p.Name)
		}
		return err
	case "rollback":
		p, ok := sup.Get(fs.Arg(0))
		if fs.NArg() != 1 || !ok {
			return fmt.Errorf("usage: tuimgmt app rollback <name>  (swaps the binary with <binary>.prev, an image with the previous one)")
		}
		err := sup.Rollback(ctx, p)
		audit(*dryRun, "app rollback "+p.Name, err)
		printPlanned(d)
		if err == nil {
			what := "binary"
			if p.Image != "" {
				what = "image"
			}
			fmt.Println(p.Name, "runs the previous "+what+"; rollback again to go forward")
		}
		return err
	case "queue":
		s, ok := sm.Get(fs.Arg(0))
		if fs.NArg() != 1 || !ok || s.Type != sites.PHP {
			return fmt.Errorf("usage: tuimgmt app queue <php site> [--procs n] [--queue a,b]")
		}
		if err := sites.ValidQueue(*queue); err != nil {
			return err
		}
		p := s.QueueProgram(max(1, *procs), *queue)
		if _, ok := sup.Get(p.Name); ok {
			return fmt.Errorf("%s exists already: change it with tuimgmt app edit %s", p.Name, p.Name)
		}
		_, err := sup.Apply(ctx, p)
		audit(*dryRun, "app queue "+s.Domain, err)
		printPlanned(d)
		if err == nil {
			fmt.Printf("Queue worker %s: %s in %s (starts once artisan is there: tuimgmt app start %s)\n", p.Name, p.Command, p.Directory, p.Name)
		}
		return err
	case "edit":
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: tuimgmt app edit <name> [--command c] [--dir d] [--user u] [--procs n] [--stop-wait s]")
		}
		p, ok := sup.Get(fs.Arg(0))
		if !ok || !p.Managed {
			return fmt.Errorf("no program %s made by tuimgmt", fs.Arg(0))
		}
		if p.Site != "" && p.Kind != "queue" && (*command != "" || *dir != "" || *user != "" || *procs != 0) {
			return fmt.Errorf("%s is the app of %s: only --stop-wait can change here; the port with tuimgmt site edit", p.Name, p.Site)
		}
		if *user != "" && p.Kind == "queue" {
			return fmt.Errorf("a queue worker runs as its site's user")
		}
		if *command != "" {
			p.Command = *command
		}
		if *dir != "" {
			p.Directory = *dir
		}
		if *user != "" {
			p.User = *user
		}
		if *procs != 0 {
			p.Numprocs = *procs
		}
		if *stopWait != 0 {
			p.StopWait = *stopWait
		}
		if res, err := sup.R.Query(ctx, "id", "-u", p.User); err != nil || strings.TrimSpace(res.Stdout) == "0" {
			return fmt.Errorf("user %s: unknown or root", p.User)
		}
		changed, err := sup.Apply(ctx, p)
		audit(*dryRun, "app edit "+p.Name, err)
		printPlanned(d)
		if err == nil && !changed {
			fmt.Println("nothing changed")
		}
		return err
	}
	return fmt.Errorf("unknown command app %s", args[0])
}

// runCert is `tuimgmt cert list|renew|test|rm`.
func runCert(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tuimgmt cert list | renew <name>|--all [--force] | test <name>|--all | rm <name>")
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("cert "+args[0], flag.ExitOnError)
	all := fs.Bool("all", false, "renew/test: all certificates (those that are due)")
	force := fs.Bool("force", false, "renew: even when not due (Let's Encrypt allows 5 a week per set of names)")
	pos := parseInterspersed(fs, args[1:])
	sm, _, _ := managers(false)
	cm := sm.Certs
	switch args[0] {
	case "list":
		cs, err := cm.List(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tEXPIRES\tLEFT\tDOMAINS")
		var byHand []string
		for _, c := range cs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", c.Name, c.Expiry.Format("2006-01-02"), certs.Short(c.DaysLeft(time.Now())), strings.Join(c.Domains, " "))
			if c.DNS {
				byHand = append(byHand, c.Name)
			}
		}
		_ = w.Flush()
		if len(byHand) > 0 {
			fmt.Printf("DNS validation, renew by hand from %d days on (tuimgmt cert renew <name>): %s\n", certs.DNSDueDays, strings.Join(byHand, " "))
		}
		t := cm.TimerState(ctx)
		fmt.Printf("renewal timer: %s, next %s\n", t.Active, t.Next)
		lr := cm.LastRenewal(ctx)
		fmt.Println(lr.Summary())
		for _, l := range lr.Lines {
			fmt.Println("  " + l)
		}
		return nil
	case "renew", "test", "rm":
		name := ""
		if len(pos) == 1 {
			name = pos[0]
		}
		if (name == "") == (!*all || args[0] == "rm") {
			return fmt.Errorf("usage: tuimgmt cert %s <name>|--all", args[0])
		}
		var err error
		switch args[0] {
		case "renew":
			err = cm.RenewOpts(ctx, name, certs.RenewOptions{Force: *force})
		case "test":
			err = cm.RenewOpts(ctx, name, certs.RenewOptions{Test: true})
		default:
			ss, _ := sm.List()
			i := slices.IndexFunc(ss, func(s sites.Site) bool { return slices.Contains(s.CertNames(), name) })
			if i >= 0 && ss[i].Domain != name { // one of several: only that name goes back to HTTP
				err = sm.DropCert(ctx, ss[i], name)
				break
			}
			if i >= 0 {
				return fmt.Errorf("the site %s uses it; run tuimgmt site nohttps --delete-cert %s", name, name)
			}
			err = cm.Delete(ctx, name)
		}
		audit(false, "cert "+args[0]+" "+name, err)
		return err
	}
	return fmt.Errorf("unknown command cert %s", args[0])
}
