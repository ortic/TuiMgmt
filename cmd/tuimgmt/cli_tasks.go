package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"tuimgmt/internal/logs"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/tasks"
)

// runTask is `tuimgmt task …`.
func runTask(args []string) error {
	usage := errors.New(`usage: tuimgmt task list [<domain>]
  add <domain> <name> --schedule S --command C    runs C as the site user in the site's folder with .env loaded
      S: a systemd calendar expression: minutely, hourly, daily, *:0/5 (every 5 min), Mon *-*-* 04:00 …
      the same name again changes the task
  add <domain> scheduler --laravel                php artisan schedule:run every minute (PHP sites)
  adopt <domain> <name> [--cron FILE:LINE]        makes a cron job of the site (see list) a task; its line
      becomes a comment (--schedule and --command replace the translated ones)
  rm | run | log | enable | disable <domain> <name>`)
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("task "+args[0], flag.ExitOnError)
	schedule := fs.String("schedule", "", "add: when it runs")
	command := fs.String("command", "", "add: what it runs")
	laravel := fs.Bool("laravel", false, "add: the Laravel scheduler")
	cronAt := fs.String("cron", "", "adopt: file:line of the cron job")
	lines := fs.Int("lines", 50, "log: number of lines")
	pos := parseInterspersed(fs, args[1:])
	sm, _, _ := managers(false)
	tm := tasks.NewManager(sm.R, sm.F)
	tm.Log = func(l string) { fmt.Println("  " + l) }
	site := func(d string) (sites.Site, error) {
		s, ok := sm.Get(d)
		if !ok {
			return s, fmt.Errorf("no site %s", d)
		}
		return s, nil
	}
	if args[0] == "list" {
		d := ""
		if len(pos) > 0 {
			d = pos[0]
		}
		ts, err := tm.List(ctx, d)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "SITE\tNAME\tSCHEDULE\tON\tLAST\tRESULT\tCOMMAND")
		for _, t := range ts {
			on := map[bool]string{true: "on", false: "off"}[t.Enabled]
			last, res := t.Last, t.Result
			if last == "" {
				last, res = "never", "-"
			}
			if t.Running {
				res = "running"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Site, t.Name, t.Schedule, on, last, res, t.Command)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		return listCron(sm, tm, d)
	}
	if len(pos) != 2 {
		return usage
	}
	s, err := site(pos[0])
	if err != nil {
		return err
	}
	if args[0] == "add" {
		t := tasks.Task{Name: pos[1], Schedule: *schedule, Command: *command}
		if *laravel {
			if s.Type != sites.PHP {
				return errors.New("--laravel: only for PHP sites")
			}
			t = tasks.Laravel(s)
			t.Name = pos[1]
		}
		err := tm.Add(ctx, s, t)
		audit(false, "task add "+s.Domain+" "+t.Name, err)
		if err == nil {
			fmt.Printf("task %s of %s runs %s; its output: tuimgmt task log %s %s\n", t.Name, s.Domain, t.Schedule, s.Domain, t.Name)
		}
		return err
	}
	if args[0] == "adopt" {
		j, err := pickCron(tm.CronJobs(s), *cronAt)
		if err != nil {
			return err
		}
		t, err := j.Task(s)
		if err != nil {
			return fmt.Errorf("can't move %s: %w", j.Where(), err)
		}
		t.Name = pos[1]
		if *schedule != "" {
			t.Schedule = *schedule
		}
		if *command != "" {
			t.Command = *command
		}
		err = tm.Adopt(ctx, s, j, t)
		audit(false, "task adopt "+s.Domain+" "+t.Name+" from "+j.Where(), err)
		if err == nil {
			fmt.Printf("task %s of %s runs %s: %s\n", t.Name, s.Domain, t.Schedule, t.Command)
		}
		return err
	}
	t, err := tm.Get(ctx, s.Domain, pos[1])
	if err != nil {
		return err
	}
	switch args[0] {
	case "rm":
		err = tm.Remove(ctx, t)
	case "run":
		err = tm.RunNow(ctx, t)
		if err == nil {
			fmt.Println("started; its output: tuimgmt task log", s.Domain, t.Name)
		}
	case "enable", "disable":
		err = tm.Enable(ctx, t, args[0] == "enable")
	case "log":
		out, err := tm.Logs(ctx, t, *lines)
		fmt.Print(out)
		return err
	default:
		return usage
	}
	audit(false, "task "+args[0]+" "+s.Domain+" "+t.Name, err)
	return err
}

// listCron prints the sites' cron jobs, which aren't tuimgmt's.
func listCron(sm *sites.Manager, tm *tasks.Manager, domain string) error {
	ss, err := sm.List()
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	n := 0
	for _, s := range ss {
		if !s.Managed || domain != "" && s.Domain != domain {
			continue
		}
		for _, j := range tm.CronJobs(s) {
			if n++; n == 1 {
				fmt.Fprintln(w, "\nCron jobs, not tuimgmt's (tuimgmt task adopt makes one a task):\nSITE\tWHERE\tUSER\tSCHEDULE\tCOMMAND")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.Domain, j.Where(), j.User, logs.Clean(j.Spec), logs.Clean(j.Command))
		}
	}
	return w.Flush()
}

// pickCron finds the job at file:line; without it there must be only one.
func pickCron(js []tasks.CronJob, at string) (tasks.CronJob, error) {
	if at == "" && len(js) == 1 {
		return js[0], nil
	}
	if i := slices.IndexFunc(js, func(j tasks.CronJob) bool { return j.Where() == at }); i >= 0 {
		return js[i], nil
	}
	var all []string
	for _, j := range js {
		all = append(all, j.Where())
	}
	if len(all) == 0 {
		return tasks.CronJob{}, errors.New("the site has no cron jobs")
	}
	return tasks.CronJob{}, errors.New("choose one with --cron: " + strings.Join(all, ", "))
}
