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

	lg "tuimgmt/internal/logs"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/users"
	"tuimgmt/internal/validate"
)

type (
	usersLoadedMsg struct {
		list  []users.User
		sites map[string][]string // user → domains
		err   error
	}
	userKeysMsg struct {
		user string
		keys []users.Key
		err  error
	}
)

var (
	kKeys   = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "SSH keys"))
	kShell  = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "shell"))
	kSudo   = key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "sudo"))
	kGroups = key.NewBinding(key.WithKeys("g"), key.WithHelp("g", "groups"))
	kLock   = key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "lock/unlock"))
	kSFTP   = key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "SFTP-only"))
	kAddKey = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "add key"))
	kRmKey  = key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "remove key"))
)

type usersScreen struct {
	deps           Deps
	list           []users.User
	all            []users.User
	filter         listFilter
	sites          map[string][]string
	loadErr        error
	loaded         bool
	cursor, offset int

	// SSH keys of one user (inner view)
	keysOf             *users.User
	keys               []users.Key
	keysErr            error
	keyCursor, keysOff int
	pendingFP          string

	mode     screenMode
	form     *form
	formKind string
	target   users.User
	note     *string
	busy     string
	msg      string
	msgErr   bool
	logs     []string
}

func newUsersScreen(deps Deps) *usersScreen { return &usersScreen{deps: deps} }

func (s *usersScreen) Title() string       { return "Users" }
func (s *usersScreen) Init() tea.Cmd       { return s.load() }
func (s *usersScreen) CapturesInput() bool { return s.mode == modeForm || s.filter.typing }
func (s *usersScreen) InSubView() bool {
	return s.mode == modeList && (s.keysOf != nil || s.filter.active())
}

func (s *usersScreen) applyFilter() {
	s.list = keep(s.all, func(u users.User) bool {
		return s.filter.match(u.Name, strings.Join(u.Groups, " "), strings.Join(s.sites[u.Name], " "))
	})
	s.cursor = max(0, min(s.cursor, len(s.list)-1))
}

func (s *usersScreen) Keys() []key.Binding {
	if s.filter.typing {
		return []key.Binding{kFilterIn}
	}
	switch {
	case s.mode == modeForm:
		return formKeys
	case s.mode == modeBusy:
		return nil
	case s.keysOf != nil:
		return []key.Binding{kMove, kAddKey, kRmKey, kBack}
	}
	u, ok := s.selected()
	ks := []key.Binding{kMove}
	if !ok {
		return append(ks, kNew, kListFilter, kRefresh)
	}
	sudo, lock, sftp := "give sudo", "lock", "SFTP-only"
	if u.Sudo() {
		sudo = "take sudo"
	}
	if u.Locked {
		lock = "unlock"
	}
	if u.SFTPOnly() {
		sftp = "end SFTP-only"
	}
	ks = append(ks, kKeys, kNew, kPasswd, withDesc(kSudo, sudo), kShell, kGroups, withDesc(kLock, lock))
	owns := len(s.sites[u.Name]) > 0
	if owns || u.SFTPOnly() {
		ks = append(ks, withDesc(kSFTP, sftp))
	}
	ks = append(ks, kListFilter)
	if !owns {
		ks = append(ks, kDelete)
	}
	return append(ks, kRefresh)
}

func (s *usersScreen) Selection() string {
	if u, ok := s.selected(); ok {
		return u.Name
	}
	return ""
}

func (s *usersScreen) manager(log func(string)) *users.Manager {
	return &users.Manager{R: s.deps.Runner, F: s.deps.Files, Log: log}
}

func (s *usersScreen) load() tea.Cmd {
	m := s.manager(nil)
	deps := s.deps
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		list, err := m.List(ctx, true)
		owned := map[string][]string{}
		sm, _ := deps.managers(nil)
		if ss, e := sm.List(); e == nil {
			for _, x := range ss {
				owned[x.User] = append(owned[x.User], x.Domain)
			}
		}
		return usersLoadedMsg{list: list, sites: owned, err: err}
	}
}

func (s *usersScreen) loadKeys(u users.User) tea.Cmd {
	m := s.manager(nil)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ks, err := m.Keys(ctx, u)
		return userKeysMsg{user: u.Name, keys: ks, err: err}
	}
}

func (s *usersScreen) start(title string, fn func(ctx context.Context, m *users.Manager, note *string) error) tea.Cmd {
	s.mode, s.busy, s.msg = modeBusy, title, ""
	note := new(string)
	s.note = note
	return runTask(s.deps, "users", title, func(ctx context.Context, log func(string)) error {
		return fn(ctx, s.manager(log), note)
	})
}

func (s *usersScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case usersLoadedMsg:
		s.all, s.sites, s.loadErr, s.loaded = msg.list, msg.sites, msg.err, true
		s.applyFilter()
		s.cursor = max(0, min(s.cursor, len(s.list)-1))
		if s.keysOf != nil {
			for _, u := range s.all {
				if u.Name == s.keysOf.Name {
					u := u
					s.keysOf = &u
					return s, s.loadKeys(u)
				}
			}
			s.keysOf = nil
		}
	case userKeysMsg:
		if s.keysOf != nil && msg.user == s.keysOf.Name {
			s.keys, s.keysErr = msg.keys, msg.err
			s.keyCursor = max(0, min(s.keyCursor, len(s.keys)-1))
		}
	case dataChangedMsg, BootstrapDoneMsg:
		return s, s.load()
	case opMsg:
		if msg.owner != "users" {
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
		return s, s.key(msg)
	}
	return s, nil
}

func (s *usersScreen) selected() (users.User, bool) {
	if s.cursor < len(s.list) {
		return s.list[s.cursor], true
	}
	return users.User{}, false
}

func (s *usersScreen) key(msg tea.KeyMsg) tea.Cmd {
	if s.mode == modeList && s.keysOf == nil {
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
	if s.keysOf != nil {
		return s.keysKey(msg.String())
	}
	k := msg.String()
	switch k {
	case "up", "k":
		s.cursor = max(0, s.cursor-1)
		return nil
	case "down", "j":
		s.cursor = max(0, min(len(s.list)-1, s.cursor+1))
		return nil
	case "r":
		return s.load()
	case "n":
		f := newForm("New user", "Create")
		f.intro = "A login user with a home of its own in /home. Site users are made with their sites."
		f.text("name", "Name", "", "lower case letters, digits, - and _")
		f.choice("shell", "Shell", s.manager(nil).Shells(), 0, "")
		f.check("sudo", "sudo", false, "may run commands as root (asks for the password)")
		f.choice("password", "Password", []string{"generate", "none"}, 0, "generated: shown once · none: SSH keys only")
		kf := f.text("key", "SSH key", "", "optional: paste a public key (ssh-ed25519 AAAA… comment)")
		kf.input.CharLimit = 16384
		s.form, s.formKind, s.mode = f, "new", modeForm
		return nil
	}
	u, ok := s.selected()
	if !ok {
		return nil
	}
	s.target = u
	switch k {
	case "enter":
		s.keysOf, s.keys, s.keysErr, s.keyCursor = &u, nil, nil, 0
		s.msg = ""
		return s.loadKeys(u)
	case "s":
		shells := s.manager(nil).Shells()
		f := newForm("Shell of "+u.Name, "Set")
		f.intro = users.Nologin + ": no SSH shell (sites' users have it)."
		f.choice("shell", "Shell", shells, max(0, slices.Index(shells, u.Shell)), "")
		s.form, s.formKind, s.mode = f, "shell", modeForm
	case "u":
		on := !u.Sudo()
		verb := "give sudo to "
		if !on {
			verb = "take sudo from "
		}
		return s.start(verb+u.Name, func(ctx context.Context, m *users.Manager, note *string) error {
			if on && u.Password == "none" {
				*note = u.Name + " has no password; sudo asks for one: set it with w."
			}
			return m.SetSudo(ctx, u, on)
		})
	case "g":
		f := newForm("Groups of "+u.Name, "Set")
		f.intro = "Supplementary groups, separated by spaces or commas (sudo, adm, www-data, …). Replaces the current ones."
		f.text("groups", "Groups", strings.Join(u.Groups, " "), "")
		s.form, s.formKind, s.mode = f, "groups", modeForm
	case "w":
		f := newForm("Password of "+u.Name, "Set")
		f.intro = "Used for sudo and the console; SSH logins with a password are off when sshd says so."
		f.text("password", "Password", "", "empty: generate one (shown once)")
		f.get("password").input.EchoMode = textinput.EchoPassword
		s.form, s.formKind, s.mode = f, "passwd", modeForm
	case "l":
		if u.Locked {
			return s.start("unlock "+u.Name, func(ctx context.Context, m *users.Manager, _ *string) error { return m.Unlock(ctx, u) })
		}
		return s.start("lock "+u.Name, func(ctx context.Context, m *users.Manager, _ *string) error { return m.Lock(ctx, u) })
	case "f":
		if u.SFTPOnly() {
			return s.start("end SFTP-only for "+u.Name, func(ctx context.Context, m *users.Manager, _ *string) error {
				return m.SFTPOff(ctx, u.Name)
			})
		}
		if len(s.sites[u.Name]) == 0 {
			s.msg, s.msgErr, s.logs = "SFTP-only is for the users of sites: "+u.Name+" owns none", true, nil
			return nil
		}
		f := newForm("SFTP-only: "+u.Name, "Turn on")
		f.intro = "SSH logins of " + u.Name + " then only give SFTP, locked into " + u.Home + "/htdocs (" +
			strings.Join(s.sites[u.Name], ", ") + "): no shell, no port forwarding. Files keep their owner, so the sites go on working. " +
			"Log in with an SSH key (enter) or a password (w): sftp " + u.Name + "@<server>"
		s.form, s.formKind, s.mode = f, "sftp", modeForm
	case "d":
		if ss := s.sites[u.Name]; len(ss) > 0 {
			s.msg, s.msgErr, s.logs = u.Name+" owns "+strings.Join(ss, ", ")+": delete the sites with their user in Sites", true, nil
			return nil
		}
		f := newForm("Delete user "+u.Name, "Delete")
		f.intro = "Removes the user and their group; running processes make it fail."
		f.check("home", "Delete "+u.Home, true, "with everything in it")
		f.text("confirm", "Type the name", "", "to confirm: "+u.Name)
		s.form, s.formKind, s.mode = f, "delete", modeForm
	}
	return nil
}

func (s *usersScreen) keysKey(k string) tea.Cmd {
	u := *s.keysOf
	s.target = u
	switch k {
	case "esc", "left":
		s.keysOf, s.msg = nil, ""
	case "up", "k":
		s.keyCursor = max(0, s.keyCursor-1)
	case "down", "j":
		s.keyCursor = max(0, min(len(s.keys)-1, s.keyCursor+1))
	case "r":
		return s.loadKeys(u)
	case "a":
		f := newForm("Add SSH key for "+u.Name, "Add")
		f.intro = "Paste one public key: the line of id_ed25519.pub (or id_rsa.pub, ≥ 2048 bits)."
		kf := f.text("key", "Key", "", "ssh-ed25519 AAAA… comment")
		kf.input.CharLimit = 16384
		s.form, s.formKind, s.mode = f, "addkey", modeForm
	case "d":
		if s.keyCursor < len(s.keys) {
			kk := s.keys[s.keyCursor]
			f := newForm("Remove SSH key of "+u.Name, "Remove")
			f.intro = kk.ShortType() + " " + kk.Fingerprint() + " " + lg.Clean(kk.Comment) + "\nThis key can't log in as " + u.Name + " any more."
			s.form, s.formKind, s.mode, s.pendingFP = f, "rmkey", modeForm, kk.Fingerprint()
		}
	}
	return nil
}

func splitGroups(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
}

func (s *usersScreen) submit() tea.Cmd {
	f, u := s.form, s.target
	switch s.formKind {
	case "sftp":
		return s.start("make "+u.Name+" SFTP-only", func(ctx context.Context, m *users.Manager, _ *string) error {
			return m.SFTPOn(ctx, u, sys.Executable())
		})
	case "new":
		name := f.val("name")
		if err := validate.User(name); err != nil {
			f.err = err.Error()
			return nil
		}
		o := users.CreateOptions{Shell: f.val("shell"), Sudo: f.on("sudo"), Key: f.val("key")}
		if o.Key != "" {
			if _, err := users.ParseKey(o.Key); err != nil {
				f.err = err.Error()
				return nil
			}
		}
		if f.val("password") == "generate" {
			o.Password = users.Password()
		}
		return s.start("create user "+name, func(ctx context.Context, m *users.Manager, note *string) error {
			if o.Password != "" {
				*note = "Password of " + name + ": " + o.Password + "  (shown only now)"
			}
			return m.Create(ctx, name, o)
		})
	case "shell":
		sh := f.val("shell")
		return s.start("shell of "+u.Name+" → "+sh, func(ctx context.Context, m *users.Manager, _ *string) error { return m.SetShell(ctx, u, sh) })
	case "groups":
		gs := splitGroups(f.val("groups"))
		return s.start("groups of "+u.Name, func(ctx context.Context, m *users.Manager, _ *string) error { return m.SetGroups(ctx, u, gs) })
	case "passwd":
		pw, shown := f.get("password").input.Value(), false
		if pw == "" {
			pw, shown = users.Password(), true
		} else if len(pw) < 8 {
			f.err = "password: at least 8 characters"
			return nil
		}
		return s.start("password of "+u.Name, func(ctx context.Context, m *users.Manager, note *string) error {
			if shown {
				*note = "Password of " + u.Name + ": " + pw + "  (shown only now)"
			}
			return m.SetPassword(ctx, u.Name, pw)
		})
	case "delete":
		if f.val("confirm") != u.Name {
			f.err = "type " + u.Name + " to confirm"
			return nil
		}
		o := users.DeleteOptions{Home: f.on("home"), Sites: s.sites[u.Name]}
		return s.start("delete user "+u.Name, func(ctx context.Context, m *users.Manager, _ *string) error { return m.Delete(ctx, u, o) })
	case "addkey":
		line := f.val("key")
		if _, err := users.ParseKey(line); err != nil {
			f.err = err.Error()
			return nil
		}
		return s.start("add SSH key for "+u.Name, func(ctx context.Context, m *users.Manager, note *string) error {
			k, err := m.AddKey(ctx, u, line)
			*note = k.ShortType() + " " + k.Fingerprint()
			return err
		})
	case "rmkey":
		fp := s.pendingFP
		return s.start("remove SSH key of "+u.Name, func(ctx context.Context, m *users.Manager, _ *string) error { return m.RemoveKey(ctx, u, fp) })
	}
	return nil
}

func (s *usersScreen) View(width, height int) string {
	switch s.mode {
	case modeForm:
		return s.form.View(width)
	case modeBusy:
		return styleSection.Render("Users") + "\n\n" + styleWarn.Render(s.busy+" …")
	}
	if s.keysOf != nil {
		return s.keysView(width, height)
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Users") + styleDim.Render(fmt.Sprintf("  UID %d+", users.MinUID)) + "\n")
	if !s.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	if s.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("Can't read /etc/passwd: "+s.loadErr.Error(), width)) + "\n")
	}
	result := resultView(s.msg, s.msgErr, s.logs, width)
	if fl := s.filter.line(width, len(s.list), len(s.all)); fl != "" {
		b.WriteString(fl + "\n")
	}
	if len(s.all) == 0 {
		b.WriteString("\nNo users yet. Press " + styleBold.Render("n") + " to create one.\n" + result)
		return b.String()
	}
	me := users.Current()
	if len(s.list) == 0 {
		return b.String() + styleDim.Render("nothing matches")
	}
	rows := make([][]string, len(s.list))
	for i, u := range s.list {
		name := u.Name
		if u.Name == me {
			name += " (you)"
		}
		shell := u.Shell
		if u.SFTPOnly() {
			shell = styleOK.Render("sftp")
		} else if !u.CanLogin() {
			shell = styleDim.Render("nologin")
		} else if i := strings.LastIndex(shell, "/"); i >= 0 {
			shell = shell[i+1:]
		}
		sudo := ""
		if u.Sudo() {
			sudo = styleWarn.Render("sudo")
		}
		keys := strconv.Itoa(u.Keys)
		if u.Keys < 0 {
			keys = styleDim.Render("?")
		}
		state := styleOK.Render("active")
		if u.Locked {
			state = styleErr.Render("locked")
		}
		pw := u.Password
		if pw == "none" {
			pw = styleDim.Render(pw)
		}
		rows[i] = []string{name, strconv.Itoa(u.UID), shell, sudo, keys, pw, state, strings.Join(s.sites[u.Name], " ")}
	}
	cols := []column{{"USER", 16}, {"UID", 5}, {"SHELL", 7}, {"SUDO", 4}, {"KEYS", 4}, {"PASSWORD", 8}, {"STATE", 6}, {"SITES", 0}}
	detail := ""
	if u, ok := s.selected(); ok {
		gs := strings.Join(u.Groups, " ")
		if gs == "" {
			gs = "–"
		}
		detail = styleDim.Render(fit("home "+u.Home+" · groups "+gs, width, 1)) + "\n"
		if u.KeysErr != "" {
			detail += styleErr.Render(fit("keys: "+firstLine(u.KeysErr), width, 1)) + "\n"
		}
	}
	tableH := max(3, height-2-countLines(detail)-countLines(result))
	b.WriteString(table(cols, rows, s.cursor, &s.offset, width, min(tableH, len(rows)+1)))
	b.WriteString("\n" + detail + result)
	return b.String()
}

func (s *usersScreen) keysView(width, height int) string {
	u := s.keysOf
	var b strings.Builder
	b.WriteString(styleSection.Render("SSH keys of "+u.Name) + "  " + styleDim.Render(u.Home+"/.ssh/authorized_keys") + "\n")
	result := resultView(s.msg, s.msgErr, s.logs, width)
	switch {
	case s.keysErr != nil:
		b.WriteString(styleErr.Render(wrap(firstLine(s.keysErr.Error()), width)) + "\n")
	case len(s.keys) == 0:
		b.WriteString("\nNo keys. Press " + styleBold.Render("a") + " to add one.\n")
		if u.SFTPOnly() {
			b.WriteString(styleDim.Render(wrap("SFTP-only: a key gives SFTP into "+u.Home+"/htdocs, nothing else.", width)) + "\n")
		} else if !u.CanLogin() {
			b.WriteString(styleDim.Render(wrap("The shell is nologin, so a key only allows SFTP/port forwarding if sshd permits it.", width)) + "\n")
		}
	default:
		rows := make([][]string, len(s.keys))
		for i, k := range s.keys {
			c := lg.Clean(k.Comment)
			if k.Options != "" {
				c += styleDim.Render(" [" + lg.Clean(k.Options) + "]")
			}
			rows[i] = []string{k.ShortType(), strconv.Itoa(k.Bits), k.Fingerprint(), c}
		}
		cols := []column{{"TYPE", 10}, {"BITS", 4}, {"FINGERPRINT", 50}, {"COMMENT", 0}}
		tableH := max(3, height-2-countLines(result))
		b.WriteString(table(cols, rows, s.keyCursor, &s.keysOff, width, min(tableH, len(rows)+1)))
	}
	b.WriteString("\n" + result)
	return b.String()
}
