package ui

import (
	"context"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/tasks"
)

var (
	kTasks     = key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "scheduled tasks"))
	kTaskNew   = key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new"))
	kTaskEdit  = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "change"))
	kTaskRun   = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "run now"))
	kTaskOnOff = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "on/off"))
	kTaskLog   = key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "output"))
	kTaskDel   = key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "delete"))
	kTaskCron  = key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "make it a task"))
)

// siteTasks is the scheduled tasks view of one site.
type siteTasks struct {
	site           sites.Site
	list           []tasks.Task
	cron           []tasks.CronJob // below the tasks in the same table
	err            error
	cursor, offset int
	log            string     // output of the selected task, when shown
	deleting       tasks.Task // asked about in the form
	adopting       tasks.CronJob
}

// cronJob is the selected cron job, if the cursor is on one.
func (tk *siteTasks) cronJob() (tasks.CronJob, bool) {
	if i := tk.cursor - len(tk.list); i >= 0 && i < len(tk.cron) {
		return tk.cron[i], true
	}
	return tasks.CronJob{}, false
}

func (s *sitesScreen) taskManager(log func(string)) *tasks.Manager {
	m := tasks.NewManager(s.deps.Runner, s.deps.Files)
	m.Log = log
	return m
}

func (s *sitesScreen) reloadTasks() {
	if s.tk == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m := s.taskManager(nil)
	s.tk.list, s.tk.err = m.List(ctx, s.tk.site.Domain)
	s.tk.cron = m.CronJobs(s.tk.site)
	s.tk.cursor = max(0, min(s.tk.cursor, len(s.tk.list)+len(s.tk.cron)-1))
}

func (s *sitesScreen) openAdoptForm(j tasks.CronJob) {
	t, err := j.Task(s.tk.site)
	if err != nil {
		s.msg, s.msgErr, s.logs = "can't move "+j.Where()+": "+err.Error(), true, nil
		return
	}
	f := newForm("Move cron job to "+s.tk.site.Domain, "Move")
	f.intro = "From " + j.Where() + ": " + cleanLines(j.Spec+" "+j.Command) + "\nThe line there becomes a comment. The task runs as " + s.tk.site.User + " in " +
		s.tk.site.Dir() + " with .env loaded; its output goes to the journal, not to a mail."
	f.text("name", "Name", t.Name, "letters, digits and -, e.g. cleanup")
	f.text("schedule", "Schedule", t.Schedule, strings.Join(tasks.Presets, " · "))
	f.text("command", "Command", cleanLines(t.Command), "")
	s.form, s.target, s.mode, s.tk.adopting = f, s.tk.site, modeForm, j
}

func (s *sitesScreen) submitAdopt() tea.Cmd {
	f, site, j := s.form, s.target, s.tk.adopting
	t := tasks.Task{Name: f.val("name"), Schedule: f.val("schedule"), Command: f.val("command")}
	if err := t.Validate(); err != nil {
		f.err = err.Error()
		return nil
	}
	return s.start("task "+t.Name+" of "+site.Domain+" from cron", func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		m := tasks.NewManager(sm.R, sm.F)
		m.Log = sm.Log
		return m.Adopt(ctx, site, j, t)
	})
}

func (s *sitesScreen) openTaskForm(site sites.Site, t tasks.Task) {
	f := newForm("Task for "+site.Domain, "Save")
	f.intro = "Runs as " + site.User + " in " + site.Dir() + " with .env loaded. A run doesn't start while the last one still runs; the output goes to the journal (l). " +
		"Schedule: a systemd calendar expression, e.g. minutely, *:0/5 (every 5 minutes), hourly, daily, Mon *-*-* 04:00. The same name changes a task."
	if site.Type == sites.PHP && t.Name == "" {
		f.choice("preset", "Preset", []string{"own command", "Laravel scheduler"}, 0, "Laravel: php artisan schedule:run every minute")
	}
	own := func() bool { return !f.has("preset") || f.val("preset") == "own command" }
	f.text("name", "Name", t.Name, "letters, digits and -, e.g. cleanup").show = own
	f.text("schedule", "Schedule", t.Schedule, strings.Join(tasks.Presets, " · ")).show = own
	f.text("command", "Command", t.Command, "e.g. ./app/shop cleanup --days 30").show = own
	s.form, s.target, s.mode = f, site, modeForm
}

func (s *sitesScreen) submitDeleteTask() tea.Cmd {
	t := s.tk.deleting
	return s.start("delete task "+t.Name, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		m := tasks.NewManager(sm.R, sm.F)
		m.Log = sm.Log
		return m.Remove(ctx, t)
	})
}

func (s *sitesScreen) submitTask() tea.Cmd {
	f, site := s.form, s.target
	t := tasks.Task{Name: f.val("name"), Schedule: f.val("schedule"), Command: f.val("command")}
	if f.has("preset") && f.val("preset") == "Laravel scheduler" {
		t = tasks.Laravel(site)
	}
	if err := t.Validate(); err != nil {
		f.err = err.Error()
		return nil
	}
	return s.start("task "+t.Name+" of "+site.Domain, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
		m := tasks.NewManager(sm.R, sm.F)
		m.Log = sm.Log
		return m.Add(ctx, site, t)
	})
}

func (s *sitesScreen) tasksKey(k string) tea.Cmd {
	tk := s.tk
	var cur tasks.Task
	has := tk.cursor < len(tk.list)
	if has {
		cur = tk.list[tk.cursor]
	}
	run := func(title string, fn func(ctx context.Context, m *tasks.Manager) error) tea.Cmd {
		return s.start(title, func(ctx context.Context, sm *sites.Manager, _ *supervisor.Manager) error {
			m := tasks.NewManager(sm.R, sm.F)
			m.Log = sm.Log
			return fn(ctx, m)
		})
	}
	switch k {
	case "esc", "left":
		if tk.log != "" {
			tk.log = ""
			return nil
		}
		s.tk = nil
	case "up", "k":
		tk.cursor, tk.log = max(0, tk.cursor-1), ""
	case "down", "j":
		tk.cursor, tk.log = max(0, min(len(tk.list)+len(tk.cron)-1, tk.cursor+1)), ""
	case "r":
		s.reloadTasks()
	case "n":
		s.openTaskForm(tk.site, tasks.Task{Schedule: "hourly"})
	case "c":
		if j, ok := tk.cronJob(); ok {
			s.openAdoptForm(j)
		}
	case "enter":
		if j, ok := tk.cronJob(); ok {
			s.openAdoptForm(j)
		} else if has {
			s.openTaskForm(tk.site, cur)
		}
	case "s":
		if has {
			return run("run "+cur.Name+" now", func(ctx context.Context, m *tasks.Manager) error { return m.RunNow(ctx, cur) })
		}
	case "e":
		if has {
			return run(map[bool]string{true: "turn off ", false: "turn on "}[cur.Enabled]+cur.Name, func(ctx context.Context, m *tasks.Manager) error {
				return m.Enable(ctx, cur, !cur.Enabled)
			})
		}
	case "d":
		if has {
			f := newForm("Delete task "+cur.Name, "Delete")
			f.intro = "Of " + tk.site.Domain + ", " + cur.Schedule + ": " + cur.Command + "\nA run going on is stopped."
			s.form, s.target, s.mode, tk.deleting = f, tk.site, modeForm, cur
		}
	case "l":
		if has {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := s.taskManager(nil).Logs(ctx, cur, 200)
			if err != nil {
				out = err.Error()
			}
			if strings.TrimSpace(out) == "" || strings.HasPrefix(out, "-- No entries --") {
				out = "no output yet"
			}
			tk.log = cleanLines(out) // the task's output is the site user's: no escape sequences to the terminal
		}
	}
	return nil
}

func (s *sitesScreen) tasksView(width, height int) string {
	tk := s.tk
	var b strings.Builder
	b.WriteString(styleSection.Render("Scheduled tasks of "+tk.site.Domain) + "  " + styleDim.Render("as "+tk.site.User+", in its folder, with .env") + "\n")
	result := resultView(s.msg, s.msgErr, s.logs, width)
	switch {
	case tk.err != nil:
		b.WriteString(styleErr.Render(wrap(tk.err.Error(), width)) + "\n")
	case len(tk.list)+len(tk.cron) == 0:
		hint := "No tasks. Press " + styleBold.Render("n") + " to add one"
		if tk.site.Type == sites.PHP {
			hint += " (the Laravel scheduler is a preset)"
		}
		b.WriteString("\n" + hint + ".\n")
	default:
		rows := make([][]string, len(tk.list))
		for i, t := range tk.list {
			on := styleOK.Render("on")
			if !t.Enabled {
				on = styleDim.Render("off")
			}
			res := styleDim.Render("never ran")
			switch {
			case t.Running:
				res = styleWarn.Render("running")
			case t.Failed():
				res = styleErr.Render(t.Result)
			case t.Result != "":
				res = styleOK.Render("ok")
			}
			rows[i] = []string{t.Name, t.Schedule, on, res, t.Command}
		}
		for _, j := range tk.cron {
			rows = append(rows, []string{styleDim.Render("(cron job)"), cleanLines(j.Spec), styleDim.Render("cron"), styleDim.Render("unknown"), cleanLines(j.Command)})
		}
		cols := []column{{"NAME", 14}, {"SCHEDULE", 16}, {"ON", 4}, {"LAST RUN", 10}, {"COMMAND", 0}}
		tableH := max(3, min(len(rows)+1, height/2))
		b.WriteString(table(cols, rows, tk.cursor, &tk.offset, width, tableH) + "\n")
		if tk.cursor < len(tk.list) {
			t := tk.list[tk.cursor]
			last := t.Last
			if last == "" {
				last = "never"
			}
			b.WriteString(styleDim.Render(fit("last "+last+" · next "+t.Next+" · unit "+t.Unit(), width, 1)) + "\n")
		}
		if j, ok := tk.cronJob(); ok {
			b.WriteString(styleDim.Render(fit("not tuimgmt's: "+j.Where()+", as "+j.User+" · c makes it a task", width, 1)) + "\n")
		}
		if tk.log != "" {
			room := max(1, height-tableH-4-countLines(result))
			lines := strings.Split(strings.TrimRight(tk.log, "\n"), "\n")
			if len(lines) > room {
				lines = lines[len(lines)-room:]
			}
			for _, l := range lines {
				b.WriteString(fit(l, width, 1) + "\n")
			}
		}
	}
	b.WriteString(result)
	return b.String()
}
