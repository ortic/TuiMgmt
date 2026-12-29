// Command tuimgmt is a TUI to manage a Debian web server over SSH:
//
//	ssh -t server sudo tuimgmt
//
// Without the TUI: `tuimgmt setup`, `tuimgmt site …`, `tuimgmt app …`.
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"golang.org/x/term"

	"tuimgmt/internal/attacks"
	"tuimgmt/internal/logs"
	"tuimgmt/internal/sys"
	"tuimgmt/internal/tasks"
	"tuimgmt/internal/ui"
	"tuimgmt/internal/validate"
)

// guide is printed by `tuimgmt help guide`; the login banner and the
// managed files point to it.
//
//go:embed guide.md
var guide string

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tuimgmt:", err)
		os.Exit(1)
	}
}

// overview lists what tuimgmt can do without the TUI.
const overview = `tuimgmt manages this Debian server: start it without arguments for the TUI
(over SSH: ssh -t <server> sudo tuimgmt), or run one of these as root:

  setup      install and configure nginx, Supervisor, certbot, ufw, fail2ban, MariaDB or MySQL (optional)
             (--php, --postgres, --redis)
  status     the server at a glance: load, disk, sites, apps, problems, updates (--json for scripts and tuimgmt-fleet)
  site       sites: add, list, edit, rm, https, php, limits, nginx, attach a database/Redis
  app        apps (Supervisor): list, start/stop/restart, deploy (from a file or stdin), rollback, queue, edit
  task       scheduled tasks of a site (systemd timers), e.g. the Laravel scheduler
  cert       certificates: list, renew
  fw         firewall (ufw) rules
  ban        fail2ban: banned addresses, unban
  db         MariaDB/MySQL: databases, users, grants, dump, import, query
  user       Linux users and their SSH keys
  sftp       SFTP-only access for a site user
  php        PHP versions (sury.org)
  backup     site backups: run, list, restore, schedule, copy to another host, restic
  alerts     webhook alerts when services, apps, disk, certificates, backups or tasks fail
  settings   email, app ports, automatic updates, upgrade, PostgreSQL, Redis
  storage    site homes, database files and backups on another disk (storage move home mysql /mnt/data)
  update     update tuimgmt itself
  repair     bring what an older tuimgmt wrote up to date
  import     move a RunCloud server's web apps into tuimgmt's layout (import runcloud)
  help guide how this server is managed: layout, rules, common tasks (for people and AI assistants)
  audit      who changed what and when (audit show [-n N] [--user U] [--grep TEXT] [--json])

"tuimgmt <command>" without arguments shows its usage. Flags of the TUI:
`

func run() error {
	if len(os.Args) > 2 && os.Args[1] == "help" && os.Args[2] == "guide" {
		fmt.Print(guide)
		return nil
	}
	if len(os.Args) > 1 && (os.Args[1] == "help" || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "-help") {
		fmt.Print(overview)
		flag.CommandLine.SetOutput(os.Stdout)
		defineFlags()
		flag.PrintDefaults()
		return nil
	}
	if len(os.Args) > 1 && os.Args[1] == "env-run" { // as a site user, by the units of tasks
		return tasks.Exec(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == attacks.Command { // without rights, by the service of the jail tuimgmt-attacks
		ctx, cancel := signalCtx()
		defer cancel()
		return attacks.Watch(ctx, &logs.Logs{}, os.Args[2:], os.Stdout, sys.Executable())
	}
	if ok, err := dockerRunMain(); ok { // as root, by the Supervisor programs of container apps
		return err
	}
	if len(os.Args) > 1 {
		sub := map[string]func([]string) error{"setup": runSetup, "site": runSite, "app": runApp, "cert": runCert, "fw": runFW, "ban": runBan, "db": runDB, "user": runUser, "sftp": runSFTP, "php": runPHP, "settings": runSettings, "update": runUpdate, "backup": runBackup, "alerts": runAlerts, "task": runTask, "repair": runRepair, "import": runImport, "audit": runAudit, "storage": runStorage, "status": runStatus}[os.Args[1]]
		if sub != nil {
			if len(os.Args) == 2 && !slices.Contains([]string{"setup", "update", "repair", "status"}, os.Args[1]) {
				return sub(nil) // its usage
			}
			if !sys.IsRoot() && !slices.Contains(os.Args, "--dry-run") && !slices.Contains(os.Args, "list") {
				return fmt.Errorf("must run as root: sudo tuimgmt %s", os.Args[1])
			}
			if changes(os.Args[1], os.Args[2:]) {
				unlock, err := lockChanges()
				if err != nil {
					return err
				}
				defer unlock()
				return audited(os.Args[1:], sub)
			}
			return sub(os.Args[2:])
		}
	}
	showVersion, dryRun, dev, force, bootstrapF, noBootstrap, noMouse := defineFlags()
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), overview)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		return fmt.Errorf("unknown command %q", flag.Arg(0))
	}
	if *showVersion {
		fmt.Println("tuimgmt", version)
		return nil
	}

	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return fmt.Errorf("needs a terminal; over SSH start it with: ssh -t <server> sudo tuimgmt")
	}

	osr, err := sys.ReadOSRelease()
	if err != nil && !*dev {
		return err
	}
	paths := sys.DefaultPaths()
	if *dev {
		*dryRun = true
		paths = sys.PathsUnder(filepath.Join(os.TempDir(), "tuimgmt-dev"))
	} else {
		if !sys.IsRoot() {
			return fmt.Errorf("must run as root: sudo tuimgmt")
		}
		if !osr.Supported() && !*force {
			return fmt.Errorf("%s isn't supported ("+sys.SupportedNames+" needed); start with --force to try anyway", osr.PrettyName)
		}
	}

	lock, err := sys.AcquireLock(paths.LockFile)
	if err != nil {
		return err
	}
	defer lock.Release()

	if os.Getenv("NO_COLOR") != "" {
		lipgloss.SetColorProfile(termenv.Ascii)
	}

	var files sys.Files = sys.NewRealFiles("", paths.BackupDir)
	runner := baseRunner(files, nil)
	if *dryRun {
		d := &sys.DryRunner{Inner: runner}
		runner, files = d, sys.DryFiles{Rec: d}
	}

	bootstrapped := paths.Bootstrapped()
	m := ui.New(ui.Deps{
		Runner:       runner,
		Files:        files,
		Paths:        paths,
		OS:           osr,
		Version:      version,
		DryRun:       *dryRun,
		Bootstrapped: bootstrapped,
		Wizard:       (!bootstrapped || *bootstrapF) && !*noBootstrap,
		Lenient:      *dev || *force,
	})
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if !*noMouse {
		opts = append(opts, tea.WithMouseCellMotion())
	}
	_, err = tea.NewProgram(m, opts...).Run()
	return err
}

func userFromDomain(d string) string { return validate.UserFromDomain(d) }

func defineFlags() (showVersion, dryRun, dev, force, bootstrap, noBootstrap, noMouse *bool) {
	return flag.Bool("version", false, "print the version and exit"),
		flag.Bool("dry-run", false, "show what would change, change nothing"),
		flag.Bool("dev", false, "development mode: no root or OS checks, implies --dry-run, state in a temp folder"),
		flag.Bool("force", false, "start on an OS that isn't a supported Debian version"),
		flag.Bool("bootstrap", false, "run the setup wizard even if the server is set up"),
		flag.Bool("no-bootstrap", false, "don't start the setup wizard on a server that isn't set up"),
		flag.Bool("no-mouse", false, "leave the mouse to the terminal (plain text selection); otherwise hold shift to select text")
}

// audited runs a changing command (args: its name and arguments). Every
// change leaves a record in the audit log: commands write their own, with
// what they know is safe to name; one that didn't gets its masked arguments.
func audited(args []string, sub func([]string) error) error {
	before := sys.Audited()
	err := sub(args[1:])
	if sys.Audited() == before {
		audit(false, sys.MaskArgs(args), err)
	}
	return err
}
