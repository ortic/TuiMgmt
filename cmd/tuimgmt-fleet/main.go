// Command tuimgmt-fleet runs on your own computer and shows several servers
// managed with tuimgmt. It asks each over SSH and opens its TUI there:
//
//	tuimgmt-fleet            the list
//	tuimgmt-fleet add web1   put a server on it
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"golang.org/x/term"

	"tuimgmt/internal/fleet"
	"tuimgmt/internal/fleetui"
	"tuimgmt/internal/status"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

const usage = `tuimgmt-fleet shows the servers you manage with tuimgmt. It runs on your
computer and uses your ssh (config, keys, known hosts). Without arguments it
opens the list; or:

  add <ssh host> [--name NAME] [--group GROUP] [--no-check]
                       ssh host: an alias from ~/.ssh/config, or user@host
  rm <name>            take a server off the list (nothing changes on it)
  list                 the servers
  status [name…] [--json]
                       ask them now; exit code 1 when one needs attention
  open <name>          tuimgmt on that server
  version

The list is in ~/.config/tuimgmt/fleet.toml and can be edited by hand.
`

func main() {
	code, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "tuimgmt-fleet:", err)
		code = 1
	}
	os.Exit(code)
}

func run(args []string) (int, error) {
	path, err := fleet.Path()
	if err != nil {
		return 1, err
	}
	ssh := fleet.NewSSH()
	if len(args) == 0 {
		return 0, tui(path, ssh)
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	switch cmd {
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return 0, nil
	case "version", "-version", "--version":
		fmt.Println("tuimgmt-fleet", version)
		return 0, nil
	case "add":
		name, group := fs.String("name", "", ""), fs.String("group", "", "")
		noCheck := fs.Bool("no-check", false, "")
		pos := parse(fs, args)
		if len(pos) != 1 {
			return 1, fmt.Errorf("usage: tuimgmt-fleet add <ssh host> [--name NAME] [--group GROUP] [--no-check]")
		}
		return add(path, ssh, fleet.Server{SSH: pos[0], Name: *name, Group: *group}, *noCheck)
	case "rm":
		pos := parse(fs, args)
		if len(pos) != 1 {
			return 1, fmt.Errorf("usage: tuimgmt-fleet rm <name>")
		}
		return 0, fleet.Remove(path, pos[0])
	case "list":
		parse(fs, args)
		ss, err := fleet.Load(path)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		for _, s := range ss {
			fmt.Fprintf(w, "%s\t%s\t%s\n", s.Name, s.SSH, s.Group)
		}
		return 0, joinErr(err, w.Flush())
	case "status":
		asJSON := fs.Bool("json", false, "")
		return statuses(path, ssh, parse(fs, args), *asJSON)
	case "open":
		pos := parse(fs, args)
		if len(pos) != 1 {
			return 1, fmt.Errorf("usage: tuimgmt-fleet open <name>")
		}
		ss, err := pick(path, pos)
		if err != nil {
			return 1, err
		}
		c := ssh.Open(ss[0].SSH)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		return exitCode(c.Run())
	}
	return 1, fmt.Errorf("unknown command %q; see tuimgmt-fleet help", cmd)
}

func joinErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func exitCode(err error) (int, error) {
	if ee, ok := err.(*exec.ExitError); ok { // it said why itself
		return max(1, ee.ExitCode()), nil
	}
	return 0, err
}

// parse allows flags after the names too.
func parse(fs *flag.FlagSet, args []string) (pos []string) {
	for {
		_ = fs.Parse(args)
		if fs.NArg() == 0 {
			return pos
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
}

func tui(path string, ssh *fleet.SSH) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return fmt.Errorf("needs a terminal; for scripts: tuimgmt-fleet status --json")
	}
	if _, err := exec.LookPath(ssh.Program); err != nil {
		return fmt.Errorf("needs the ssh program: %w", err)
	}
	if os.Getenv("NO_COLOR") != "" {
		lipgloss.SetColorProfile(termenv.Ascii)
	}
	m, err := fleetui.New(fleetui.Deps{Path: path, SSH: ssh, Hosts: fleet.SSHHosts(), Version: version})
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

func add(path string, ssh *fleet.SSH, s fleet.Server, noCheck bool) (int, error) {
	if s.Name == "" {
		s.Name = s.SSH
	}
	if err := s.Validate(); err != nil {
		return 1, err
	}
	if noCheck {
		return 0, fleet.Add(path, s)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	r := ssh.Check(ctx, s.SSH)
	switch r.State {
	case fleet.OK, fleet.NoTuimgmt, fleet.NoSudo, fleet.Outdated, fleet.TooNew: // the login works
	default:
		return 1, fmt.Errorf("%s: %s; nothing saved (--no-check saves it anyway)", s.SSH, r.Text())
	}
	if err := fleet.Add(path, s); err != nil {
		return 1, err
	}
	fmt.Println(s.Name, "added")
	if t := r.Text(); t != "" {
		fmt.Println("⚠", t)
		if h := r.Hint(); h != "" {
			fmt.Println("In the TUI (tuimgmt-fleet):", h)
		}
	}
	return 0, nil
}

// pick loads the servers with these names, all without names.
func pick(path string, names []string) ([]fleet.Server, error) {
	ss, err := fleet.Load(path)
	if err != nil || len(names) == 0 {
		return ss, err
	}
	var out []fleet.Server
	for _, n := range names {
		i := slices.IndexFunc(ss, func(s fleet.Server) bool { return s.Name == n })
		if i < 0 {
			return nil, fmt.Errorf("no server called %q", n)
		}
		out = append(out, ss[i])
	}
	return out, nil
}

// line is one server in `status --json`.
type line struct {
	Name   string         `json:"name"`
	SSH    string         `json:"ssh"`
	Group  string         `json:"group,omitempty"`
	Error  string         `json:"error,omitempty"`
	Status *status.Status `json:"status"`
}

func statuses(path string, ssh *fleet.SSH, names []string, asJSON bool) (int, error) {
	ss, err := pick(path, names)
	if err != nil {
		return 1, err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	res := make([]fleet.Result, len(ss))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, s := range ss {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			res[i] = ssh.Check(ctx, s.SSH)
		})
	}
	wg.Wait()
	code := 0
	enc := json.NewEncoder(os.Stdout)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for i, s := range ss {
		r := res[i]
		var bad []string
		if t := r.Text(); t != "" {
			bad = append(bad, t)
		} else {
			if !r.Status.Setup {
				bad = append(bad, "not set up yet")
			}
			for _, p := range r.Status.Problems {
				bad = append(bad, p.Text)
			}
		}
		if len(bad) > 0 {
			code = 1
		}
		if asJSON {
			if err := enc.Encode(line{s.Name, s.SSH, s.Group, r.Text(), r.Status}); err != nil {
				return 1, err
			}
			continue
		}
		if len(bad) == 0 {
			bad = []string{"ok"}
		}
		fmt.Fprintf(w, "%s\t%s\n", s.Name, strings.Join(bad, "; "))
	}
	return code, w.Flush()
}
