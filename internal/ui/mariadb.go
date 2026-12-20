package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

type dbLoadedMsg struct {
	dbs     []mariadb.DB
	users   []mariadb.User
	grants  []mariadb.Grant
	err     error
	missing bool // MariaDB isn't installed
}

var (
	kView   = key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "databases/users"))
	kDump   = key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "dump"))
	kImport = key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "import"))
	kGrant  = key.NewBinding(key.WithKeys("g"), key.WithHelp("g", "grant"))
	kRevoke = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "revoke"))
	kPasswd = key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "new password"))
)

const (
	viewDBs = iota
	viewUsers
)

type mariadbScreen struct {
	allDBs   []mariadb.DB
	allUsers []mariadb.User
	filter   listFilter
	deps     Deps
	dbs      []mariadb.DB
	users    []mariadb.User
	grants   []mariadb.Grant
	loadErr  error
	missing  bool // MariaDB isn't installed
	loaded   bool
	view     int
	cur      [2]int
	off      [2]int

	mode     screenMode
	form     *form
	formKind string
	tDB      string
	tUser    mariadb.User
	note     *string // set by the running op; shown after it succeeded
	busy     string
	msg      string
	msgErr   bool
	logs     []string
	console  *dbConsole
	height   int
}

func newMariaDBScreen(deps Deps) *mariadbScreen { return &mariadbScreen{deps: deps} }

func (s *mariadbScreen) Title() string { return sqlName(s.deps.Files, "MariaDB") }

// sqlName is the name of the installed MariaDB or MySQL, def when neither is.
func sqlName(f sys.Files, def string) string {
	if fl := mariadb.Detect(f); fl != nil {
		return fl.Name
	}
	return def
}
func (s *mariadbScreen) Init() tea.Cmd { return s.load() }
func (s *mariadbScreen) CapturesInput() bool {
	return s.mode == modeForm || s.console != nil || s.filter.typing
}
func (s *mariadbScreen) InSubView() bool {
	return s.console != nil || (s.mode == modeList && s.filter.active())
}

func (s *mariadbScreen) applyFilter() {
	s.dbs = keep(s.allDBs, func(d mariadb.DB) bool { return s.filter.match(d.Name) })
	s.users = keep(s.allUsers, func(u mariadb.User) bool { return s.filter.match(u.String()) })
	s.cur[viewDBs] = max(0, min(s.cur[viewDBs], len(s.dbs)-1))
	s.cur[viewUsers] = max(0, min(s.cur[viewUsers], len(s.users)-1))
}

func (s *mariadbScreen) Keys() []key.Binding {
	if s.filter.typing {
		return []key.Binding{kFilterIn}
	}
	if s.console != nil {
		return []key.Binding{kSQLRun, kSQLHist, kSQLScroll, kSQLWrite, kSQLClose}
	}
	switch s.mode {
	case modeForm:
		return formKeys
	case modeBusy:
		return nil
	}
	if s.missing {
		return []key.Binding{kRefresh}
	}
	if s.view == viewUsers {
		return []key.Binding{kMove, kView, kNew, kGrant, kRevoke, kPasswd, kDelete, kConsole, kListFilter}
	}
	return []key.Binding{kMove, kView, kNew, kConsole, kDump, kImport, kListFilter, kDelete, kRefresh}
}

func (s *mariadbScreen) manager(log func(string)) *mariadb.Manager {
	m := mariadb.NewManager(s.deps.Runner, s.deps.Files)
	m.Log = log
	return m
}

func (s *mariadbScreen) load() tea.Cmd {
	m := s.manager(nil)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if !m.Installed() {
			return dbLoadedMsg{missing: true}
		}
		dbs, err := m.Databases(ctx)
		users, _ := m.Users(ctx)
		grants, _ := m.Grants(ctx)
		return dbLoadedMsg{dbs: dbs, users: users, grants: grants, err: err}
	}
}

// start runs fn; what it writes to note is shown when it succeeded.
func (s *mariadbScreen) start(title string, fn func(ctx context.Context, m *mariadb.Manager, note *string) error) tea.Cmd {
	s.mode, s.busy, s.msg = modeBusy, title, ""
	note := new(string)
	s.note = note
	return runFree(s.deps, "mariadb", title, func(ctx context.Context, log func(string)) error {
		return fn(ctx, s.manager(log), note)
	})
}

func (s *mariadbScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case dbLoadedMsg:
		s.allDBs, s.allUsers, s.grants, s.loadErr, s.loaded = msg.dbs, msg.users, msg.grants, msg.err, true
		s.missing = msg.missing
		s.applyFilter()
		s.cur[viewDBs] = max(0, min(s.cur[viewDBs], len(s.dbs)-1))
		s.cur[viewUsers] = max(0, min(s.cur[viewUsers], len(s.users)-1))
	case dataChangedMsg:
		return s, s.load()
	case opMsg:
		if msg.owner == consoleOwner {
			return s, s.consoleDone(msg)
		}
		if msg.owner != "mariadb" {
			return s, nil
		}
		s.mode, s.logs = modeList, msg.logs
		s.msg, s.msgErr = opResult(msg)
		if msg.err == nil && s.note != nil && *s.note != "" {
			s.msg += "\n" + *s.note
		}
		s.note = nil
		return s, func() tea.Msg { return dataChangedMsg{} }
	case tea.KeyMsg:
		if s.console != nil {
			return s, s.consoleKey(msg)
		}
		return s, s.key(msg)
	}
	return s, nil
}

func (s *mariadbScreen) count() int {
	if s.view == viewUsers {
		return len(s.users)
	}
	return len(s.dbs)
}

func (s *mariadbScreen) selDB() (mariadb.DB, bool) {
	if c := s.cur[viewDBs]; c < len(s.dbs) {
		return s.dbs[c], true
	}
	return mariadb.DB{}, false
}

func (s *mariadbScreen) selUser() (mariadb.User, bool) {
	if c := s.cur[viewUsers]; c < len(s.users) {
		return s.users[c], true
	}
	return mariadb.User{}, false
}

func (s *mariadbScreen) dbNames() []string {
	n := make([]string, len(s.allDBs))
	for i, d := range s.allDBs {
		n[i] = d.Name
	}
	return n
}

func (s *mariadbScreen) key(msg tea.KeyMsg) tea.Cmd {
	if s.missing && s.mode == modeList {
		if msg.String() == "r" {
			return s.load()
		}
		return nil
	}
	if s.mode == modeList {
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
			return s.submit()
		}
		return cmd
	case modeBusy:
		return nil
	}
	k := msg.String()
	switch k {
	case "up", "k":
		s.cur[s.view] = max(0, s.cur[s.view]-1)
		return nil
	case "down", "j":
		s.cur[s.view] = max(0, min(s.count()-1, s.cur[s.view]+1))
		return nil
	case "v":
		s.view = 1 - s.view
		return nil
	case "r":
		return s.load()
	case "c":
		db := ""
		if d, ok := s.selDB(); ok && s.view == viewDBs {
			db = d.Name
		}
		s.console = newDBConsole(db)
		return nil
	}
	if s.view == viewDBs {
		return s.dbKey(k)
	}
	return s.userKey(k)
}

func (s *mariadbScreen) dbKey(k string) tea.Cmd {
	if k == "n" {
		f := newForm("New database", "Create")
		f.intro = "utf8mb4 with utf8mb4_unicode_ci. The user gets all rights on it and a generated password, shown once."
		f.text("name", "Name", "", "letters, digits and _")
		f.check("user", "User of same name", true, "name@localhost with all rights on the database")
		s.form, s.formKind, s.mode = f, "newdb", modeForm
		return nil
	}
	d, ok := s.selDB()
	if !ok {
		return nil
	}
	switch k {
	case "d":
		f := newForm("Drop database "+d.Name, "Drop")
		f.intro = fmt.Sprintf("Deletes the database with its %d tables (%s). Users stay. Dump it first (p) if you may need it.", d.Tables, humanBytes(uint64(d.Size)))
		f.text("confirm", "Type the name", "", "to confirm: "+d.Name)
		s.form, s.formKind, s.tDB, s.mode = f, "dropdb", d.Name, modeForm
	case "p":
		name := d.Name
		return s.start("dump "+name, func(ctx context.Context, m *mariadb.Manager, note *string) error {
			file, err := m.Dump(ctx, name)
			*note = "written to " + file
			return err
		})
	case "i":
		m := s.manager(nil)
		dumps, def := m.Dumps(d.Name), ""
		if len(dumps) > 0 {
			def = dumps[len(dumps)-1]
		}
		f := newForm("Import into "+d.Name, "Import")
		f.intro = "Runs a .sql or .sql.gz file in the database; tables in the file replace those of the same name. Dumps (p) are in " +
			m.DumpDir + "; other files: upload them first, e.g. with scp."
		f.text("file", "File", def, "absolute path on this server")
		s.form, s.formKind, s.tDB, s.mode = f, "import", d.Name, modeForm
	}
	return nil
}

func (s *mariadbScreen) userKey(k string) tea.Cmd {
	if k == "n" {
		if len(s.dbs) == 0 {
			s.msg, s.msgErr, s.logs = "create a database first", true, nil
			return nil
		}
		f := newForm("New database user", "Create")
		f.intro = "MariaDB listens on 127.0.0.1 only, so localhost is what apps on this server use."
		f.text("name", "Name", "", "letters, digits and _")
		f.text("host", "Host", "localhost", "localhost, % or e.g. 10.0.0.%")
		f.choice("db", "Database", s.dbNames(), 0, "")
		f.choice("access", "Access", []string{"all", "read"}, 0, "all: everything on this database · read: SELECT only")
		f.text("password", "Password", "", "empty: generate one (shown once)")
		s.form, s.formKind, s.mode = f, "newuser", modeForm
		return nil
	}
	u, ok := s.selUser()
	if !ok {
		return nil
	}
	s.tUser = u
	switch k {
	case "g":
		if len(s.dbs) == 0 {
			return nil
		}
		f := newForm("Access for "+u.String(), "Grant")
		f.intro = "Replaces what the user had on that database."
		f.choice("db", "Database", s.dbNames(), 0, "")
		f.choice("access", "Access", []string{"all", "read"}, 0, "")
		s.form, s.formKind, s.mode = f, "grant", modeForm
	case "x":
		var dbs []string
		for _, g := range s.grants {
			if g.User == u.Name && g.Host == u.Host {
				dbs = append(dbs, g.DB)
			}
		}
		if len(dbs) == 0 {
			s.msg, s.msgErr, s.logs = u.String()+" has no access to a database", true, nil
			return nil
		}
		f := newForm("Revoke access of "+u.String(), "Revoke")
		f.choice("db", "Database", dbs, 0, "")
		s.form, s.formKind, s.mode = f, "revoke", modeForm
	case "w":
		f := newForm("New password for "+u.String(), "Set")
		f.intro = "Apps using the old password stop connecting; update their .env."
		f.text("password", "Password", "", "empty: generate one (shown once)")
		s.form, s.formKind, s.mode = f, "passwd", modeForm
	case "d":
		f := newForm("Drop user "+u.String(), "Drop")
		f.intro = "Databases stay."
		f.text("confirm", "Type the name", "", "to confirm: "+u.Name)
		s.form, s.formKind, s.mode = f, "dropuser", modeForm
	}
	return nil
}

func passwordNote(u mariadb.User, pw string) string {
	return "Password of " + u.String() + ": " + pw + "  (shown only now)"
}

func (s *mariadbScreen) submit() tea.Cmd {
	f, u := s.form, s.tUser
	switch s.formKind {
	case "newdb":
		name := f.val("name")
		if err := mariadb.ValidName("database", name); err != nil {
			f.err = err.Error()
			return nil
		}
		withUser := f.on("user")
		return s.start("create database "+name, func(ctx context.Context, m *mariadb.Manager, note *string) error {
			if err := m.CreateDB(ctx, name); err != nil || !withUser {
				return err
			}
			nu, pw := mariadb.User{Name: name, Host: "localhost"}, mariadb.Password()
			if err := m.CreateUser(ctx, nu, pw); err != nil {
				return err
			}
			*note = passwordNote(nu, pw) + "\nDATABASE_URL=" + mariadb.DatabaseURL(name, pw, name)
			return m.Grant(ctx, nu, name, "all")
		})
	case "dropdb":
		db := s.tDB
		if f.val("confirm") != db {
			f.err = "type " + db + " to confirm"
			return nil
		}
		return s.start("drop database "+db, func(ctx context.Context, m *mariadb.Manager, _ *string) error { return m.DropDB(ctx, db) })
	case "import":
		db, file := s.tDB, f.val("file")
		return s.start("import into "+db, func(ctx context.Context, m *mariadb.Manager, _ *string) error { return m.Import(ctx, db, file) })
	case "newuser":
		nu := mariadb.User{Name: f.val("name"), Host: f.val("host")}
		if err := mariadb.ValidName("user", nu.Name); err != nil {
			f.err = err.Error()
			return nil
		}
		if err := mariadb.ValidHost(nu.Host); err != nil {
			f.err = err.Error()
			return nil
		}
		pw, shown := f.get("password").input.Value(), false
		if pw == "" {
			pw, shown = mariadb.Password(), true
		} else if len(pw) < 8 {
			f.err = "password: at least 8 characters"
			return nil
		}
		db, access := f.val("db"), f.val("access")
		return s.start("create user "+nu.String(), func(ctx context.Context, m *mariadb.Manager, note *string) error {
			if err := m.CreateUser(ctx, nu, pw); err != nil {
				return err
			}
			if shown {
				*note = passwordNote(nu, pw)
			}
			return m.Grant(ctx, nu, db, access)
		})
	case "grant":
		db, access := f.val("db"), f.val("access")
		return s.start("grant "+access+" on "+db+" to "+u.String(), func(ctx context.Context, m *mariadb.Manager, _ *string) error {
			return m.Grant(ctx, u, db, access)
		})
	case "revoke":
		db := f.val("db")
		return s.start("revoke "+db+" from "+u.String(), func(ctx context.Context, m *mariadb.Manager, _ *string) error {
			return m.Revoke(ctx, u, db)
		})
	case "passwd":
		pw, shown := f.get("password").input.Value(), false
		if pw == "" {
			pw, shown = mariadb.Password(), true
		} else if len(pw) < 8 {
			f.err = "password: at least 8 characters"
			return nil
		}
		return s.start("new password for "+u.String(), func(ctx context.Context, m *mariadb.Manager, note *string) error {
			if shown {
				*note = passwordNote(u, pw)
			}
			return m.SetPassword(ctx, u, pw)
		})
	case "dropuser":
		if f.val("confirm") != u.Name {
			f.err = "type " + u.Name + " to confirm"
			return nil
		}
		return s.start("drop user "+u.String(), func(ctx context.Context, m *mariadb.Manager, _ *string) error { return m.DropUser(ctx, u) })
	}
	return nil
}

func (s *mariadbScreen) View(width, height int) string {
	s.height = height
	if s.console != nil {
		return s.consoleView(width, height)
	}
	switch s.mode {
	case modeForm:
		return s.form.View(width)
	case modeBusy:
		return styleSection.Render(s.Title()) + "\n\n" + styleWarn.Render(s.busy+" …")
	}
	var b strings.Builder
	tabs := []string{"Databases", "Users"}
	for i, t := range tabs {
		if i == s.view {
			tabs[i] = styleSection.Render(t)
		} else {
			tabs[i] = styleDim.Render(t)
		}
	}
	b.WriteString(styleSection.Render(s.Title()) + "  " + strings.Join(tabs, styleDim.Render(" | ")) + styleDim.Render("  (v switches)") + "\n")
	if !s.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	if s.missing {
		return b.String() + "\n" + wrap("MariaDB isn't installed on this server. Install it (or MySQL, on Ubuntu) in Settings (M) or with tuimgmt settings mariadb on; sites can use PostgreSQL instead (Settings P).", width)
	}
	if s.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("mariadb: "+firstLine(s.loadErr.Error()), width)) + "\n")
	}
	if fl := s.filter.line(width, len(s.dbs)+len(s.users), len(s.allDBs)+len(s.allUsers)); fl != "" {
		b.WriteString(fl + "\n")
	}
	result := resultView(s.msg, s.msgErr, s.logs, width)
	var rows [][]string
	var cols []column
	var empty, detail string
	if s.view == viewDBs {
		cols = []column{{"DATABASE", 24}, {"SIZE", 10}, {"TABLES", 6}, {"USERS", 0}}
		for _, d := range s.dbs {
			var us []string
			for _, g := range s.grants {
				if g.DB == d.Name {
					us = append(us, g.User+"@"+g.Host+accessMark(g.Access))
				}
			}
			rows = append(rows, []string{d.Name, humanBytes(uint64(d.Size)), strconv.Itoa(d.Tables), strings.Join(us, " ")})
		}
		empty = "No databases yet. Press " + styleBold.Render("n") + " to create one, or create one with a site."
		if d, ok := s.selDB(); ok {
			if dumps := s.manager(nil).Dumps(d.Name); len(dumps) > 0 {
				detail = styleDim.Render(fmt.Sprintf("dumps: %d, newest %s", len(dumps), dumps[len(dumps)-1])) + "\n"
			}
		}
	} else {
		cols = []column{{"USER", 24}, {"HOST", 14}, {"DATABASES", 0}}
		for _, u := range s.users {
			var ds []string
			for _, g := range s.grants {
				if g.User == u.Name && g.Host == u.Host {
					ds = append(ds, g.DB+accessMark(g.Access))
				}
			}
			rows = append(rows, []string{u.Name, u.Host, strings.Join(ds, " ")})
		}
		empty = "No users yet. Press " + styleBold.Render("n") + " to create one."
	}
	if len(rows) == 0 && s.filter.text != "" {
		empty = styleDim.Render("nothing matches")
	}
	if len(rows) == 0 {
		b.WriteString("\n" + empty + "\n" + result)
		return b.String()
	}
	tableH := max(3, height-2-countLines(detail)-countLines(result))
	b.WriteString(table(cols, rows, s.cur[s.view], &s.off[s.view], width, min(tableH, len(rows)+1)))
	b.WriteString("\n" + detail + result)
	return b.String()
}

func accessMark(a string) string {
	if a == "read" {
		return " (read)"
	}
	return ""
}
