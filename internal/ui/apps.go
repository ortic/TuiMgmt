package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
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
	appsLogMsg    struct{ title, text string }
	appsEditedMsg struct {
		prog supervisor.Program
		err  error
	}
)

var (
	kStart   = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start"))
	kStop    = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "stop"))
	kRestart = key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "restart"))
	kDeploy  = key.NewBinding(key.WithKeys("D"), key.WithHelp("D", "deploy"))
	kEnv     = key.NewBinding(key.WithKeys("v"), key.WithHelp("v", ".env"))
	kLog     = key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "log"))
	kBack    = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back"))
	kOut     = key.NewBinding(key.WithKeys("o"), key.WithHelp("o/l", "stdout/stderr"))
)

type appsScreen struct {
	deps           Deps
	gen            int
	list           []supervisor.Program
	status         map[string][]supervisor.Status
	loadErr, stErr error
	loaded         bool
	cursor, offset int

	mode     screenMode
	form     *form
	target   supervisor.Program
	formKind string // new, deploy, delete
	busy     string
	msg      string
	msgErr   bool
	logs     []string
	text     appsLogMsg
}

func newAppsScreen(deps Deps) *appsScreen { return &appsScreen{deps: deps} }

func (a *appsScreen) Title() string       { return "Apps" }
func (a *appsScreen) Init() tea.Cmd       { return a.load() }
func (a *appsScreen) CapturesInput() bool { return a.mode == modeForm || a.mode == modeConfirm }
func (a *appsScreen) InSubView() bool     { return a.mode == modeText }

func (a *appsScreen) Keys() []key.Binding {
	switch a.mode {
	case modeForm, modeConfirm:
		return formKeys
	case modeBusy:
		return nil
	case modeText:
		return []key.Binding{kOut, kRefresh, kBack}
	}
	return []key.Binding{kMove, kStart, kStop, kRestart, kDeploy, kEnv, kLog, kNew, kDelete}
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
		a.list, a.status, a.loadErr, a.stErr, a.loaded = msg.list, msg.status, msg.err, msg.stErr, true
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
	case appsLogMsg:
		a.text, a.mode = msg, modeText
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
	case modeText:
		switch msg.String() {
		case "esc", "q":
			a.mode = modeList
		case "o":
			return a.showLog(a.target, false)
		case "l":
			return a.showLog(a.target, true)
		case "r":
			return a.showLog(a.target, strings.Contains(a.text.title, "stderr"))
		}
		return nil
	}
	k := msg.String()
	switch k {
	case "up", "k":
		a.cursor = max(0, a.cursor-1)
		return nil
	case "down", "j":
		a.cursor = min(len(a.list)-1, a.cursor+1)
		return nil
	case "r":
		a.gen++
		return a.load()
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
		if !p.Managed || p.Binary == "" {
			a.msg, a.msgErr, a.logs = "only apps of sites made by tuimgmt can be deployed", true, nil
			return nil
		}
		a.openDeploy(p)
	case "v":
		return a.editEnv(p)
	case "l":
		a.target = p
		return a.showLog(p, true)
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
	r := a.deps.Runner
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := r.Query(ctx, "tail", "-n", "200", file)
		text := res.Stdout
		if err != nil {
			text = err.Error()
		} else if strings.TrimSpace(text) == "" {
			text = "(empty)"
		}
		return appsLogMsg{title: p.Name + " " + which + " · " + file, text: text}
	}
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
	editor := os.Getenv("EDITOR")
	for _, e := range []string{"editor", "nano", "vim", "vi"} { // editor: Debian's alternative
		if editor != "" {
			break
		}
		if _, err := exec.LookPath(e); err == nil {
			editor = e
		}
	}
	if editor == "" {
		a.msg, a.msgErr, a.logs = "no editor found; set $EDITOR or install nano", true, nil
		return nil
	}
	return tea.ExecProcess(exec.Command(editor, p.EnvFile), func(err error) tea.Msg {
		return appsEditedMsg{prog: p, err: err}
	})
}

func (a *appsScreen) openDeploy(p supervisor.Program) {
	f := newForm("Deploy "+p.Name, "Deploy")
	f.intro = "Upload the new binary first, e.g. scp target/release/app server:/tmp/app. tuimgmt copies it to " +
		p.Binary + ", restarts the app and checks it; if the app doesn't come up, the previous binary is put back."
	f.text("src", "New binary", p.Binary+".new", "absolute path on this server")
	a.form, a.target, a.formKind, a.mode = f, p, "deploy", modeForm
}

func (a *appsScreen) openNew() {
	f := newForm("New program", "Create")
	f.intro = "A Supervisor program that isn't the app of a site, e.g. a queue worker. Apps of sites are made on the Sites screen."
	f.text("name", "Name", "", "letters, digits, - and _")
	f.text("user", "Run as user", "", "an existing Linux user, not root")
	f.text("command", "Command", "", "absolute path and arguments")
	f.text("dir", "Directory", "", "working directory (optional)")
	f.text("procs", "Processes", "1", "how many copies run (1–32)")
	a.form, a.formKind, a.mode = f, "new", modeForm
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
	case "delete":
		if f.val("confirm") != p.Name {
			f.err = "type " + p.Name + " to confirm"
			return nil
		}
		return a.start("delete "+p.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			return sup.Remove(ctx, p)
		})
	case "new":
		n, err := strconv.Atoi(f.val("procs"))
		if err != nil {
			f.err = "processes must be a number"
			return nil
		}
		np := supervisor.Program{Name: f.val("name"), User: f.val("user"), Command: f.val("command"),
			Directory: f.val("dir"), Numprocs: n, Managed: true}
		if err := np.Validate(); err != nil {
			f.err = err.Error()
			return nil
		}
		for _, e := range a.list {
			if e.Name == np.Name {
				f.err = "a program " + np.Name + " exists already"
				return nil
			}
		}
		return a.start("create "+np.Name, func(ctx context.Context, _ *sites.Manager, sup *supervisor.Manager) error {
			res, err := sup.R.Query(ctx, "id", "-u", np.User)
			if err != nil {
				return fmt.Errorf("no user %s", np.User)
			}
			if strings.TrimSpace(res.Stdout) == "0" {
				return fmt.Errorf("programs don't run as root here")
			}
			_, err = sup.Apply(ctx, np)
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
	case modeText:
		lines := strings.Split(strings.TrimRight(a.text.text, "\n"), "\n")
		room := max(1, height-2)
		if len(lines) > room {
			lines = lines[len(lines)-room:]
		}
		return styleSection.Render(a.text.title) + "\n\n" + strings.Join(lines, "\n")
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Apps (Supervisor)") + "\n")
	if !a.loaded {
		return b.String() + styleDim.Render("Loading…")
	}
	if a.loadErr != nil {
		b.WriteString(styleErr.Render(wrap("Can't read /etc/supervisor/conf.d: "+a.loadErr.Error(), width)) + "\n")
	}
	if a.stErr != nil {
		b.WriteString(styleErr.Render(wrap("supervisorctl: "+firstLine(a.stErr.Error()), width)) + "\n")
	}
	if len(a.list) == 0 {
		b.WriteString("\nNo programs yet. Apps are made with their site (Sites, n); " + styleBold.Render("n") + " here makes a program without a site.\n")
		b.WriteString(resultView(a.msg, a.msgErr, a.logs, width))
		return b.String()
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
