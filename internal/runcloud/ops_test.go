package runcloud

import (
	"context"
	"slices"
	"strings"
	"testing"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

// importer is an Importer on a temporary root, with a runner that answers
// every command that isn't prepared with success and no output.
type importer struct {
	*Importer
	r      *sys.FakeRunner
	root   string
	logs   []string
	setups []bootstrap.Options
}

func newImporter(t *testing.T, st *State) *importer {
	t.Helper()
	i := &importer{r: &sys.FakeRunner{}, root: t.TempDir()}
	i.r.Default(sys.Result{})
	f := sys.NewRealFiles(i.root, "")
	i.Importer = &Importer{
		R: i.r, F: f,
		Log:   func(s string) { i.logs = append(i.logs, s) },
		Sites: func(r sys.Runner) *sites.Manager { return sites.NewManager(r, f, supervisor.NewManager(r, f, false)) },
		Setup: func(_ context.Context, _ sys.Runner, o bootstrap.Options) error {
			i.setups = append(i.setups, o)
			return nil
		},
	}
	if st != nil {
		if st.Copied == nil {
			st.Copied = map[string]string{}
		}
		if err := st.Save(f); err != nil {
			t.Fatal(err)
		}
	}
	return i
}

// called tells whether a command line with all of parts ran.
func (i *importer) called(parts ...string) bool {
	return slices.ContainsFunc(i.r.Calls(), func(c string) bool {
		for _, p := range parts {
			if !strings.Contains(c, p) {
				return false
			}
		}
		return true
	})
}

func (i *importer) index(parts ...string) int {
	return slices.IndexFunc(i.r.Calls(), func(c string) bool {
		for _, p := range parts {
			if !strings.Contains(c, p) {
				return false
			}
		}
		return true
	})
}

const unitFiles = `apache2-rc.service        disabled enabled
nginx-rc.service          enabled  enabled
php82rc-fpm.service       enabled  enabled
runcloud-agent.service    enabled  enabled
ssh.service               enabled  enabled
nginx-rc.service.d        static   -
`

// runcloudServer prepares what systemctl and stat say on a RunCloud server.
func (i *importer) runcloudServer() {
	i.r.On(sys.CommandLine("systemctl", "list-unit-files", "--type=service", "--no-legend", "--no-pager"), sys.Result{Stdout: unitFiles})
	for _, u := range []string{"nginx-rc.service", "php82rc-fpm.service", "runcloud-agent.service"} {
		i.r.On(sys.CommandLine("systemctl", "is-enabled", u), sys.Result{Stdout: "enabled\n"})
		i.r.On(sys.CommandLine("systemctl", "is-active", u), sys.Result{Stdout: "active\n"})
	}
	i.r.On(sys.CommandLine("systemctl", "is-enabled", "apache2-rc.service"), sys.Result{Stdout: "disabled\n", ExitCode: 1})
	i.r.On(sys.CommandLine("systemctl", "is-active", "apache2-rc.service"), sys.Result{Stdout: "inactive\n", ExitCode: 3})
	i.r.On(sys.CommandLine("systemctl", "is-active", "firewalld.service"), sys.Result{Stdout: "active\n"})
	i.r.On(sys.CommandLine("systemctl", "is-active", "fail2ban.service"), sys.Result{Stdout: "active\n"})
	i.r.On(sys.CommandLine("stat", "-c", "%a", "/home/shop"), sys.Result{Stdout: "755\n"})
	i.r.On(sys.CommandLine("ufw", "status"), sys.Result{Stdout: "Status: active\n"})
}

func TestStepsRefuseTheWrongPhase(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []string{"", PhaseCutover, PhaseCleaned} {
		i := newImporter(t, &State{Phase: phase})
		write(t, i.root, map[string]string{NginxBin: "x"})
		if err := i.Cutover(ctx); err == nil {
			t.Errorf("cutover in phase %q", phase)
		}
		if err := i.Check(ctx); err == nil {
			t.Errorf("check in phase %q", phase)
		}
		if len(i.r.Calls()) != 0 {
			t.Errorf("phase %q: commands run: %q", phase, i.r.Calls())
		}
	}
	for _, phase := range []string{"", PhaseStaged, PhaseCleaned} {
		i := newImporter(t, &State{Phase: phase})
		if err := i.Cleanup(ctx); err == nil {
			t.Errorf("clean-up in phase %q", phase)
		}
		if err := i.Rollback(ctx); err == nil {
			t.Errorf("rollback in phase %q", phase)
		}
		if len(i.r.Calls()) != 0 {
			t.Errorf("phase %q: commands run: %q", phase, i.r.Calls())
		}
	}
	for _, phase := range []string{PhaseCutover, PhaseCleaned} {
		i := newImporter(t, &State{Phase: phase})
		i.Plan = []Planned{{App: App{Name: "shop"}, Site: sites.Site{Domain: "shop.ch", User: "shop"}}}
		if err := i.Stage(ctx); err == nil || len(i.r.Calls()) != 0 {
			t.Errorf("stage in phase %q: %v %q", phase, err, i.r.Calls())
		}
	}
	// nothing to import
	i := newImporter(t, nil)
	i.Plan = []Planned{{App: App{Name: "shop"}, Err: context.Canceled}}
	if err := i.Stage(ctx); err == nil || len(i.r.Calls()) != 0 {
		t.Errorf("stage without an app: %v %q", err, i.r.Calls())
	}
	// staged, but the unpacked nginx is gone
	i = newImporter(t, &State{Phase: PhaseStaged})
	if err := i.Cutover(ctx); err == nil || !strings.Contains(err.Error(), "stage again") || len(i.r.Calls()) != 0 {
		t.Errorf("cutover without nginx: %v", err)
	}
}

func TestCutover(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseStaged, Users: []string{"shop"}})
	write(t, i.root, map[string]string{NginxBin: "x", "/etc/fail2ban/jail.local": "[runcloud]"})
	i.runcloudServer()
	if err := i.Cutover(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(i.r.Calls(), "\n"))
	}
	st := LoadState(i.F)
	want := []string{"nginx-rc.service", "php82rc-fpm.service", "runcloud-agent.service"}
	if st.Phase != PhaseCutover || !slices.Equal(st.Enabled, want) || !slices.Equal(st.Active, want) || !st.Firewalld ||
		st.HomeModes["shop"] != "755" || !slices.Equal(st.SetAside, []string{"/etc/fail2ban/jail.local"}) {
		t.Errorf("state: %+v", st)
	}
	// the order matters: RunCloud stops, then its packages go, then the setup, then firewalld
	stop := i.index("systemctl disable --now apache2-rc.service nginx-rc.service php82rc-fpm.service runcloud-agent.service")
	aside := i.index("mv -f -- /etc/fail2ban/jail.local /etc/fail2ban/jail.local.runcloud-import")
	apt := i.index("apt-get", " install ", "Dir::Cache::archives="+NewDebs, "nginx ufw")
	chmod := i.index("chmod 750 /home/shop")
	fwd := i.index("systemctl disable --now firewalld.service")
	ufw, f2b := i.index("systemctl restart ufw"), i.index("systemctl restart fail2ban")
	if stop < 0 || aside < stop || apt < aside || chmod < apt || fwd < chmod || ufw < fwd || f2b < ufw {
		t.Errorf("order: stop %d, aside %d, apt %d, chmod %d, firewalld %d, ufw %d, fail2ban %d\n%s", stop, aside, apt, chmod, fwd, ufw, f2b, strings.Join(i.r.Calls(), "\n"))
	}
	if strings.Contains(i.r.Calls()[stop], "ssh.service") {
		t.Error("ssh is stopped")
	}
	// apt never asks and keeps changed config files
	for _, w := range []string{"DEBIAN_FRONTEND=noninteractive", "--force-confold", "-y"} {
		if !strings.Contains(i.r.Calls()[apt], w) {
			t.Errorf("apt lacks %s: %s", w, i.r.Calls()[apt])
		}
	}
	if len(i.setups) != 1 || i.setups[0].Staged || !i.setups[0].Firewall {
		t.Errorf("setup options: %+v", i.setups)
	}
	if i.called("rsync") || i.called("systemctl enable") {
		t.Error("a rollback ran")
	}
}

func TestCutoverWithoutFirewalld(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseStaged})
	write(t, i.root, map[string]string{NginxBin: "x"})
	i.runcloudServer()
	i.r.On(sys.CommandLine("systemctl", "is-active", "firewalld.service"), sys.Result{Stdout: "inactive\n", ExitCode: 3})
	if err := i.Cutover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if i.called("firewalld") && i.called("disable", "firewalld") || i.called("systemctl restart") {
		t.Errorf("firewalld touched: %q", i.r.Calls())
	}
	if st := LoadState(i.F); st.Firewalld || st.Phase != PhaseCutover {
		t.Errorf("state: %+v", st)
	}
}

// Whatever fails after RunCloud stopped: RunCloud serves again.
func TestCutoverRollsBack(t *testing.T) {
	apt := "env DEBIAN_FRONTEND=noninteractive apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold install -o Dir::Cache::archives=" + NewDebs + " " + strings.Join(bootstrap.StagedPackages, " ")
	for name, breakIt := range map[string]func(i *importer){
		"apt": func(i *importer) { i.r.On(apt, sys.Result{ExitCode: 100, Stderr: "E: held broken packages"}) },
		"ufw": func(i *importer) { i.r.On(sys.CommandLine("ufw", "status"), sys.Result{Stdout: "Status: inactive\n"}) },
		"fail2ban": func(i *importer) {
			i.r.On(sys.CommandLine("systemctl", "is-active", "fail2ban.service"), sys.Result{Stdout: "inactive\n", ExitCode: 3})
		},
		"setup": func(i *importer) {
			i.Setup = func(context.Context, sys.Runner, bootstrap.Options) error { return context.DeadlineExceeded }
		},
		"chmod": func(i *importer) { i.r.On(sys.CommandLine("chmod", "750", "/home/shop"), sys.Result{ExitCode: 1}) },
	} {
		i := newImporter(t, &State{Phase: PhaseStaged, Users: []string{"shop"}})
		write(t, i.root, map[string]string{NginxBin: "x", "/etc/fail2ban/jail.local": "[runcloud]", RollbackDebs + "/nginx-rc_1.deb": "x", RollbackDebs + "/readme": "x"})
		i.runcloudServer()
		breakIt(i)
		err := i.Cutover(context.Background())
		if err == nil || !strings.Contains(err.Error(), "rolled back: RunCloud serves again") {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		units := "nginx-rc.service php82rc-fpm.service runcloud-agent.service"
		for _, w := range [][]string{
			{"systemctl disable --now nginx.service"},
			{"apt-get", " install " + RollbackDebs + "/nginx-rc_1.deb"},
			{"systemctl enable --now firewalld.service"},
			{"systemctl enable " + units}, {"systemctl start " + units},
			{"chmod 755 /home/shop"},
		} {
			if !i.called(w...) {
				t.Errorf("%s: the rollback didn't run %q\n%s", name, w, strings.Join(i.r.Calls(), "\n"))
			}
		}
		if i.called("readme") {
			t.Errorf("%s: installs a file that isn't a package", name)
		}
		// nothing was written since: no files are synced back over RunCloud's
		if i.called("rsync") {
			t.Errorf("%s: files synced back though the cutover never finished", name)
		}
		if st := LoadState(i.F); st.Phase != PhaseStaged || len(st.Enabled) != 0 || len(st.Active) != 0 || len(st.SetAside) != 0 || len(st.HomeModes) != 0 {
			t.Errorf("%s: state after the rollback: %+v", name, st)
		}
	}
}

// A failure before RunCloud stops changes nothing and rolls nothing back.
func TestCutoverFailsEarly(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseStaged, Users: []string{"shop"}})
	write(t, i.root, map[string]string{NginxBin: "x"})
	i.runcloudServer()
	i.r.On(sys.CommandLine("stat", "-c", "%a", "/home/shop"), sys.Result{ExitCode: 1, Stderr: "No such file"})
	err := i.Cutover(context.Background())
	if err == nil || strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	if i.called("disable") || i.called("apt-get") || len(i.setups) != 0 {
		t.Errorf("changes made: %q", i.r.Calls())
	}
}

func TestRollback(t *testing.T) {
	i := newImporter(t, &State{
		Phase:     PhaseCutover,
		Copied:    map[string]string{"/home/shop/htdocs/shop.ch": "/home/shop/webapps/shop", "/home/blog/htdocs/blog.ch": "/home/blog/webapps/blog"},
		Enabled:   []string{"nginx-rc.service"},
		Active:    []string{"nginx-rc.service", "php82rc-fpm.service"},
		SetAside:  []string{"/etc/fail2ban/jail.local", "/etc/gone.conf"},
		HomeModes: map[string]string{"shop": "755", "blog": "0711", "evil": "755; rm -rf /", "odd": "u+s"},
	})
	// blog is a static app without a public folder: its files went into the site's public folder
	i.Plan = []Planned{
		{App: App{Name: "shop", PublicPath: "public"}, Site: sites.Site{Domain: "shop.ch", User: "shop"}},
		{App: App{Name: "blog"}, Site: sites.Site{Domain: "blog.ch", User: "blog"}},
		{App: App{Name: "bad"}, Site: sites.Site{Domain: "blog.ch", User: "blog"}, Err: context.Canceled},
	}
	write(t, i.root, map[string]string{
		"/etc/fail2ban/jail.local.runcloud-import": "x",
		RollbackDebs + "/nginx-rc_1.deb":           "x", RollbackDebs + "/runcloud-agent_2.deb": "x",
	})
	i.r.On(sys.CommandLine("sh", "-c", "command -v ufw"), sys.Result{Stdout: "/usr/sbin/ufw\n"})
	if err := i.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	blogPublic := i.Plan[1].Site.Public()
	for _, w := range [][]string{
		// as the user, never as root
		{"runuser -u shop -- sh -c", "rsync -aH --delete", " /home/shop/htdocs/shop.ch /home/shop/webapps/shop"},
		{"runuser -u blog -- sh -c", "rsync -aH --delete", " " + blogPublic + " /home/blog/webapps/blog"},
		{"ufw --force disable"},
		{"apt-get", " install " + RollbackDebs + "/nginx-rc_1.deb " + RollbackDebs + "/runcloud-agent_2.deb"},
		{"mv -f -- /etc/fail2ban/jail.local.runcloud-import /etc/fail2ban/jail.local"},
		{"chmod 755 /home/shop"}, {"chmod 0711 /home/blog"},
		{"systemctl enable nginx-rc.service"},
		{"systemctl start nginx-rc.service php82rc-fpm.service"},
	} {
		if !i.called(w...) {
			t.Errorf("not run: %q\n%s", w, strings.Join(i.r.Calls(), "\n"))
		}
	}
	for _, bad := range []string{"/home/evil", "/home/odd", "gone.conf", "firewalld"} {
		if i.called(bad) {
			t.Errorf("%s touched: %q", bad, i.r.Calls())
		}
	}
	if st := LoadState(i.F); st.Phase != PhaseStaged || len(st.Enabled)+len(st.Active)+len(st.SetAside)+len(st.HomeModes) != 0 || len(st.Copied) != 2 {
		t.Errorf("state: %+v", st)
	}
	// a second rollback has nothing to undo
	n := len(i.r.Calls())
	if err := i.Rollback(context.Background()); err == nil || len(i.r.Calls()) != n {
		t.Errorf("second rollback: %v", err)
	}
}

func TestRollbackStopsWhenTheSyncFails(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseCutover, Copied: map[string]string{"/home/shop/htdocs/shop.ch": "/home/shop/webapps/shop"}, Enabled: []string{"nginx-rc.service"}})
	i.r.On(sys.CommandLine("runuser", "-u", "shop", "--", "sh", "-c", `rsync -aH --delete --link-dest="$1/" -- "$1/" "$2/"`, "sh", "/home/shop/htdocs/shop.ch", "/home/shop/webapps/shop"),
		sys.Result{ExitCode: 23, Stderr: "rsync: disk full"})
	err := i.Rollback(context.Background())
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	// tuimgmt keeps serving: nothing stopped, the cutover stays the state
	if i.called("systemctl") || i.called("apt-get") || LoadState(i.F).Phase != PhaseCutover {
		t.Errorf("went on: %q", i.r.Calls())
	}
}

func TestRollbackReportsServicesThatDontStart(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseCutover, Enabled: []string{"nginx-rc.service"}, Active: []string{"nginx-rc.service"}, Firewalld: true})
	i.r.On(sys.CommandLine("systemctl", "start", "nginx-rc.service"), sys.Result{ExitCode: 1, Stderr: "Job for nginx-rc.service failed"})
	err := i.Rollback(context.Background())
	if err == nil || !strings.Contains(err.Error(), "nginx-rc.service failed") {
		t.Fatalf("err = %v", err)
	}
	if !i.called("systemctl enable --now firewalld.service") || !i.called("systemctl enable nginx-rc.service") {
		t.Errorf("the rest didn't run: %q", i.r.Calls())
	}
}

func TestCleanup(t *testing.T) {
	i := newImporter(t, &State{
		Phase:    PhaseCutover,
		Copied:   map[string]string{"/home/shop/htdocs/shop.ch": "/home/shop/webapps/shop", "/home/x/htdocs/x.ch": "/etc"},
		Users:    []string{"shop", "root", "a b"},
		SetAside: []string{"/etc/fail2ban/jail.local"},
		DBUsers:  []string{"shop", "x'; DROP DATABASE mysql; --"},
	})
	write(t, i.root, map[string]string{
		"/etc/apt/sources.list.d/runcloud.list":    "deb x",
		"/etc/apt/sources.list.d/sury.list":        "deb y",
		"/etc/fail2ban/jail.local.runcloud-import": "x",
		"/opt/RunCloud/x":                          "x",
		"/home/shop/logs/x":                        "x",
		"/etc/motd":                                "Made with love by RunCloud Team",
		"/etc/profile.d/runcloudpath.sh":           "export PATH=/RunCloud/Packages/apache2-rc/bin:$PATH",
	})
	i.r.On(sys.CommandLine("dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n"), sys.Result{Stdout: `nginx installed
nginx-rc config-files
runcloud-agent installed
php82rc installed
php82rc-fpm installed
php8.3-fpm installed
apache2-rc not-installed
firewalld installed
restic installed
restic-rc installed
`})
	if err := i.Cleanup(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(i.r.Calls(), "\n"))
	}
	for _, w := range [][]string{
		{"apt-get", " purge nginx-rc runcloud-agent php82rc php82rc-fpm firewalld restic-rc"},
		{"install -d -m 700 " + BackupDir},
		{"mv -T -- /opt/RunCloud " + BackupDir + "/opt-RunCloud"},
		{"mv -T -- /etc/profile.d/runcloudpath.sh " + BackupDir + "/runcloudpath.sh"},
		{"mv -T -- /etc/motd " + BackupDir + "/motd"},
		{"mv -T -- /home/shop/logs " + BackupDir + "/shop-logs"},
		{"runuser -u shop -- sh -c", "find", "-delete", " /home/shop/webapps/shop"},
		{"rmdir -- /home/shop/webapps/shop"},
		{"runuser -u shop -- sh -c", "setfacl -R -b"},
		{"gpasswd -d shop users-rc"},
		{"userdel runcloud"}, {"groupdel users-rc"},
		{"rm -rf -- " + WorkDir},
	} {
		if !i.called(w...) {
			t.Errorf("not run: %q\n%s", w, strings.Join(i.r.Calls(), "\n"))
		}
	}
	// the folder is emptied by its user (a symlink in it must not lead root anywhere)
	for _, c := range i.r.Calls() {
		if strings.HasPrefix(c, "rm ") && c != "rm -rf -- "+WorkDir || strings.Contains(c, "find") && !strings.HasPrefix(c, "runuser -u shop") {
			t.Errorf("root deletes in a user's folder: %s", c)
		}
	}
	for _, bad := range []string{"-u root", "'a b'", "/etc", "rmdir -- /home/x", "/home/root"} {
		if i.called(bad) && bad != "/etc" {
			t.Errorf("%s touched: %q", bad, i.r.Calls())
		}
	}
	if i.called("runuser -u x") || i.called("rmdir -- /etc") {
		t.Errorf("a folder outside /home/<user>/webapps is removed: %q", i.r.Calls())
	}
	// the accounts for other hosts go; a name that isn't one never reaches SQL
	in := strings.Join(i.r.Stdins(), "")
	if !strings.Contains(in, "DROP USER IF EXISTS 'shop'@'%';") || strings.Contains(in, "DROP DATABASE") {
		t.Errorf("SQL: %q", in)
	}
	if i.F.Exists("/etc/apt/sources.list.d/runcloud.list") || !i.F.Exists("/etc/apt/sources.list.d/sury.list") || i.F.Exists("/etc/fail2ban/jail.local.runcloud-import") {
		t.Error("apt sources / set-aside files not as expected")
	}
	if st := LoadState(i.F); st.Phase != PhaseCleaned || len(st.DBUsers) != 0 || len(st.SetAside) != 0 {
		t.Errorf("state: %+v", st)
	}
}

func TestCleanupKeepsThePhaseOnErrors(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseCutover, Copied: map[string]string{"/home/shop/htdocs/shop.ch": "/home/shop/webapps/shop"}, Users: []string{"shop"}})
	i.r.On(sys.CommandLine("rmdir", "--", "/home/shop/webapps/shop"), sys.Result{ExitCode: 1, Stderr: "Directory not empty"})
	i.r.On(sys.CommandLine("getent", "passwd", "runcloud"), sys.Result{ExitCode: 2})
	i.r.On(sys.CommandLine("getent", "group", "users-rc"), sys.Result{ExitCode: 2})
	err := i.Cleanup(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Directory not empty") {
		t.Fatalf("err = %v", err)
	}
	if i.called("userdel") || i.called("groupdel") {
		t.Errorf("a user or group that isn't there is deleted: %q", i.r.Calls())
	}
	if !i.called("gpasswd -d shop users-rc") { // the rest still runs
		t.Errorf("stopped at the first error: %q", i.r.Calls())
	}
	if LoadState(i.F).Phase != PhaseCutover { // so it can run again
		t.Error("phase changed though the clean-up failed")
	}

	// a failing purge stops before anything is moved or deleted
	i = newImporter(t, &State{Phase: PhaseCutover, Users: []string{"shop"}})
	i.r.On(sys.CommandLine("dpkg-query", "-W", "-f=${Package} ${db:Status-Status}\n"), sys.Result{Stdout: "nginx-rc installed\n"})
	i.r.On("env DEBIAN_FRONTEND=noninteractive apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold purge nginx-rc", sys.Result{ExitCode: 100})
	if err := i.Cleanup(context.Background()); err == nil || i.called("mv") || i.called("runuser") || i.called("rm ") {
		t.Errorf("err = %v, calls %q", err, i.r.Calls())
	}
}

func TestDownload(t *testing.T) {
	sim := sys.CommandLine("apt-get", append([]string{"install", "-s", "-o", "Dir::Cache::archives=" + NewDebs}, bootstrap.StagedPackages...)...)
	i := newImporter(t, nil)
	write(t, i.root, map[string]string{
		NewDebs + "/nginx_1.26_amd64.deb": "x", NewDebs + "/nginx-common_1.26_all.deb": "x", NewDebs + "/ufw_0.36_all.deb": "x", NewDebs + "/nginx.txt": "x",
		NginxBin: "x",
	})
	i.r.On(sim, sys.Result{Stdout: `Reading package lists...
Remv runcloud-agent [2.9.1+1]
Remv nginx-rc [1.27.4-1+ubuntu24.04] [other-rc:amd64 ]
Inst nginx (1.26 Ubuntu:24.04 [amd64])
Remv
Conf nginx (1.26 Ubuntu:24.04 [amd64])
`})
	if err := i.download(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, w := range [][]string{
		{"install -d -m 755 " + NewDebs + "/partial " + RollbackDebs},
		{"apt-get", " update"},
		{"apt-get", "install --download-only -o Dir::Cache::archives=" + NewDebs + " nginx ufw"},
		// exactly the installed versions, into the rollback folder
		{"apt-get download", " sh " + RollbackDebs + " runcloud-agent=2.9.1+1 nginx-rc=1.27.4-1+ubuntu24.04"},
		{"dpkg-deb -x " + NewDebs + "/nginx_1.26_amd64.deb " + NginxRoot},
	} {
		if !i.called(w...) {
			t.Errorf("not run: %q\n%s", w, strings.Join(i.r.Calls(), "\n"))
		}
	}
	if i.called("dpkg-deb", "nginx-common") || i.called("dpkg-deb", "ufw") || i.called("dpkg-deb", "nginx.txt") {
		t.Errorf("unpacked too much: %q", i.r.Calls())
	}

	// nothing removed: nothing to download for a rollback; no nginx package: an error
	i = newImporter(t, nil)
	write(t, i.root, map[string]string{NewDebs + "/ufw_0.36_all.deb": "x"})
	if err := i.download(context.Background()); err == nil || !strings.Contains(err.Error(), "no nginx binary") {
		t.Errorf("err = %v", err)
	}
	if i.called("apt-get download") {
		t.Error("downloads without a removed package")
	}
	// the packages RunCloud needs for a rollback can't be had: the stage stops
	i = newImporter(t, nil)
	i.r.On(sim, sys.Result{Stdout: "Remv nginx-rc [1.27]\n"})
	i.r.On(sys.CommandLine("sh", "-c", `cd "$1" && shift && exec apt-get download "$@"`, "sh", RollbackDebs, "nginx-rc=1.27"), sys.Result{ExitCode: 100, Stderr: "E: Can't find a source"})
	if err := i.download(context.Background()); err == nil || !strings.Contains(err.Error(), "rollback") || i.called("dpkg-deb") {
		t.Errorf("err = %v", err)
	}
	// apt-get update fails
	i = newImporter(t, nil)
	i.r.On("env DEBIAN_FRONTEND=noninteractive apt-get -y -o DPkg::Lock::Timeout=300 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold update", sys.Result{ExitCode: 100, Stderr: "E: no network"})
	if err := i.download(context.Background()); err == nil || !strings.Contains(err.Error(), "no network") || i.called("--download-only") {
		t.Errorf("err = %v", err)
	}
}

func TestStageRefusesAForeignPolicyRC(t *testing.T) {
	i := newImporter(t, nil)
	i.Plan = []Planned{{App: App{Name: "shop"}, Site: sites.Site{Domain: "shop.ch", User: "shop"}}}
	write(t, i.root, map[string]string{NewDebs + "/nginx_1.26_amd64.deb": "x", NginxBin: "x", policyRC: "#!/bin/sh\nexit 101\n"})
	err := i.Stage(context.Background())
	if err == nil || !strings.Contains(err.Error(), policyRC) || len(i.setups) != 0 {
		t.Fatalf("err = %v", err)
	}
	if b, _ := i.F.ReadFile(policyRC); string(b) != "#!/bin/sh\nexit 101\n" {
		t.Errorf("someone else's policy-rc.d changed: %q", b)
	}
}

// The setup fails: policy-rc.d must not stay (it would keep nginx from
// starting for good), and nothing is copied.
func TestStageRemovesPolicyRCWhenTheSetupFails(t *testing.T) {
	i := newImporter(t, nil)
	i.Plan = []Planned{{App: App{Name: "shop"}, Site: sites.Site{Domain: "shop.ch", User: "shop", PHPVersion: "8.3"}}}
	write(t, i.root, map[string]string{NewDebs + "/nginx_1.26_amd64.deb": "x", NginxBin: "x"})
	var during string
	i.Setup = func(_ context.Context, r sys.Runner, o bootstrap.Options) error {
		b, _ := i.F.ReadFile(policyRC)
		during = string(b)
		i.setups = append(i.setups, o)
		if _, ok := r.(StageRunner); !ok {
			t.Errorf("the staged setup runs on %T", r)
		}
		return context.DeadlineExceeded
	}
	err := i.Stage(context.Background())
	if err == nil || !strings.Contains(err.Error(), "setup") {
		t.Fatalf("err = %v", err)
	}
	if during != policyRCScript {
		t.Errorf("policy-rc.d during the setup: %q", during)
	}
	if i.F.Exists(policyRC) {
		t.Error("policy-rc.d stays")
	}
	if o := i.setups[0]; !o.Staged || !o.PHP || !slices.Equal(o.PHPVersions, []string{"8.3"}) {
		t.Errorf("options: %+v", o)
	}
	if i.called("rsync") || LoadState(i.F).Phase != "" {
		t.Error("went on after the setup failed")
	}
}

func TestCheck(t *testing.T) {
	i := newImporter(t, &State{Phase: PhaseStaged, Sites: []string{"missing.ch"}})
	write(t, i.root, map[string]string{
		"/etc/nginx/nginx.conf":            "pid /run/nginx.pid;\nhttp {\n\tinclude /etc/nginx/sites-enabled/*;\n}\n",
		"/etc/nginx/sites-enabled/shop.ch": "server {\n\tlisten 80;\n\tlisten [::]:80;\n\tserver_name shop.ch;\n}\n",
	})
	err := i.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "missing.ch: no such site") {
		t.Fatalf("err = %v", err)
	}
	// its own nginx: tested, started, stopped; RunCloud's isn't touched
	test, start, quit := i.index(NginxBin+" -c /etc/nginx/tuimgmt-staging.conf -t"), i.index(NginxBin+" -c /etc/nginx/tuimgmt-staging.conf"), i.index(NginxBin+" -c /etc/nginx/tuimgmt-staging.conf -s quit")
	if test < 0 || quit < test {
		t.Errorf("nginx: test %d, start %d, quit %d: %q", test, start, quit, i.r.Calls())
	}
	if n := len(i.r.Calls()); n != 4 { // install -d, -t, start, quit
		t.Errorf("%d commands: %q", n, i.r.Calls())
	}
	if i.F.Exists("/etc/nginx/tuimgmt-staging.conf") {
		t.Error("the staging conf stays in /etc/nginx")
	}
	b, err := i.F.ReadFile(stagingDir + "/sites/shop.ch")
	if err != nil || !strings.Contains(string(b), stagingHTTP) || strings.Contains(string(b), "listen 80;") {
		t.Errorf("staged vhost: %q %v", b, err)
	}

	// nginx -t fails: nginx isn't started
	i = newImporter(t, &State{Phase: PhaseStaged})
	write(t, i.root, map[string]string{"/etc/nginx/nginx.conf": "pid /run/nginx.pid;\n"})
	i.r.On(sys.CommandLine(NginxBin, "-c", "/etc/nginx/tuimgmt-staging.conf", "-t"), sys.Result{ExitCode: 1, Stderr: "nginx: [emerg] unknown directive"})
	if err := i.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "unknown directive") || len(i.r.Calls()) != 2 {
		t.Errorf("err = %v, calls %q", err, i.r.Calls())
	}
	// without tuimgmt's nginx.conf there is nothing to check
	i = newImporter(t, &State{Phase: PhaseStaged})
	if err := i.Check(context.Background()); err == nil || len(i.r.Calls()) != 0 {
		t.Errorf("err = %v", err)
	}
}

func TestProbe(t *testing.T) {
	i := newImporter(t, nil)
	line := func(scheme, name, port string) string {
		return sys.CommandLine("curl", "-sS", "-k", "-o", "/dev/null", "--max-time", "30", "-w", "%{http_code} (%{size_download} bytes)",
			"--resolve", name+":"+port+":127.0.0.1", scheme+"://"+name+":"+port+"/")
	}
	i.r.On(line("https", "shop.ch", "443"), sys.Result{Stdout: "200 (1234 bytes)"})
	i.r.On(line("http", "down.ch", "18080"), sys.Result{Stdout: "000 (0 bytes)", Stderr: "curl: (7) Failed to connect\n", ExitCode: 7})
	if got := i.probe(context.Background(), "https", "shop.ch", "443"); got != "200 (1234 bytes)" {
		t.Error(got)
	}
	if got := i.probe(context.Background(), "http", "down.ch", "18080"); got != "no answer: curl: (7) Failed to connect" {
		t.Error(got)
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := addOnce(addOnce(addOnce(nil, "a"), "b"), "a"); !slices.Equal(got, []string{"a", "b"}) {
		t.Error(got)
	}
	for _, u := range []string{"runcloud-agent.service", "nginx-rc.service", "apache2-rc.service", "php82rc-fpm.service"} {
		if !rcUnit.MatchString(u) {
			t.Errorf("%s isn't RunCloud's", u)
		}
	}
	for _, u := range []string{"nginx.service", "php8.3-fpm.service", "ssh.service", "nginx-rc.service.d", "xnginx-rc.service", "mariadb.service", "supervisor.service", "fail2ban.service"} {
		if rcUnit.MatchString(u) {
			t.Errorf("%s counts as RunCloud's", u)
		}
	}
	for _, p := range []string{"nginx", "php8.3-fpm", "mariadb-server", "mysql-server", "restic", "ufw", "supervisor", "fail2ban", "redis-server", "xruncloud-agent"} {
		if rcPackage.MatchString(p) {
			t.Errorf("the clean-up would purge %s", p)
		}
	}
	// im.exec's error names the command and what it printed; the log has the line
	i := newImporter(t, nil)
	i.r.On(sys.CommandLine("mv", "a b", "c"), sys.Result{ExitCode: 1, Stderr: "mv: cannot stat\n"})
	if _, err := i.exec(context.Background(), "mv", "a b", "c"); err == nil || !strings.Contains(err.Error(), "mv: ") || !strings.Contains(err.Error(), "cannot stat") {
		t.Errorf("err = %v", err)
	}
	if len(i.logs) != 1 || i.logs[0] != "$ mv 'a b' c" {
		t.Errorf("log: %q", i.logs)
	}
	i.Log = nil
	i.Importer.log("no logger: %d", 1) // must not panic
}
