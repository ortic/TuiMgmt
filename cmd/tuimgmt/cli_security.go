package main

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"tuimgmt/internal/attacks"
	"tuimgmt/internal/fail2ban"
	"tuimgmt/internal/firewall"
	"tuimgmt/internal/logs"
	"tuimgmt/internal/sys"
)

// runFW is `tuimgmt fw list|allow|deny|limit|reject|rm|enable|disable`.
func runFW(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tuimgmt fw list | allow|deny|limit|reject --port P [--proto tcp|udp|any] [--from IP] [--comment C] | rm <num> | enable | disable")
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("fw "+args[0], flag.ExitOnError)
	port := fs.String("port", "", "port or range (8000:8100)")
	proto := fs.String("proto", "tcp", "tcp, udp or any")
	from := fs.String("from", "", "IP or range; empty: anywhere")
	comment := fs.String("comment", "", "comment")
	_ = fs.Parse(args[1:])
	m := firewall.NewManager(ctx, sys.ExecRunner{})
	m.Log = func(l string) { fmt.Println("  " + l) }
	var err error
	switch args[0] {
	case "list":
		st, err := m.Status(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("active: %t  %s\n", st.Active, st.Defaults)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NUM\tIP\tTO\tACTION\tFROM\tCOMMENT")
		for _, r := range st.Rules {
			ip := "v4"
			if r.V6 {
				ip = "v6"
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", r.Num, ip, r.To, r.Action+" "+r.Dir, r.From, r.Comment)
		}
		return w.Flush()
	case "allow", "deny", "limit", "reject":
		err = m.Add(ctx, firewall.Spec{Action: args[0], Port: *port, Proto: *proto, From: *from, Comment: *comment})
	case "rm":
		n, convErr := strconv.Atoi(fs.Arg(0))
		if convErr != nil {
			return fmt.Errorf("usage: tuimgmt fw rm <num>")
		}
		st, sErr := m.Status(ctx)
		if sErr != nil {
			return sErr
		}
		err = fmt.Errorf("no rule %d", n)
		for _, r := range st.Rules {
			if r.Num == n {
				err = m.Delete(ctx, r)
			}
		}
	case "enable":
		err = m.Enable(ctx)
	case "disable":
		err = m.Disable(ctx)
	default:
		return fmt.Errorf("unknown command fw %s", args[0])
	}
	audit(false, "fw "+strings.Join(args, " "), err)
	return err
}

// runBan is `tuimgmt ban list|ban|unban|settings`.
func runBan(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: tuimgmt ban list | attacks [--logs GLOB] | ban <jail> <ip> | unban [--jail J] <ip> | settings [--bantime --findtime --maxretry --ignoreip --jails name=on,name=off]\n  attacks: whom the jail tuimgmt-attacks would have banned, from the access logs there are; bans nobody")
	}
	ctx, cancel := signalCtx()
	defer cancel()
	paths := sys.DefaultPaths()
	m := &fail2ban.Manager{R: sys.ExecRunner{}, F: sys.NewRealFiles("", paths.BackupDir), Log: func(l string) { fmt.Println("  " + l) }}
	fs := flag.NewFlagSet("ban "+args[0], flag.ExitOnError)
	jail := fs.String("jail", "", "unban: only in this jail")
	bantime := fs.String("bantime", "", "settings: ban time (1h, 1d, -1)")
	findtime := fs.String("findtime", "", "settings: find time (10m)")
	maxretry := fs.Int("maxretry", 0, "settings: failures before a ban")
	ignore := fs.String("ignoreip", "", "settings: never banned, space-separated")
	jails := fs.String("jails", "", "settings: e.g. recidive=on,nginx-limit-req=off")
	var logGlobs []string
	fs.Func("logs", "attacks: access logs elsewhere, e.g. '/home/*/logs/nginx/*_access.log' of RunCloud (may be repeated)", func(g string) error {
		logGlobs = append(logGlobs, g)
		return nil
	})
	_ = fs.Parse(args[1:])
	var err error
	switch args[0] {
	case "list":
		js, err := m.Jails(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "JAIL\tBANNED\tTOTAL\tIPS")
		for _, j := range js {
			fmt.Fprintf(w, "%s\t%d\t%d\t%s\n", j.Name, j.CurBanned, j.TotalBanned, strings.Join(j.Banned, " "))
		}
		return w.Flush()
	case "attacks":
		found, n, err := attacks.Replay(&logs.Logs{}, logGlobs)
		if err != nil {
			return err
		}
		c := m.Config(ctx)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		if len(found) > 0 {
			fmt.Fprintln(w, "FIRST\tADDRESS\tSERVED\tSITES\tWHY")
		}
		for _, f := range found {
			why := f.Why()
			if c.Ignored(f.IP) {
				why += " (on the never-ban list)"
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", f.Time.Format("2006-01-02 15:04"), f.IP, f.Served, strings.Join(f.Sites, " "), why)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		fmt.Printf("%d of %d addresses in the access logs. SERVED: how many pages and files they got; look twice at an address with many.\n", len(found), n)
		return nil
	case "ban":
		if fs.NArg() != 2 {
			return fmt.Errorf("usage: tuimgmt ban ban <jail> <ip>")
		}
		err = m.Ban(ctx, fs.Arg(0), fs.Arg(1))
	case "unban":
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: tuimgmt ban unban [--jail J] <ip>")
		}
		err = m.Unban(ctx, fs.Arg(0), *jail)
	case "settings":
		c := m.Config(ctx)
		if *bantime != "" {
			c.BanTime = *bantime
		}
		if *findtime != "" {
			c.FindTime = *findtime
		}
		if *maxretry != 0 {
			c.MaxRetry = *maxretry
		}
		if *ignore != "" {
			c.IgnoreIP = strings.Fields(*ignore)
		}
		for _, kv := range strings.Split(*jails, ",") {
			if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok {
				if !slices.Contains(fail2ban.KnownJails, k) {
					return fmt.Errorf("unknown jail %q; there are %s", k, strings.Join(fail2ban.KnownJails, ", "))
				}
				c.Enabled[k] = v == "on" || v == "true"
			}
		}
		err = m.Apply(ctx, c)
		if err == nil {
			fmt.Print(string(fail2ban.Render(c)))
		}
	default:
		return fmt.Errorf("unknown command ban %s", args[0])
	}
	audit(false, "ban "+strings.Join(args, " "), err)
	return err
}
