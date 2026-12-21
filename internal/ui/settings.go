package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/alerts"
	"tuimgmt/internal/backup"
	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/docker"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/storage"
	"tuimgmt/internal/sys"
)

type (
	settingsLoadedMsg struct {
		state    bootstrap.State
		stateErr error
		php      []phpInfo
		auto     bool
		backups  bool
		reboot   bool
		maria    string // "": not installed; else databases
		pg       string // "": not installed; else version and databases
		redis    string // "": not installed; else version, users, memory
		docker   string // "": not installed; else the engine's version
		alerts   *alerts.Config
		storage  []storage.Status
	}
	settingsPendingMsg struct {
		n   int
		err error
	}
	phpInfo struct {
		version string
		sites   []string
		active  string
	}
	// liveLineMsg is one line of a running task's output.
	liveLineMsg struct {
		owner string
		ch    chan string
		line  string
	}
)

var (
	kInstallPHP = key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "install PHP"))
	kRemovePHP  = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove PHP"))
	kEmail      = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "email"))
	kPorts      = key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "app ports"))
	kAuto       = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "auto updates"))
	kBackupSch  = key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "daily backups"))
	kBackupRem  = key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "copy backups to"))
	kRestic     = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "restic"))
	kMariaDB    = key.NewBinding(key.WithKeys("M"), key.WithHelp("M", "MariaDB"))
	kPostgres   = key.NewBinding(key.WithKeys("P"), key.WithHelp("P", "PostgreSQL"))
	kRedis      = key.NewBinding(key.WithKeys("K"), key.WithHelp("K", "Redis"))
	kDocker     = key.NewBinding(key.WithKeys("D"), key.WithHelp("D", "Docker"))
	kAlerts     = key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "alerts"))
	kUpgrade    = key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "upgrade now"))
	kReboot     = key.NewBinding(key.WithKeys("R"), key.WithHelp("R", "reboot"))
	kStorage    = key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "data disk"))
)

// taskRunner is runTask or runFree.
type taskRunner func(d Deps, owner, title string, fn func(ctx context.Context, log func(string)) error) tea.Cmd

// runLive is runTask whose output also comes as liveLineMsg while it runs.
func runLive(run taskRunner, d Deps, owner, title string, fn func(ctx context.Context, log func(string)) error) tea.Cmd {
	ch := make(chan string, 512)
	end := sync.OnceFunc(func() { close(ch) })
	task := run(d, owner, title, func(ctx context.Context, log func(string)) error {
		defer end()
		return fn(ctx, func(l string) {
			log(l)
			select {
			case ch <- l:
			default: // the view is behind; the full log comes with opMsg
			}
		})
	})
	return tea.Batch(func() tea.Msg {
		defer end() // fn may not have run (no lock)
		return task()
	}, waitLine(owner, ch))
}

func waitLine(owner string, ch chan string) tea.Cmd {
	return func() tea.Msg {
		l, ok := <-ch
		if !ok {
			return nil
		}
		return liveLineMsg{owner: owner, ch: ch, line: l}
	}
}

type settingsScreen struct {
	deps    Deps
	data    *settingsLoadedMsg
	pending *settingsPendingMsg
	cursor  int

	mode     screenMode
	form     *form
	formKind string
	busy     string
	live     []string
	note     *string
	msg      string
	msgErr   bool
	logs     []string
}

func newSettingsScreen(deps Deps) *settingsScreen { return &settingsScreen{deps: deps} }

func (s *settingsScreen) Title() string       { return "Settings" }
func (s *settingsScreen) Init() tea.Cmd       { return tea.Batch(s.load(), s.checkPending()) }
func (s *settingsScreen) CapturesInput() bool { return s.mode == modeForm }

func (s *settingsScreen) Keys() []key.Binding {
	switch s.mode {
	case modeForm:
		return formKeys
	case modeBusy:
		return nil
	}
	return []key.Binding{kMove, kInstallPHP, kRemovePHP, kEmail, kPorts, kAuto, kBackupSch, kBackupRem, kRestic, kMariaDB, kPostgres, kRedis, kDocker, kAlerts, kStorage, kUpgrade, kReboot, kRefresh}
}

func (s *settingsScreen) env(log func(string)) *bootstrap.Env {
	d := s.deps
	return &bootstrap.Env{Runner: d.Runner, Files: d.Files, Paths: d.Paths, OS: d.OS, DryRun: d.DryRun, Version: d.Version, Log: log}
}

func (s *settingsScreen) load() tea.Cmd {
	d := s.deps
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		m := settingsLoadedMsg{}
		m.state, m.stateErr = bootstrap.LoadState(d.Files, d.Paths.StateFile)
		sm, _ := d.managers(nil)
		ss, _ := sm.List()
		for _, v := range sortPHP(sm.PHPVersions()) {
			p := phpInfo{version: v}
			for _, x := range ss {
				if x.Type == sites.PHP && x.PHPVersion == v {
					p.sites = append(p.sites, x.Domain)
				}
			}
			res, _ := d.Runner.Query(ctx, "systemctl", "is-active", "php"+v+"-fpm")
			p.active = strings.TrimSpace(res.Stdout)
			m.php = append(m.php, p)
		}
		if sm.DB != nil {
			dbs, err := sm.DB.Databases(ctx)
			m.maria = "installed · " + plural(len(dbs), "database")
			if err != nil {
				m.maria = "not answering: " + firstLine(err.Error())
			}
		}
		if sm.PG.Installed() {
			dbs, err := sm.PG.Databases(ctx)
			m.pg = sm.PG.Version(ctx) + " · " + plural(len(dbs), "database")
			if err != nil {
				m.pg = "not answering: " + firstLine(err.Error())
			}
		}
		if sm.Redis.Installed() {
			users, err := sm.Redis.Users()
			m.redis = sm.Redis.Version(ctx) + " · " + plural(len(users), "user") + " · " + sm.Redis.Memory(ctx) + " used"
			if err != nil {
				m.redis = "installed, not set up by tuimgmt (K sets it up)"
			}
		}
		if dk := docker.NewManager(d.Runner, d.Files); dk.Installed() {
			m.docker = "installed"
			if v := dk.Version(ctx); v != "" {
				m.docker = v + " · " + docker.DaemonConf
			}
		}
		if c, ok := alerts.NewManager(d.Runner, d.Files).Config(); ok {
			m.alerts = &c
		}
		m.storage, _ = storage.NewManager(d.Runner, d.Files).List(ctx, false)
		m.auto = bootstrap.AutoUpdatesOn(ctx, d.Runner)
		m.backups = backup.NewManager(d.Runner, d.Files, nil).Scheduled()
		_, err := os.Stat("/var/run/reboot-required")
		m.reboot = err == nil
		return m
	}
}

func sortPHP(vs []string) []string {
	vs = slices.Clone(vs)
	slices.SortFunc(vs, func(a, b string) int { return bootstrap.ComparePHP(b, a) })
	return vs
}

func (s *settingsScreen) checkPending() tea.Cmd {
	r := s.deps.Runner
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		n, err := sys.PendingUpgrades(ctx, r)
		return settingsPendingMsg{n: n, err: err}
	}
}

func (s *settingsScreen) start(title string, live bool, fn func(ctx context.Context, e *bootstrap.Env, note *string) error) tea.Cmd {
	return s.startWith(runTask, title, live, fn)
}

func (s *settingsScreen) startWith(run taskRunner, title string, live bool, fn func(ctx context.Context, e *bootstrap.Env, note *string) error) tea.Cmd {
	s.mode, s.busy, s.msg, s.live = modeBusy, title, "", nil
	note := new(string)
	s.note = note
	task := func(ctx context.Context, log func(string)) error { return fn(ctx, s.env(log), note) }
	if live {
		return runLive(run, s.deps, "settings", title, task)
	}
	return run(s.deps, "settings", title, task)
}

func (s *settingsScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case settingsLoadedMsg:
		s.data = &msg
		s.cursor = max(0, min(s.cursor, len(msg.php)-1))
	case settingsPendingMsg:
		s.pending = &msg
	case liveLineMsg:
		if msg.owner != "settings" {
			return s, nil
		}
		s.live = append(s.live, msg.line)
		if len(s.live) > 300 {
			s.live = s.live[len(s.live)-300:]
		}
		return s, waitLine(msg.owner, msg.ch)
	case dataChangedMsg, BootstrapDoneMsg:
		return s, s.load()
	case opMsg:
		if msg.owner != "settings" {
			return s, nil
		}
		s.mode, s.logs = modeList, msg.logs
		s.msg, s.msgErr = opResult(msg)
		if msg.err == nil && s.note != nil && *s.note != "" {
			s.msg += "\n" + *s.note
		}
		s.note = nil
		return s, tea.Batch(s.checkPending(), func() tea.Msg { return dataChangedMsg{} })
	case tea.KeyMsg:
		return s, s.key(msg)
	}
	return s, nil
}

func (s *settingsScreen) key(msg tea.KeyMsg) tea.Cmd {
	switch s.mode {
	case modeForm:
		act, cmd := s.form.Update(msg)
		switch act {
		case formCancel:
			s.mode = modeList
		case formSubmit:
			return s.submit()
		}
		return cmd
	case modeBusy:
		return nil
	}
	if s.data == nil {
		return nil
	}
	st := s.data.state
	switch msg.String() {
	case "up", "k":
		s.cursor = max(0, s.cursor-1)
	case "down", "j":
		s.cursor = max(0, min(len(s.data.php)-1, s.cursor+1))
	case "r":
		return tea.Batch(s.load(), s.checkPending())
	case "i":
		f := newForm("Install PHP", "Install")
		f.intro = "Adds the sury.org repository (once) and installs PHP-FPM with the usual extensions and composer. Several versions can be installed side by side; each site picks one (Sites, p)."
		f.text("version", "Version", "", "empty: the latest; e.g. 8.4; all: every one from "+bootstrap.MinPHP+" on")
		s.form, s.formKind, s.mode = f, "php", modeForm
	case "x":
		if len(s.data.php) == 0 {
			return nil
		}
		p := s.data.php[s.cursor]
		if len(p.sites) > 0 {
			s.msg, s.msgErr, s.logs = "PHP "+p.version+" is used by "+strings.Join(p.sites, ", ")+": move them to another version first (Sites, p)", true, nil
			return nil
		}
		f := newForm("Remove PHP "+p.version, "Remove")
		f.intro = "Purges php" + p.version + "-* and /etc/php/" + p.version + "."
		f.text("confirm", "Type the version", "", "to confirm: "+p.version)
		s.form, s.formKind, s.mode = f, "rmphp", modeForm
	case "e":
		f := newForm("Let's Encrypt email", "Save")
		f.intro = "Let's Encrypt writes here when a certificate is about to expire and wasn't renewed."
		f.text("email", "Email", st.Email, "empty: none")
		s.form, s.formKind, s.mode = f, "email", modeForm
	case "p":
		lo, hi := st.Ports()
		f := newForm("App ports", "Save")
		f.intro = "New apps get the first free port of this range (on 127.0.0.1). Existing apps keep theirs."
		f.text("min", "From", strconv.Itoa(lo), "")
		f.text("max", "To", strconv.Itoa(hi), "")
		s.form, s.formKind, s.mode = f, "ports", modeForm
	case "a":
		on := !s.data.auto
		verb := map[bool]string{true: "turn automatic updates on", false: "turn automatic updates off"}[on]
		return s.start(verb, false, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.SetAutoUpdates(ctx, e, on)
		})
	case "b":
		keep := s.data.state.BackupKeep
		if keep == 0 {
			keep = backup.DefaultKeep
		}
		f := newForm("Daily backups", "Save")
		f.intro = "Backs up every site (its folder and database) to " + backup.Root + " at about 03:30. Backups stay on this server: copy them elsewhere too."
		f.choice("on", "Daily backups", []string{"on", "off"}, map[bool]int{true: 0, false: 1}[s.data.backups], "")
		f.text("keep", "Keep", strconv.Itoa(keep), "backups per site (1–365)")
		s.form, s.formKind, s.mode = f, "backups", modeForm
	case "o":
		sm, _ := s.deps.managers(nil)
		m := backup.NewManager(s.deps.Runner, s.deps.Files, sm.DB)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		pub, err := m.EnsureKey(ctx)
		cancel()
		if err != nil {
			s.msg, s.msgErr, s.logs = "SSH key: "+err.Error(), true, nil
			return nil
		}
		f := newForm("Copy backups to another host", "Save")
		f.intro = "After each daily run the backups are copied there with rsync over SSH (a mirror of " + backup.Root +
			"). The target needs SSH and rsync. Put this key into ~<user>/.ssh/authorized_keys there first:\n\n" + pub +
			"\n\n(On one line, to copy it: sudo tuimgmt backup remote key.) Empty target: no copies."
		port := ""
		if s.data.state.BackupPort != 0 {
			port = strconv.Itoa(s.data.state.BackupPort)
		}
		f.text("target", "Target", s.data.state.BackupRemote, "user@host:/absolute/path")
		f.text("port", "SSH port", port, "empty: 22")
		f.check("now", "Copy now", true, "after the test login")
		s.form, s.formKind, s.mode = f, "remote", modeForm
	case "s":
		f := newForm("restic repository", "Save")
		f.intro = "After each daily run each site's folder and database also go into a restic repository: encrypted and incremental (only what changed since the last snapshot is stored), with daily, weekly and monthly snapshots. restic is installed if needed. " +
			"The password is made here (" + backup.ResticPass + "); without it nothing can be restored, so keep a copy elsewhere: sudo tuimgmt backup restic password. " +
			"sftp: uses the key shown under o. Empty repository: no more snapshots."
		f.text("repo", "Repository", s.data.state.BackupRestic, "/path, sftp:user@host:/path, s3:https://host/bucket, rest:https://host/path")
		f.text("port", "SSH port", "", "sftp; empty: 22")
		f.get("port").show = func() bool { return strings.HasPrefix(f.val("repo"), "sftp:") }
		f.text("s3id", "S3 key ID", "", "")
		f.text("s3key", "S3 secret key", "", "")
		f.get("s3key").input.EchoMode = textinput.EchoPassword
		isS3 := func() bool { return strings.HasPrefix(f.val("repo"), "s3:") }
		f.get("s3id").show, f.get("s3key").show = isS3, isS3
		f.check("now", "Snapshot now", true, "")
		s.form, s.formKind, s.mode = f, "restic", modeForm
	case "M":
		f := newForm("Install MariaDB", "Install")
		f.intro = "Installs MariaDB from the distribution's packages, listening on localhost only, and secures it (no anonymous users, no test database, root only over the unix socket). Sites then get a database with a user of their own (Sites: n or a); backups include it."
		if fl := mariadb.Detect(s.deps.Files); fl == nil && s.deps.OS.ID == "ubuntu" {
			// Debian has no MySQL packages: there the choice isn't shown
			f.title = "Install MariaDB or MySQL"
			f.intro = "Installs MariaDB or Ubuntu's MySQL from the distribution's packages, listening on localhost only, and secures it (no anonymous users, no test database, root only over the unix socket). Sites then get a database with a user of their own (Sites: n or a); backups include it. A server has one of the two: the other can't be installed next to it later."
			f.choice("flavor", "Server", []string{mariadb.MariaDB.Name, mariadb.MySQL.Name}, 0, "MySQL: Ubuntu's mysql-server")
		} else if fl != nil {
			f.title, f.submit = fl.Name+" set-up", "Repair"
			f.intro = "Writes tuimgmt's " + fl.Name + " settings again (localhost only), restarts " + fl.Name + " if they changed and removes anonymous users and the test database. Databases and users stay."
		}
		s.form, s.formKind, s.mode = f, "mariadb", modeForm
	case "P":
		if s.data.pg != "" {
			s.msg, s.msgErr, s.logs = "PostgreSQL is installed; sites get a database with n (new) or a (add) on the Sites screen", false, nil
			return nil
		}
		f := newForm("Install PostgreSQL", "Install")
		f.intro = "Installs PostgreSQL from Debian's packages. It listens on localhost only. Sites then get a database with a role of their own (Sites: n or a), closed to the other sites; backups include it."
		s.form, s.formKind, s.mode = f, "postgres", modeForm
	case "D":
		f := newForm("Install Docker", "Install")
		f.intro = "Installs Docker (the docker.io package) for apps that come as an image: choose \"Docker image\" as the app of a new proxy site. Each container runs as a Supervisor program with the host's network, PORT and the site's .env. Published ports bind to 127.0.0.1 by default (" + docker.DaemonConf + "), since Docker's rules bypass ufw."
		if s.data.docker != "" {
			f.title, f.submit = "Docker set-up", "Repair"
			f.intro = "Checks " + docker.DaemonConf + " again (published ports on 127.0.0.1) and makes sure Docker runs."
		}
		s.form, s.formKind, s.mode = f, "docker", modeForm
	case "K":
		f := newForm("Install Redis", "Install")
		f.intro = "Installs Redis from Debian's packages (localhost only) and turns off its passwordless default user. Each site gets a user of its own that may only use keys starting with its prefix (REDIS_PREFIX); FLUSHDB, KEYS and other commands that reach all keys are refused. Redis isn't in the backups: use it for caches, sessions and queues."
		if s.data.redis != "" {
			f.title, f.submit = "Redis set-up", "Repair"
			f.intro = "Writes tuimgmt's Redis ACL settings again (the site users stay) and restarts Redis."
		}
		s.form, s.formKind, s.mode = f, "redis", modeForm
	case "w":
		f := newForm("Alerts", "Save")
		f.intro = fmt.Sprintf("Every 5 minutes tuimgmt checks the services, the apps, the disk (from %d%% full), the certificates (fewer than %d days left) and the daily backup, and posts to a webhook when a problem appears or is resolved. "+
			"json suits Slack, Discord, Mattermost and Rocket.Chat; text suits ntfy (e.g. https://ntfy.sh/<your topic>). A test message is sent first; nothing is saved if it fails.", alerts.DiskPercent, alerts.CertDays)
		hint, sel := "https://…", 0
		if c := s.data.alerts; c != nil {
			hint = "empty: keep the one to " + c.Host()
			sel = slices.Index(alerts.Formats, c.Format)
		}
		f.text("url", "Webhook URL", "", hint)
		f.choice("format", "Format", alerts.Formats, max(sel, 0), "")
		if s.data.alerts != nil {
			f.check("off", "Turn alerts off", false, "")
		}
		s.form, s.formKind, s.mode = f, "alerts", modeForm
	case "d":
		var keys []string
		disk, old := "", false
		for _, x := range s.data.storage {
			if x.Target == "" {
				keys = append(keys, x.Key)
			} else if disk == "" {
				disk = strings.TrimSuffix(x.Target, "/"+x.Key)
			}
			old = old || x.Old
		}
		if len(keys) == 0 && !old {
			s.msg, s.msgErr, s.logs = "Everything is on "+disk+" already", false, nil
			return nil
		}
		f := newForm("Data on another disk", "Move")
		f.intro = "Copies a folder to <disk>/<name> and mounts it back at its old path (bind mount in /etc/fstab), so every path stays the same. " +
			"Sites and databases keep running during the first copy; for the second one (only what changed) the services using it are stopped for a moment: " +
			"Supervisor and PHP-FPM for home, the database server for mysql and postgresql. " +
			"The old content stays in <path>" + storage.OldSuffix + " until you remove it here. SSH sessions inside /home see the old folder until they cd again."
		if len(keys) > 1 {
			keys = append(keys, "all")
		}
		if old {
			acts := []string{"move", "remove old content"}
			if len(keys) == 0 {
				acts = acts[1:]
			}
			f.choice("action", "Action", acts, 0, "remove old content: once the moved folders work")
		}
		if len(keys) > 0 {
			f.choice("what", "Folder", keys, 0, "home: /home (sites) · mysql: database files · backups: /var/backups/tuimgmt")
			f.text("disk", "Disk folder", disk, "where the other disk is mounted, e.g. /mnt/data")
			if old {
				move := func() bool { return f.val("action") == "move" }
				f.get("what").show, f.get("disk").show = move, move
			}
		}
		s.form, s.formKind, s.mode = f, "storage", modeForm
	case "u":
		return s.start("install updates", true, func(ctx context.Context, e *bootstrap.Env, note *string) error {
			err := bootstrap.Upgrade(ctx, e)
			if _, e := os.Stat("/var/run/reboot-required"); e == nil {
				*note = "A reboot is needed to finish (R)."
			}
			return err
		})
	case "R":
		f := newForm("Reboot the server", "Reboot")
		f.intro = "Sites and apps are down until it's back (usually a minute). This SSH session ends."
		f.text("confirm", "Type reboot", "", "to confirm")
		s.form, s.formKind, s.mode = f, "reboot", modeForm
	}
	return nil
}

func (s *settingsScreen) submit() tea.Cmd {
	f := s.form
	switch s.formKind {
	case "php":
		v := strings.TrimSpace(f.val("version"))
		if v == "all" {
			return s.start("install PHP "+bootstrap.MinPHP+" and later", true, func(ctx context.Context, e *bootstrap.Env, note *string) error {
				got, err := bootstrap.InstallAllPHP(ctx, e)
				if err == nil {
					*note = "PHP " + strings.Join(got, ", ") + " is installed."
				}
				return err
			})
		}
		if v != "" {
			err := bootstrap.ValidPHPVersion(v)
			if err == nil && bootstrap.ComparePHP(v, bootstrap.MinPHP) < 0 {
				err = fmt.Errorf("PHP %s is too old: %s or newer", v, bootstrap.MinPHP)
			}
			if err != nil {
				f.err = err.Error()
				return nil
			}
		}
		title := "install PHP " + v
		if v == "" {
			title = "install the latest PHP"
		}
		return s.start(title, true, func(ctx context.Context, e *bootstrap.Env, note *string) error {
			got, err := bootstrap.InstallPHP(ctx, e, v)
			if err == nil {
				*note = "PHP " + got + " is installed."
			}
			return err
		})
	case "rmphp":
		p := s.data.php[s.cursor]
		if f.val("confirm") != p.version {
			f.err = "type " + p.version + " to confirm"
			return nil
		}
		var rest []string
		for _, x := range s.data.php {
			rest = append(rest, x.version)
		}
		return s.start("remove PHP "+p.version, true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.RemovePHP(ctx, e, p.version, rest)
		})
	case "email":
		email := f.val("email")
		if err := bootstrap.ValidEmail(email); err != nil {
			f.err = err.Error()
			return nil
		}
		return s.start("set the Let's Encrypt email", false, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.SetEmail(ctx, e, email)
		})
	case "ports":
		lo, err1 := strconv.Atoi(f.val("min"))
		hi, err2 := strconv.Atoi(f.val("max"))
		if err1 != nil || err2 != nil {
			f.err = "ports: numbers"
			return nil
		}
		return s.start(fmt.Sprintf("app ports %d–%d", lo, hi), false, func(_ context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.SetPorts(e, lo, hi)
		})
	case "remote":
		target := f.val("target")
		port, err := atoiOrZero(f.val("port"))
		var r backup.Remote
		if err == nil && target != "" {
			r, err = backup.ParseRemote(target, port)
		}
		if err != nil {
			f.err = err.Error()
			return nil
		}
		now := f.on("now")
		title := "copy backups to " + target
		if target == "" {
			title = "stop copying backups"
		}
		return s.startWith(runFree, title, true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			sm, _ := s.deps.managers(nil)
			m := backup.NewManager(e.Runner, e.Files, sm.DB)
			m.Log = e.Log
			if target != "" {
				if err := m.TestRemote(ctx, r); err != nil {
					return err
				}
				target = r.String()
			}
			if err := bootstrap.UpdateState(e.Files, e.Paths.StateFile, func(st *bootstrap.State) error {
				st.BackupRemote, st.BackupPort = target, r.Port
				return nil
			}); err != nil {
				return err
			}
			if target != "" && now {
				return m.Sync(ctx, r)
			}
			return nil
		})
	case "restic":
		repo := f.val("repo")
		port, err := atoiOrZero(f.val("port"))
		var r backup.Restic
		if err == nil && repo != "" {
			r, err = backup.ParseRestic(repo, port, f.val("s3id"), f.val("s3key"))
		}
		if err != nil {
			f.err = err.Error()
			return nil
		}
		now := f.on("now")
		keep := s.data.state.BackupKeep
		title := "restic repository " + r.Display()
		if repo == "" {
			title = "stop restic snapshots"
		}
		return s.startWith(runFree, title, true, func(ctx context.Context, e *bootstrap.Env, note *string) error {
			sm, _ := s.deps.managers(nil)
			m := backup.NewManager(e.Runner, e.Files, sm.DB)
			m.Log = e.Log
			if repo == "" {
				if err := m.ResticOff(); err != nil {
					return err
				}
			} else if err := m.ResticSet(ctx, r); err != nil {
				return err
			}
			if err := bootstrap.UpdateState(e.Files, e.Paths.StateFile, func(st *bootstrap.State) error {
				st.BackupRestic = r.Display()
				return nil
			}); err != nil {
				return err
			}
			if repo != "" {
				*note = "Keep the repository password somewhere else: sudo tuimgmt backup restic password"
				if now {
					ss, err := sm.List()
					if err != nil {
						return err
					}
					return m.ResticSync(ctx, backup.SiteTargets(ss), keep)
				}
			}
			return nil
		})
	case "alerts":
		if f.has("off") && f.on("off") {
			return s.start("alerts off", false, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
				am := alerts.NewManager(e.Runner, e.Files)
				am.Log = e.Log
				return am.Off(ctx)
			})
		}
		c := alerts.Config{URL: f.val("url"), Format: f.val("format")}
		if c.URL == "" && s.data.alerts != nil {
			c.URL = s.data.alerts.URL
		}
		if err := c.Validate(); err != nil {
			f.err = err.Error()
			return nil
		}
		return s.start("alerts to "+c.Host(), false, func(ctx context.Context, e *bootstrap.Env, note *string) error {
			am := alerts.NewManager(e.Runner, e.Files)
			am.Log = e.Log
			if err := am.Send(ctx, c, "tuimgmt on "+am.Host+": alerts are on"); err != nil {
				return fmt.Errorf("test message: %w (nothing saved)", err)
			}
			*note = "A test message was sent to " + c.Host() + "."
			return am.Set(ctx, c, sys.Executable())
		})
	case "mariadb":
		fl := mariadb.Detect(s.deps.Files)
		if fl == nil {
			fl = mariadb.MariaDB
			if f.has("flavor") && f.val("flavor") == mariadb.MySQL.Name {
				fl = mariadb.MySQL
			}
		}
		return s.start("install "+fl.Name, true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.InstallDB(ctx, e, fl)
		})
	case "postgres":
		return s.start("install PostgreSQL", true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.InstallPostgres(ctx, e)
		})
	case "docker":
		return s.start("set up Docker", true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.InstallDocker(ctx, e)
		})
	case "redis":
		return s.start("set up Redis", true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			return bootstrap.InstallRedis(ctx, e)
		})
	case "backups":
		keep, err := strconv.Atoi(f.val("keep"))
		if err != nil || keep < 1 || keep > 365 {
			f.err = "keep: 1 to 365"
			return nil
		}
		on := f.val("on") == "on"
		return s.start("daily backups "+f.val("on"), false, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			m := backup.NewManager(e.Runner, e.Files, nil)
			m.Log = e.Log
			if err := m.Schedule(ctx, on, sys.Executable(), keep); err != nil {
				return err
			}
			return bootstrap.UpdateState(e.Files, e.Paths.StateFile, func(st *bootstrap.State) error {
				st.BackupKeep = keep
				return nil
			})
		})
	case "storage":
		if f.has("action") && f.val("action") != "move" {
			return s.start("remove the old content", true, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
				m := storage.NewManager(e.Runner, e.Files)
				m.Log = e.Log
				var errs []error
				for _, x := range s.data.storage {
					if x.Old {
						errs = append(errs, m.Clean(ctx, x.Dir))
					}
				}
				return errors.Join(errs...)
			})
		}
		disk, what := strings.TrimRight(f.val("disk"), "/"), f.val("what")
		if err := storage.ValidDisk(disk); err != nil {
			f.err = err.Error()
			return nil
		}
		var ds []storage.Dir
		for _, x := range s.data.storage {
			if x.Target == "" && (what == "all" || what == x.Key) {
				ds = append(ds, x.Dir)
			}
		}
		return s.start("move "+what+" to "+disk, true, func(ctx context.Context, e *bootstrap.Env, note *string) error {
			m := storage.NewManager(e.Runner, e.Files)
			m.Log = e.Log
			for _, d := range ds {
				if _, _, err := m.Check(ctx, d, disk); err != nil {
					return fmt.Errorf("%s: %w", d.Key, err)
				}
			}
			for _, d := range ds {
				if err := m.Move(ctx, d, disk); err != nil {
					return fmt.Errorf("%s: %w", d.Key, err)
				}
				*note += d.Path + " is on " + storage.Target(d, disk) + "; the old content is in " + d.Path + storage.OldSuffix + ". "
			}
			*note += "When everything works, remove the old content (d)."
			return nil
		})
	case "reboot":
		if f.val("confirm") != "reboot" {
			f.err = "type reboot to confirm"
			return nil
		}
		return s.start("reboot", false, func(ctx context.Context, e *bootstrap.Env, _ *string) error {
			e.Log("$ systemctl reboot")
			_, err := e.Runner.Exec(ctx, "systemctl", "reboot")
			return err
		})
	}
	return nil
}

func (s *settingsScreen) View(width, height int) string {
	switch s.mode {
	case modeForm:
		return s.form.View(width)
	case modeBusy:
		out := styleSection.Render("Settings") + "\n\n" + styleWarn.Render(s.busy+" …") + "\n\n"
		room := max(1, height-4)
		lines := s.live
		if len(lines) > room {
			lines = lines[len(lines)-room:]
		}
		for _, l := range lines {
			out += styleDim.Render(l) + "\n"
		}
		return out
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Settings") + "\n")
	if s.data == nil {
		return b.String() + styleDim.Render("Loading…")
	}
	d := s.data
	if d.stateErr != nil {
		b.WriteString(styleWarn.Render(wrap("No state file ("+d.Paths()+"): run the setup first.", width)) + "\n")
	}
	row := func(label, val string) { b.WriteString(fmt.Sprintf("  %-20s %s\n", label, val)) }

	b.WriteString("\n" + styleBold.Render("PHP") + styleDim.Render("  i install · x remove") + "\n")
	if len(d.php) == 0 {
		b.WriteString("  " + styleDim.Render("not installed — most apps here are Rust binaries; press i if a site needs PHP") + "\n")
	}
	for i, p := range d.php {
		state := styleOK.Render(p.active)
		if p.active != "active" {
			state = styleErr.Render(p.active)
		}
		def := ""
		if p.version == d.state.PHPVersion {
			def = styleDim.Render(" default")
		}
		used := styleDim.Render("no sites")
		if len(p.sites) > 0 {
			used = "sites: " + strings.Join(p.sites, " ")
		}
		line := fmt.Sprintf("%-6s %s%s · %s", p.version, state, def, used)
		if i == s.cursor {
			b.WriteString(styleMenuActive.UnsetPadding().Render("›") + " " + fit(line, width-2, 1) + "\n")
		} else {
			b.WriteString("  " + fit(line, width-2, 1) + "\n")
		}
	}

	b.WriteString("\n" + styleBold.Render("Server") + "\n")
	email := d.state.Email
	if email == "" {
		email = styleWarn.Render("not set") + styleDim.Render(" (no expiry warnings)")
	}
	row("Let's Encrypt email", email+styleDim.Render("  e"))
	lo, hi := d.state.Ports()
	row("App ports", fmt.Sprintf("%d–%d", lo, hi)+styleDim.Render("  p"))
	auto := styleWarn.Render("off")
	if d.auto {
		auto = styleOK.Render("on") + styleDim.Render(" (security updates, unattended-upgrades)")
	}
	row("Automatic updates", auto+styleDim.Render("  a"))
	bk := styleWarn.Render("off")
	if d.backups {
		keep := d.state.BackupKeep
		if keep == 0 {
			keep = backup.DefaultKeep
		}
		bk = styleOK.Render("on") + styleDim.Render(fmt.Sprintf(" (all sites at about 03:30, keeps %d each)", keep))
	}
	row("Daily backups", bk+styleDim.Render("  b"))
	rem := styleWarn.Render("only on this server")
	if d.state.BackupRemote != "" {
		rem = styleOK.Render(d.state.BackupRemote)
		if d.state.BackupPort != 0 {
			rem += styleDim.Render(fmt.Sprintf(" port %d", d.state.BackupPort))
		}
		rem += styleDim.Render(" (after each daily run)")
	}
	row("Copy backups to", rem+styleDim.Render("  o"))
	rs := styleDim.Render("off")
	if d.state.BackupRestic != "" {
		rs = styleOK.Render(d.state.BackupRestic) + styleDim.Render(" (after each daily run)")
	}
	row("restic", rs+styleDim.Render("  s"))
	md := styleDim.Render("not installed")
	if d.maria != "" {
		md = styleOK.Render(d.maria)
	}
	row(sqlName(s.deps.Files, "MariaDB"), md+styleDim.Render("  M"))
	pg := styleDim.Render("not installed")
	if d.pg != "" {
		pg = styleOK.Render(d.pg)
	}
	row("PostgreSQL", pg+styleDim.Render("  P"))
	rd := styleDim.Render("not installed")
	if d.redis != "" {
		rd = styleOK.Render(d.redis)
	}
	row("Redis", rd+styleDim.Render("  K"))
	dk := styleDim.Render("not installed")
	if d.docker != "" {
		dk = styleOK.Render(d.docker)
	}
	row("Docker", dk+styleDim.Render("  D"))
	al := styleWarn.Render("off")
	if c := d.alerts; c != nil {
		al = styleOK.Render(c.Host()) + styleDim.Render(" ("+c.Format+", checks every 5 min)")
	}
	row("Alerts", al+styleDim.Render("  w"))
	row("Data disk", storageSummary(d.storage)+styleDim.Render("  d"))
	upd := styleDim.Render("checking…")
	if p := s.pending; p != nil {
		switch {
		case p.err != nil:
			upd = styleErr.Render(firstLine(p.err.Error()))
		case p.n == 0:
			upd = styleOK.Render("up to date")
		default:
			upd = styleWarn.Render(fmt.Sprintf("%d packages can be upgraded", p.n))
		}
	}
	row("Updates", upd+styleDim.Render("  u"))
	if d.reboot {
		row("Reboot", styleWarn.Render("required")+styleDim.Render("  R"))
	}
	if !d.state.SetupAt.IsZero() {
		row("Set up", d.state.SetupAt.Local().Format("2006-01-02 15:04")+styleDim.Render(" with tuimgmt "+d.state.ToolVersion))
	}
	b.WriteString("\n" + resultView(s.msg, s.msgErr, s.logs, width))
	return b.String()
}

// Paths names the state file for messages.
func (m settingsLoadedMsg) Paths() string { return "/etc/tuimgmt/state.json" }

// plural is "1 user", "2 users".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// storageSummary is where the folders that grow are: "all on the system
// disk" or "home, mysql on /mnt/data".
func storageSummary(ss []storage.Status) string {
	byDisk := map[string][]string{}
	var disks []string
	var warn []string
	for _, x := range ss {
		if x.Target == "" {
			continue
		}
		disk := strings.TrimSuffix(x.Target, "/"+x.Key)
		if byDisk[disk] == nil {
			disks = append(disks, disk)
		}
		byDisk[disk] = append(byDisk[disk], x.Key)
		if !x.Mounted {
			warn = append(warn, x.Path+" not mounted")
		}
		if x.Old {
			warn = append(warn, "old "+x.Key+" kept")
		}
	}
	if len(disks) == 0 {
		return styleDim.Render("all on the system disk")
	}
	var parts []string
	for _, d := range disks {
		parts = append(parts, strings.Join(byDisk[d], ", ")+" on "+d)
	}
	out := styleOK.Render(strings.Join(parts, "; "))
	if len(warn) > 0 {
		out += " " + styleWarn.Render("("+strings.Join(warn, ", ")+")")
	}
	return out
}
