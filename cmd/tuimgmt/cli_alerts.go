package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"tuimgmt/internal/alerts"
	"tuimgmt/internal/backup"
	"tuimgmt/internal/sys"
)

// runAlerts is `tuimgmt alerts …`.
func runAlerts(args []string) error {
	usage := errors.New(`usage: tuimgmt alerts set <webhook URL> [--format json|text]
      json: {"text": …, "content": …} for Slack, Discord, Mattermost, Rocket.Chat; text: plain text (ntfy)
      checks every 5 minutes; a message goes out when a problem appears or is resolved
  off | test | status | check (what the timer runs)`)
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("alerts "+args[0], flag.ExitOnError)
	format := fs.String("format", "json", "set: json or text")
	pos := parseInterspersed(fs, args[1:])
	sm, sup, _ := managers(false)
	am := alerts.NewManager(sm.R, sm.F)
	am.Log = func(l string) { fmt.Println("  " + l) }
	problems := func(ctx context.Context) []alerts.Problem {
		return alerts.Problems(alerts.Gather(ctx, sm.R, sup, sm.Certs, backup.NewManager(sm.R, sm.F, sm.DB)))
	}
	switch args[0] {
	case "set":
		if len(pos) != 1 {
			return usage
		}
		c := alerts.Config{URL: pos[0], Format: *format}
		if err := c.Validate(); err != nil {
			return err
		}
		tctx, tcancel := context.WithTimeout(ctx, 20*time.Second)
		defer tcancel()
		if err := am.Send(tctx, c, "tuimgmt on "+am.Host+": alerts are on"); err != nil {
			return fmt.Errorf("test message: %w (nothing saved)", err)
		}
		err := am.Set(ctx, c, sys.Executable())
		audit(false, "alerts set "+c.Host(), err)
		if err == nil {
			fmt.Printf("alerts go to %s; a test message was sent\n", c.Host())
		}
		return err
	case "off":
		err := am.Off(ctx)
		audit(false, "alerts off", err)
		return err
	case "test":
		c, ok := am.Config()
		if !ok {
			return errors.New("alerts are off")
		}
		ps := problems(ctx)
		msg := "tuimgmt on " + am.Host + ": test message; nothing is wrong"
		if len(ps) > 0 {
			msg = alerts.Message(am.Host, ps, nil) + "\n(test message: these are the current problems)"
		}
		return am.Send(ctx, c, msg)
	case "status":
		c, ok := am.Config()
		if ok {
			fmt.Printf("alerts go to %s (%s), every 5 minutes\n", c.Host(), c.Format)
		} else {
			fmt.Println("alerts are off")
		}
		ps := problems(ctx)
		if len(ps) == 0 {
			fmt.Println("no problems")
		}
		for _, p := range ps {
			fmt.Println("⚠", p.Text)
		}
		return nil
	case "check":
		added, resolved, err := am.Check(ctx, problems(ctx))
		for _, p := range added {
			fmt.Println("⚠", p.Text)
		}
		for _, p := range resolved {
			fmt.Println("✓ resolved:", p.Text)
		}
		return err
	}
	return usage
}
