package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"tuimgmt/internal/sys"
	"tuimgmt/internal/users"
)

// runUser is `tuimgmt user …`: Linux users and their SSH keys.
func runUser(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt user list
  add <name> [--shell /bin/bash] [--sudo] [--key "ssh-ed25519 …"] [--password p | --no-password]
  rm <name> [--keep-home] | passwd <name> [--password p] | lock <name> | unlock <name>
  shell <name> <shell> | sudo <name> on|off | groups <name> <g1,g2,…>
  keys <name> | key-add <name> <key line | file | -> | key-rm <name> <fingerprint>
Without --password a password is generated and printed once`)
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("user "+args[0], flag.ExitOnError)
	shell := fs.String("shell", "/bin/bash", "login shell")
	sudo := fs.Bool("sudo", false, "add: member of sudo")
	keyArg := fs.String("key", "", "add: an SSH public key")
	pass := fs.String("password", "", "password; - reads it from stdin (default: generated)")
	noPass := fs.Bool("no-password", false, "add: no password (SSH keys only)")
	keepHome := fs.Bool("keep-home", false, "rm: keep the home folder")
	pos := parseInterspersed(fs, args[1:])
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	sm, _, _ := managers(false)
	m := sm.Users()
	m.Log = func(l string) { fmt.Println("  " + l) }
	pw := func(name string) string {
		if *pass == "-" {
			l, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			return strings.TrimRight(l, "\r\n")
		}
		if *pass != "" {
			return *pass
		}
		p := users.Password()
		fmt.Printf("password of %s: %s\n", name, p)
		return p
	}
	if args[0] == "list" {
		us, err := m.List(ctx, true)
		if err != nil {
			return err
		}
		owned := map[string][]string{}
		if ss, err := sm.List(); err == nil {
			for _, s := range ss {
				owned[s.User] = append(owned[s.User], s.Domain)
			}
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "USER\tUID\tSHELL\tGROUPS\tKEYS\tPASSWORD\tLOCKED\tSITES")
		for _, u := range us {
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%d\t%s\t%v\t%s\n", u.Name, u.UID, u.Shell, strings.Join(u.Groups, ","), u.Keys, u.Password, u.Locked, strings.Join(owned[u.Name], " "))
		}
		return w.Flush()
	}
	name := arg(0)
	if name == "" {
		return usage
	}
	var err error
	if args[0] == "add" {
		o := users.CreateOptions{Shell: *shell, Sudo: *sudo, Key: *keyArg}
		if !*noPass {
			o.Password = pw(name)
		}
		err = m.Create(ctx, name, o)
		audit(false, "user add "+name, err)
		return err
	}
	u, err := m.Get(ctx, name)
	if err != nil {
		return err
	}
	switch args[0] {
	case "rm":
		var owned []string
		if ss, e := sm.List(); e == nil {
			for _, s := range ss {
				if s.User == name {
					owned = append(owned, s.Domain)
				}
			}
		}
		err = m.Delete(ctx, u, users.DeleteOptions{Home: !*keepHome, Sites: owned})
	case "passwd":
		err = m.SetPassword(ctx, name, pw(name))
	case "lock":
		err = m.Lock(ctx, u)
	case "unlock":
		err = m.Unlock(ctx, u)
	case "shell":
		err = m.SetShell(ctx, u, arg(1))
	case "sudo":
		if arg(1) != "on" && arg(1) != "off" {
			return usage
		}
		err = m.SetSudo(ctx, u, arg(1) == "on")
	case "groups":
		err = m.SetGroups(ctx, u, strings.FieldsFunc(arg(1), func(r rune) bool { return r == ',' }))
	case "keys":
		ks, err := m.Keys(ctx, u)
		for _, k := range ks {
			fmt.Printf("%s %d %s %s\n", k.ShortType(), k.Bits, k.Fingerprint(), k.Comment)
		}
		return err
	case "key-add":
		line, e := keyLine(strings.Join(pos[1:], " "))
		if e != nil {
			return e
		}
		var k users.Key
		k, err = m.AddKey(ctx, u, line)
		if err == nil {
			fmt.Println("added", k.ShortType(), k.Fingerprint())
		}
	case "key-rm":
		err = m.RemoveKey(ctx, u, arg(1))
	default:
		return usage
	}
	audit(false, "user "+args[0]+" "+name, err)
	return err
}

// keyLine takes a key line, a .pub file or - (stdin).
func keyLine(a string) (string, error) {
	if a == "" {
		return "", fmt.Errorf("give the key, a .pub file or - for stdin")
	}
	if a == "-" {
		l, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && l == "" {
			return "", err
		}
		return strings.TrimSpace(l), nil
	}
	if !strings.Contains(a, " ") {
		data, err := os.ReadFile(a)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(data)), nil
	}
	return a, nil
}

// runSFTP is `tuimgmt sftp …`: SFTP-only users, locked into their htdocs.
func runSFTP(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt sftp list | on <user> | off <user> | mount
  on: SSH logins of <user> only give SFTP, locked into /home/<user>/htdocs
  mount: mounts the htdocs of all SFTP-only users (run at boot by tuimgmt-sftp.service)`)
	if len(args) == 0 || (args[0] != "list" && args[0] != "mount" && len(args) != 2) {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	sm, _, _ := managers(false)
	m := sm.Users()
	m.Log = func(l string) { fmt.Println("  " + l) }
	var err error
	switch args[0] {
	case "list":
		names, err := m.SFTPUsers(ctx)
		for _, n := range names {
			fmt.Println(n)
		}
		return err
	case "mount":
		err = m.SFTPMountAll(ctx)
	case "on":
		var u users.User
		if u, err = m.Get(ctx, args[1]); err == nil {
			err = m.SFTPOn(ctx, u, sys.Executable())
		}
	case "off":
		if _, err = m.Get(ctx, args[1]); err == nil {
			err = m.SFTPOff(ctx, args[1])
		}
	default:
		return usage
	}
	audit(false, "sftp "+strings.Join(args, " "), err)
	return err
}
