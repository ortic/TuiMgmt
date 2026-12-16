package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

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
		return w.Flush()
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
