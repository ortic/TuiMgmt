package ui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/docker"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

// appsInterval is how often the Apps screen asks supervisord (a var for tests).
var appsInterval = 5 * time.Second

type (
	appsLoadedMsg struct {
		gen    int
		list   []supervisor.Program
		status map[string][]supervisor.Status
		err    error
		stErr  error
	}
	appsTickMsg   struct{ gen int }
	appsEditedMsg struct {
		prog supervisor.Program
		err  error
	}
)

var (
	kRestartAll = key.NewBinding(key.WithKeys("A"), key.WithHelp("A", "restart all"))
	kStart      = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start"))
	kStop       = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "stop"))
	kRestart    = key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "restart"))
	kDeploy     = key.NewBinding(key.WithKeys("D"), key.WithHelp("D", "deploy"))
	kRollback   = key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "rollback"))
	kEnv        = key.NewBinding(key.WithKeys("v"), key.WithHelp("v", ".env"))
	kLog        = key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "stderr log"))
	kOutLog     = key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "stdout log"))
	kBack       = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back"))
	kAppEdit    = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "edit"))
)

type appsScreen struct {
	deps           Deps
	gen            int
	list           []supervisor.Program
	all            []supervisor.Program
	filter         listFilter
	status         map[string][]supervisor.Status
	loadErr, stErr error
	loaded         bool
	cursor, offset int

	mode     screenMode
	form     *form
	target   supervisor.Program
	formKind string       // new, edit, deploy, delete
	phpSites []sites.Site // for the queue worker preset
	busy     string
	msg      string
	msgErr   bool
	logs     []string
}

func newAppsScreen(deps Deps) *appsScreen { return &appsScreen{deps: deps} }

func (a *appsScreen) Title() string { return "Apps" }
func (a *appsScreen) Init() tea.Cmd { return a.load() }
func (a *appsScreen) CapturesInput() bool {
	return a.mode == modeForm || a.mode == modeConfirm || a.filter.typing
}
func (a *appsScreen) InSubView() bool { return a.mode == modeList && a.filter.active() }

// missing tells whether Supervisor isn't installed.
func (a *appsScreen) missing() bool { return errors.Is(a.stErr, supervisor.ErrNotInstalled) }

func (a *appsScreen) applyFilter() {
	a.list = keep(a.all, func(p supervisor.Program) bool {
		return a.filter.match(p.Name, p.Site, p.User, p.Command)
	})
	a.cursor = max(0, min(a.cursor, len(a.list)-1))
}

func (a *appsScreen) Keys() []key.Binding {
	if a.filter.typing {
		return []key.Binding{kFilterIn}
	}
	switch a.mode {
	case modeForm, modeConfirm:
		return formKeys
	case modeBusy:
		return nil
	}
	if a.missing() {
		return []key.Binding{kRefresh}
	}
	// Most used first, and only what the selected app can do.
	p, ok := a.selected()
	ks := []key.Binding{kMove}
	if !ok {
		return append(ks, kNew, kRestartAll, kListFilter, kRefresh)
	}
	switch a.state(p).State {
	case "RUNNING":
		ks = append(ks, kRestart, kStop)
	case "STARTING", "BACKOFF":
		ks = append(ks, kRestart, kStop, kStart)
	default:
		ks = append(ks, kStart)
	}
	if p.Managed && (p.Binary != "" || p.Image != "") {
		ks = append(ks, kDeploy)
	}
	ks = append(ks, kLog, kOutLog, kEnv)
	if p.Managed && (p.Binary != "" || p.Image != "") {
		ks = append(ks, kRollback)
	}
	if p.Managed && (p.Site == "" || p.Kind == "queue") {
		ks = append(ks, kAppEdit)
	}
	ks = append(ks, kNew, kRestartAll, kListFilter)
	if p.Managed {
		ks = append(ks, kDelete)
	}
	return append(ks, kRefresh)
}

func (a *appsScreen) Selection() string {
	if p, ok := a.selected(); ok {
		return p.Name
	}
	return ""
}

func (a *appsScreen) load() tea.Cmd {
	d, gen := a.deps, a.gen
	return func() tea.Msg {
		_, sup := d.managers(nil)
		list, err := sup.List()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, stErr := sup.Status(ctx)
		return appsLoadedMsg{gen: gen, list: list, status: st, err: err, stErr: stErr}
	}
}

func (a *appsScreen) selected() (supervisor.Program, bool) {
	if a.cursor < 0 || a.cursor >= len(a.list) {
		return supervisor.Program{}, false
	}
	return a.list[a.cursor], true
}

func (a *appsScreen) state(p supervisor.Program) supervisor.Status {
	if st := a.status[p.Name]; len(st) > 0 {
		s := st[0]
		running := 0
		for _, x := range st {
			if x.State == "RUNNING" {
				running++
			}
		}
		if len(st) > 1 {
			s.Detail = fmt.Sprintf("%d of %d running", running, len(st))
		}
		return s
	}
	return supervisor.Status{}
}

func (a *appsScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case appsLoadedMsg:
		if msg.gen != a.gen {
			return a, nil
		}
		a.all, a.status, a.loadErr, a.stErr, a.loaded = msg.list, msg.status, msg.err, msg.stErr, true
		a.applyFilter()
		a.cursor = max(0, min(a.cursor, len(a.list)-1))
		gen := a.gen
		return a, tea.Tick(appsInterval, func(time.Time) tea.Msg { return appsTickMsg{gen: gen} })
	case appsTickMsg:
		if msg.gen != a.gen {
			return a, nil
		}
		return a, a.load()
	case dataChangedMsg:
		a.gen++
		return a, a.load()
	case appsEditedMsg:
		if msg.err != nil {
			a.mode, a.msg, a.msgErr, a.logs = modeList, "editor: "+msg.err.Error(), true, nil
			return a, nil
		}
		p := msg.prog
		return a, a.start("apply .env of "+p.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			changed, err := sup.Apply(ctx, p)
			if err == nil && !changed {
				sup.Log("the environment didn't change")
			}
			return err
		})
	case opMsg:
		if msg.owner != "apps" {
			return a, nil
		}
		a.mode, a.logs, a.msgErr = modeList, msg.logs, msg.err != nil
		if msg.err != nil {
			a.msg = msg.title + ": " + msg.err.Error()
		} else {
			a.msg = msg.title + ": done"
		}
		return a, func() tea.Msg { return dataChangedMsg{} }
	case tea.KeyMsg:
		return a, a.key(msg)
	}
	return a, nil
}

func (a *appsScreen) start(title string, fn func(context.Context, *sites.Manager, *supervisor.Manager) error) tea.Cmd {
	a.mode, a.busy, a.msg = modeBusy, title, ""
	return runOp(a.deps, "apps", title, fn)
}

func (a *appsScreen) key(msg tea.KeyMsg) tea.Cmd {
	if a.mode == modeList {
		if h, ch, cmd := a.filter.key(msg); h {
			if ch {
				a.applyFilter()
			}
			return cmd
		}
	}
	switch a.mode {
	case modeForm, modeConfirm:
		act, cmd := a.form.Update(msg)
		switch act {
		case formCancel:
			a.mode = modeList
		case formSubmit:
			return a.submit()
		}
		return cmd
	case modeBusy:
		return nil
	}
	k := msg.String()
	if a.missing() && k != "r" {
		return nil // nothing here works without it
	}
	switch k {
	case "up", "k":
		a.cursor = max(0, a.cursor-1)
		return nil
	case "down", "j":
		a.cursor = max(0, min(len(a.list)-1, a.cursor+1))
		return nil
	case "r":
		a.gen++
		return a.load()
	case "A":
		return a.start("restart all apps", func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			ps, err := sup.List()
			if err != nil {
				return err
			}
			var errs []error
			for _, p := range ps {
				if p.Managed {
					errs = append(errs, sup.Control(ctx, "restart", p.Name))
				}
			}
			return errors.Join(errs...)
		})
	case "n":
		a.openNew()
		return nil
	}
	p, ok := a.selected()
	if !ok {
		return nil
	}
	switch k {
	case "s", "x", "t":
		action := map[string]string{"s": "start", "x": "stop", "t": "restart"}[k]
		return a.start(action+" "+p.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			return sup.Control(ctx, action, p.Name)
		})
	case "D":
		if !p.Managed || (p.Binary == "" && p.Image == "") {
			a.msg, a.msgErr, a.logs = "only apps of sites made by tuimgmt can be deployed", true, nil
			return nil
		}
		a.openDeploy(p)
	case "b":
		if p.Managed && p.Image != "" {
			f := newForm("Roll back "+p.Name, "Roll back")
			f.intro = "Swaps the image " + p.Image + " with the one the last deploy replaced (" + docker.PrevTag(p.Name) + ") and restarts the app. Rolling back again goes forward again."
			a.form, a.target, a.formKind, a.mode = f, p, "rollback", modeForm
			return nil
		}
		if !p.Managed || p.Binary == "" {
			a.msg, a.msgErr, a.logs = "only apps of sites made by tuimgmt have a previous binary", true, nil
			return nil
		}
		if !a.deps.Files.Exists(p.Binary + ".prev") {
			a.msg, a.msgErr, a.logs = "there is no previous binary ("+p.Binary+".prev): it is kept from the next deploy on", true, nil
			return nil
		}
		f := newForm("Roll back "+p.Name, "Roll back")
		f.intro = "Swaps " + p.Binary + " with " + p.Binary + ".prev and restarts the app. Rolling back again goes forward again."
		a.form, a.target, a.formKind, a.mode = f, p, "rollback", modeForm
	case "e":
		if !p.Managed {
			a.msg, a.msgErr, a.logs = "tuimgmt didn't make "+p.Name+"; edit "+p.Conf+" by hand", true, nil
			return nil
		}
		if p.Site != "" && p.Kind != "queue" {
			a.msg, a.msgErr, a.logs = p.Name+" is the app of "+p.Site+": change its port on the Sites screen (c)", true, nil
			return nil
		}
		a.openEdit(p)
	case "v":
		return a.editEnv(p)
	case "l", "o":
		return a.showLog(p, k == "l")
	case "d":
		if !p.Managed {
			a.msg, a.msgErr, a.logs = "tuimgmt didn't make "+p.Name+"; remove "+p.Conf+" by hand", true, nil
			return nil
		}
		a.openDelete(p)
	}
	return nil
}

func (a *appsScreen) showLog(p supervisor.Program, stderr bool) tea.Cmd {
	file, which := p.OutLog(), "stdout"
	if stderr {
		file, which = p.ErrLog(), "stderr"
	}
	return func() tea.Msg { return openLogMsg{path: file, title: p.Name + " " + which} }
}

func (a *appsScreen) editEnv(p supervisor.Program) tea.Cmd {
	if !p.Managed || p.EnvFile == "" {
		a.msg, a.msgErr, a.logs = p.Name+" has no .env file", true, nil
		return nil
	}
	if a.deps.DryRun {
		a.msg, a.msgErr, a.logs = "dry run: "+p.EnvFile+" isn't edited", true, nil
		return nil
	}
	editor := findEditor()
	if editor == "" {
		a.msg, a.msgErr, a.logs = "no editor found; set $EDITOR or install nano", true, nil
		return nil
	}
	// Like sudoedit: root's editor works on a private copy; the result is
	// written back as the user (the folder is theirs, so are its symlinks).
	var content []byte
	if uf, ok := a.deps.Files.(sys.UserFileReader); ok {
		b, err := uf.ReadUserFile(p.EnvFile, p.User)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			a.msg, a.msgErr, a.logs = err.Error(), true, nil
			return nil
		}
		content = b
	}
	tmp, err := os.CreateTemp("", "tuimgmt-env-*.env")
	if err != nil {
		a.msg, a.msgErr, a.logs = err.Error(), true, nil
		return nil
	}
	_, err = tmp.Write(content)
	tmp.Close()
	if err != nil {
		os.Remove(tmp.Name())
		a.msg, a.msgErr, a.logs = err.Error(), true, nil
		return nil
	}
	r := a.deps.Runner
	return tea.ExecProcess(exec.Command(editor, tmp.Name()), func(err error) tea.Msg {
		defer os.Remove(tmp.Name())
		if err != nil {
			return appsEditedMsg{prog: p, err: err}
		}
		edited, err := os.ReadFile(tmp.Name())
		if err != nil || string(edited) == string(content) {
			return appsEditedMsg{prog: p, err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err = sys.AsUser(ctx, r, p.User, string(edited),
			`set -e; umask 077; t=$(mktemp "$1.XXXXXX"); cat > "$t"; chmod 600 -- "$t"; mv -f -- "$t" "$1"`, p.EnvFile)
		return appsEditedMsg{prog: p, err: err}
	})
}

// findEditor is $EDITOR or the first of editor (Debian's alternative),
// nano, vim, vi that is installed; "" when there is none.
func findEditor() string {
	if e := os.Getenv("EDITOR"); e != "" {
		return e
	}
	for _, e := range []string{"editor", "nano", "vim", "vi"} {
		if _, err := exec.LookPath(e); err == nil {
			return e
		}
	}
	return ""
}

func (a *appsScreen) openDeploy(p supervisor.Program) {
	f := newForm("Deploy "+p.Name, "Deploy")
	if p.Image != "" {
		f.intro = "A file made with docker save (upload it first, e.g. docker save " + p.Image + " | ssh server 'cat > /tmp/app.tar'), an image built on this server (ki:new), or one to pull from a registry; empty: " + p.Image +
			". Without this form: docker save " + p.Image + " | ssh server sudo tuimgmt app deploy " + p.Name + " -. The new image becomes " + p.Image +
			"; if the app doesn't come up, the previous one is put back."
		f.text("src", "Image", "", "/path/to/image.tar or registry.example.com/app:1.2")
		a.form, a.target, a.formKind, a.mode = f, p, "deploy", modeForm
		return
	}
	f.intro = "Upload the new binary first, e.g. scp target/release/app server:/tmp/app (or skip this form: ssh server sudo tuimgmt app deploy " + p.Name + " - < target/release/app). tuimgmt copies it to " +
		p.Binary + ", restarts the app and checks it; if the app doesn't come up, the previous binary is put back."
	f.text("src", "New binary", p.Binary+".new", "absolute path on this server")
	a.form, a.target, a.formKind, a.mode = f, p, "deploy", modeForm
}

const presetQueue = "Laravel queue worker"

func (a *appsScreen) openNew() {
	f := newForm("New program", "Create")
	f.intro = "A Supervisor program that isn't the app of a site, e.g. a worker. Apps of sites are made on the Sites screen."
	a.phpSites = nil
	if sm, _ := a.deps.managers(nil); sm != nil {
		if ss, err := sm.List(); err == nil {
			for _, s := range ss {
				if s.Managed && s.Type == sites.PHP {
					a.phpSites = append(a.phpSites, s)
				}
			}
		}
	}
	generic := func() bool { return true }
	if len(a.phpSites) > 0 {
		names := make([]string, len(a.phpSites))
		for i, s := range a.phpSites {
			names[i] = s.Domain
		}
		kind := f.choice("kind", "Kind", []string{"program", presetQueue}, 0, "")
		generic = func() bool { return kind.options[kind.sel] == "program" }
		queue := func() bool { return !generic() }
		f.choice("site", "PHP site", names, 0, "php artisan queue:work in its folder, as its user").show = queue
		f.text("queue", "Queues", "default", "comma-separated, in order of priority").show = queue
	}
	f.text("name", "Name", "", "letters, digits, - and _").show = generic
	f.text("user", "Run as user", "", "an existing Linux user, not root").show = generic
	f.text("command", "Command", "", "absolute path and arguments").show = generic
	f.text("dir", "Directory", "", "working directory (optional)").show = generic
	f.text("procs", "Processes", "1", "how many copies run (1–32)")
	a.form, a.formKind, a.mode = f, "new", modeForm
}

func (a *appsScreen) openEdit(p supervisor.Program) {
	f := newForm("Edit program "+p.Name, "Save")
	f.intro = "Writes " + p.Conf + " again; Supervisor restarts the program if anything changed."
	if p.Kind != "queue" {
		f.text("user", "Run as user", p.User, "an existing Linux user, not root")
	}
	f.text("command", "Command", p.Command, "absolute path and arguments")
	f.text("dir", "Directory", p.Directory, "working directory (optional)")
	f.text("procs", "Processes", strconv.Itoa(max(1, p.Numprocs)), "how many copies run (1–32)")
	stop := p.StopWait
	if stop == 0 {
		stop = 15
	}
	f.text("stop", "Stop wait", strconv.Itoa(stop), "seconds a stop waits for the program before killing it")
	a.form, a.target, a.formKind, a.mode = f, p, "edit", modeForm
}

// checkUser refuses root and unknown users for a program.
func checkUser(ctx context.Context, sup *supervisor.Manager, user string) error {
	res, err := sup.R.Query(ctx, "id", "-u", user)
	if err != nil {
		return fmt.Errorf("no user %s", user)
	}
	if strings.TrimSpace(res.Stdout) == "0" {
		return fmt.Errorf("programs don't run as root here")
	}
	return nil
}

func (a *appsScreen) openDelete(p supervisor.Program) {
	f := newForm("Delete program "+p.Name, "Delete")
	f.intro = "Stops the program and removes " + p.Conf + ". Files stay."
	if p.Site != "" {
		f.intro += " The site " + p.Site + " then answers 502 until the program is back; delete the site on the Sites screen instead to remove both."
	}
	f.text("confirm", "Type the name", "", "to confirm: "+p.Name)
	a.form, a.target, a.formKind, a.mode = f, p, "delete", modeConfirm
}

func (a *appsScreen) submit() tea.Cmd {
	f, p := a.form, a.target
	switch a.formKind {
	case "deploy":
		src := f.val("src")
		return a.start("deploy "+p.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			return sup.Deploy(ctx, p, src)
		})
	case "rollback":
		return a.start("roll back "+p.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			return sup.Rollback(ctx, p)
		})
	case "delete":
		if f.val("confirm") != p.Name {
			f.err = "type " + p.Name + " to confirm"
			return nil
		}
		return a.start("delete "+p.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			return sup.Remove(ctx, p)
		})
	case "edit":
		n, err1 := strconv.Atoi(f.val("procs"))
		stop, err2 := strconv.Atoi(f.val("stop"))
		if err1 != nil || err2 != nil || stop < 1 {
			f.err = "processes and stop wait must be numbers"
			return nil
		}
		np := p
		if p.Kind != "queue" {
			np.User = f.val("user")
		}
		np.Command, np.Directory, np.Numprocs, np.StopWait = f.val("command"), f.val("dir"), n, stop
		if stop == 15 && p.StopWait == 0 {
			np.StopWait = 0
		}
		if err := np.Validate(); err != nil {
			f.err = err.Error()
			return nil
		}
		return a.start("save "+np.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			if err := checkUser(ctx, sup, np.User); err != nil {
				return err
			}
			changed, err := sup.Apply(ctx, np)
			if err == nil && !changed {
				sup.Log("nothing changed")
			}
			return err
		})
	case "new":
		n, err := strconv.Atoi(f.val("procs"))
		if err != nil {
			f.err = "processes must be a number"
			return nil
		}
		np := supervisor.Program{Name: f.val("name"), User: f.val("user"), Command: f.val("command"),
			Directory: f.val("dir"), Numprocs: n, Managed: true}
		if len(a.phpSites) > 0 && f.val("kind") == presetQueue {
			site := a.phpSites[f.get("site").sel]
			if err := sites.ValidQueue(f.val("queue")); err != nil {
				f.err = err.Error()
				return nil
			}
			np = site.QueueProgram(n, f.val("queue"))
		}
		if err := np.Validate(); err != nil {
			f.err = err.Error()
			return nil
		}
		for _, e := range a.all {
			if e.Name == np.Name {
				f.err = "a program " + np.Name + " exists already"
				return nil
			}
		}
		return a.start("create "+np.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			if err := checkUser(ctx, sup, np.User); err != nil {
				return err
			}
			_, err := sup.Apply(ctx, np)
			return err
		})
	}
	return nil
}

func (a *appsScreen) View(width, height int) string {
	switch a.mode {
	case modeForm, modeConfirm:
		return a.form.View(width)
	case modeBusy:
		return styleSection.Render("Apps") + "\n\n" + styleWarn.Render(a.busy+" …")
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Apps (Supervisor)") + "\n")
	if !a.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	if a.missing() {
		b.WriteString("\n" + wrap("Supervisor isn't installed on this server. It runs the apps behind the sites. The setup installs it, so either the setup didn't run here or the package was removed later. Install it with", width) +
			"\n\n  " + styleBold.Render("sudo apt install supervisor") + "\n\n" +
			wrap("Static sites, redirects and PHP sites work without it.", width) + "\n")
		b.WriteString(resultView(a.msg, a.msgErr, a.logs, width))
		return b.String()
	}
	if a.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("Can't read /etc/supervisor/conf.d: "+a.loadErr.Error(), width)) + "\n")
	}
	if a.stErr != nil {
		b.WriteString(styleErr.Render(wrap("supervisorctl: "+firstLine(a.stErr.Error()), width)) + "\n")
	}
	if fl := a.filter.line(width, len(a.list), len(a.all)); fl != "" {
		b.WriteString(fl + "\n")
	}
	if len(a.all) == 0 {
		b.WriteString("\nNo programs yet. Apps are made with their site (Sites, n); " + styleBold.Render("n") + " here makes a program without a site.\n")
		b.WriteString(resultView(a.msg, a.msgErr, a.logs, width))
		return b.String()
	}
	if len(a.list) == 0 {
		return b.String() + styleDim.Render("nothing matches")
	}
	rows := make([][]string, len(a.list))
	for i, p := range a.list {
		st := a.state(p)
		info := st.Uptime
		if st.PID > 0 {
			info = fmt.Sprintf("pid %d, %s", st.PID, st.Uptime)
		}
		if st.Detail != "" && info == "" {
			info = st.Detail
		}
		port := ""
		if p.Port > 0 {
			port = strconv.Itoa(p.Port)
		}
		site := p.Site
		if !p.Managed {
			site = styleDim.Render("unmanaged")
		}
		rows[i] = []string{p.Name, stateStyle(st.State), port, site, info}
	}
	result := resultView(a.msg, a.msgErr, a.logs, width)
	detail := a.detailView(width)
	tableH := max(3, height-1-countLines(detail)-countLines(result)-1)
	b.WriteString(table([]column{{"NAME", 18}, {"STATE", 8}, {"PORT", 5}, {"SITE", 18}, {"", 0}}, rows, a.cursor, &a.offset, width, min(tableH, len(rows)+1)))
	b.WriteString("\n" + detail + result)
	return b.String()
}

func (a *appsScreen) detailView(width int) string {
	p, ok := a.selected()
	if !ok {
		return ""
	}
	row := func(k, v string) string { return styleDim.Render(fmt.Sprintf("%-9s", k)) + " " + v + "\n" }
	var b strings.Builder
	b.WriteString(row("Command", p.Command))
	if p.Image != "" {
		b.WriteString(row("Image", p.Image+styleDim.Render(" (container "+docker.ContainerName(p.Name)+", host network)")))
	}
	b.WriteString(row("User", p.User))
	if p.EnvFile != "" {
		b.WriteString(row("Env", p.EnvFile+styleDim.Render(" (v to edit)")))
	}
	if p.Managed {
		b.WriteString(row("Logs", p.OutLog()+", "+p.ErrLog()))
	}
	st := a.state(p)
	if p.Binary != "" && st.State != "RUNNING" {
		if !a.deps.Files.Exists(p.Binary) {
			b.WriteString(styleWarn.Render(wrap("No binary yet at "+p.Binary+": upload it and press D to deploy.", width)) + "\n")
		}
	}
	if st.State == "FATAL" || st.State == "BACKOFF" {
		b.WriteString(styleErr.Render(wrap(st.State+": "+st.Detail+" — press l for the error log.", width)) + "\n")
	}
	return b.String()
}
