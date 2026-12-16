// Command tuimgmt is a TUI to manage a Debian web server over SSH:
//
//	ssh -t server sudo tuimgmt
//
// Without the TUI: `tuimgmt setup`, `tuimgmt site …`, `tuimgmt app …`.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"golang.org/x/term"

	"tuimgmt/internal/sys"
	"tuimgmt/internal/ui"
	"tuimgmt/internal/validate"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tuimgmt:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 {
		sub := map[string]func([]string) error{"setup": runSetup, "site": runSite, "app": runApp, "cert": runCert, "fw": runFW, "ban": runBan, "db": runDB, "user": runUser, "sftp": runSFTP, "php": runPHP, "settings": runSettings, "update": runUpdate, "backup": runBackup, "alerts": runAlerts, "task": runTask}[os.Args[1]]
		if sub != nil {
			if !sys.IsRoot() && !slices.Contains(os.Args, "--dry-run") && !slices.Contains(os.Args, "list") {
				return fmt.Errorf("must run as root: sudo tuimgmt %s", os.Args[1])
			}
			return sub(os.Args[2:])
		}
	}
	var (
		showVersion = flag.Bool("version", false, "print the version and exit")
		dryRun      = flag.Bool("dry-run", false, "show what would change, change nothing")
		dev         = flag.Bool("dev", false, "development mode: no root or OS checks, implies --dry-run, state in a temp folder")
		force       = flag.Bool("force", false, "start on an OS that isn't a supported Debian version")
		bootstrapF  = flag.Bool("bootstrap", false, "run the setup wizard even if the server is set up")
		noBootstrap = flag.Bool("no-bootstrap", false, "don't start the setup wizard on a server that isn't set up")
	)
	flag.Parse()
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
			return fmt.Errorf("%s isn't supported (Debian 12 or 13 needed); start with --force to try anyway", osr.PrettyName)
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

	var runner sys.Runner = sys.ExecRunner{}
	var files sys.Files = sys.NewRealFiles("", paths.BackupDir)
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
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

func userFromDomain(d string) string { return validate.UserFromDomain(d) }
