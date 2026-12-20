package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

// runDB is `tuimgmt db …`: databases, users, grants, dump and import.
func runDB(args []string) error {
	usage := fmt.Errorf(`usage: tuimgmt db list | users
  create <db> [--user]           database (+ user of the same name, all rights)
  drop <db> | dump <db> | import <db> <file.sql[.gz]>
  user-add <user> [--host h] [--db d] [--read] [--password p]
  passwd <user> [--host h] [--password p] | user-rm <user> [--host h]
  grant <user> <db> [--host h] [--read] | revoke <user> <db> [--host h]
  query <db|-> "<sql>" [--write]   read-only unless --write; sql - reads stdin
Without --password a password is generated and printed once`)
	if len(args) == 0 {
		return usage
	}
	ctx, cancel := signalCtx()
	defer cancel()
	fs := flag.NewFlagSet("db "+args[0], flag.ExitOnError)
	host := fs.String("host", "localhost", "host of the user")
	db := fs.String("db", "", "user-add: give access to this database")
	read := fs.Bool("read", false, "read-only access")
	pass := fs.String("password", "", "password; - reads it from stdin (default: generated)")
	withUser := fs.Bool("user", false, "create: also a user of the same name")
	write := fs.Bool("write", false, "query: allow changes")
	pos := parseInterspersed(fs, args[1:])
	m := mariadb.NewManager(sys.ExecRunner{}, sys.NewRealFiles("", sys.DefaultPaths().BackupDir))
	if !m.Installed() {
		return fmt.Errorf("neither MariaDB nor MySQL is installed; install one with: tuimgmt settings mariadb on (or mysql on)")
	}
	m.Log = func(l string) { fmt.Println("  " + l) }
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	u := mariadb.User{Name: arg(0), Host: *host}
	access := "all"
	if *read {
		access = "read"
	}
	pw := func() string {
		if *pass == "-" {
			l, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			return strings.TrimRight(l, "\r\n")
		}
		if *pass != "" {
			return *pass
		}
		p := mariadb.Password()
		fmt.Printf("password of %s: %s\n", u, p)
		return p
	}
	var err error
	switch args[0] {
	case "query":
		if len(pos) != 2 {
			return usage
		}
		name, sql := pos[0], pos[1]
		if name == "-" {
			name = ""
		}
		if sql == "-" {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			if err != nil {
				return err
			}
			sql = string(b)
		}
		if !*write {
			m.Log = nil
		}
		r, err := m.Console(ctx, name, sql, *write)
		for _, l := range r.Lines {
			fmt.Println(l)
		}
		if r.Cut {
			fmt.Fprintf(os.Stderr, "(cut at %d lines)\n", mariadb.MaxResultLines)
		}
		if *write {
			audit(false, "db query --write "+name+": "+mariadb.MaskSQL(strings.Join(strings.Fields(sql), " ")), err)
		}
		return err
	case "list":
		dbs, err := m.Databases(ctx)
		if err != nil {
			return err
		}
		gs, _ := m.Grants(ctx)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "DATABASE\tBYTES\tTABLES\tUSERS")
		for _, d := range dbs {
			var us []string
			for _, g := range gs {
				if g.DB == d.Name {
					us = append(us, g.User+"@"+g.Host+":"+g.Access)
				}
			}
			fmt.Fprintf(w, "%s\t%d\t%d\t%s\n", d.Name, d.Size, d.Tables, strings.Join(us, " "))
		}
		return w.Flush()
	case "users":
		us, err := m.Users(ctx)
		for _, x := range us {
			fmt.Println(x)
		}
		return err
	case "create":
		if err = m.CreateDB(ctx, arg(0)); err == nil && *withUser {
			u.Host = "localhost"
			if err = m.CreateUser(ctx, u, pw()); err == nil {
				err = m.Grant(ctx, u, arg(0), "all")
			}
		}
	case "drop":
		err = m.DropDB(ctx, arg(0))
	case "dump":
		var file string
		if file, err = m.Dump(ctx, arg(0)); err == nil {
			fmt.Println(file)
		}
	case "import":
		err = m.Import(ctx, arg(0), arg(1))
	case "user-add":
		if err = m.CreateUser(ctx, u, pw()); err == nil && *db != "" {
			err = m.Grant(ctx, u, *db, access)
		}
	case "passwd":
		err = m.SetPassword(ctx, u, pw())
	case "user-rm":
		err = m.DropUser(ctx, u)
	case "grant":
		err = m.Grant(ctx, u, arg(1), access)
	case "revoke":
		err = m.Revoke(ctx, u, arg(1))
	default:
		return usage
	}
	audit(false, "db "+args[0]+" "+strings.Join(pos, " "), err)
	return err
}

// parseInterspersed allows flags after the arguments: db create shop --user.
func parseInterspersed(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		_ = fs.Parse(args)
		if fs.NArg() == 0 {
			return pos
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}
