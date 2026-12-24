package tasks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

func TestCalendar(t *testing.T) {
	for spec, want := range map[string]string{
		"* * * * *":            "minutely",
		"0 * * * *":            "hourly",
		"@daily":               "daily",
		"*/5 * * * *":          "*:00/5",
		"30 2 * * *":           "*-*-* 02:30",
		"0 4 * * 1":            "Mon *-*-* 04:00",
		"0 8-18/2 * * mon-fri": "Mon,Tue,Wed,Thu,Fri *-*-* 08..18/2:00",
		"15 6 1 jan,jul *":     "*-01,07-01 06:15",
		"0 0 * * 5-7":          "Fri,Sat,Sun *-*-* 00:00",
		"0 0 * * 0":            "Sun *-*-* 00:00",
		"0 0 * * */2":          "Tue,Thu,Sat,Sun *-*-* 00:00",
		"0 0 */2 * *":          "*-*-01/2 00:00",
		"5,35 1-3 * * *":       "*-*-* 01..03:05,35",
	} {
		got, err := calendar(spec)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", spec, got, err, want)
			continue
		}
		if _, err := exec.LookPath("systemd-analyze"); err == nil {
			if out, err := exec.Command("systemd-analyze", "calendar", "--", got).CombinedOutput(); err != nil {
				t.Errorf("%s: systemd refuses %q: %s", spec, got, out)
			}
		}
	}
	for _, bad := range []string{"@reboot", "0 0 1 * 1", "60 * * * *", "5/10 * * * *", "5-1 * * * *", "* * * *", "*/0 * * * *", "x * * * *", "0 0 , * *"} {
		if got, err := calendar(bad); err == nil {
			t.Errorf("%s accepted: %q", bad, got)
		}
	}
}

func cronSetup(t *testing.T) (*Manager, *sys.FakeRunner, string, sites.Site) {
	root := t.TempDir()
	for _, d := range []string{Dir, cronDir, spoolDir} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	return NewManager(r, sys.NewRealFiles(root, "")), r, root,
		sites.Site{Domain: "blog.ch", User: "blog", Type: sites.PHP, PHPVersion: "8.4", Managed: true}
}

const blogCron = `PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# the scheduler
* * * * * blog cd /home/blog/htdocs/blog.ch && /usr/bin/php8.4 artisan schedule:run > /dev/null 2>&1
0 3 * * * blog cd /home/blog/htdocs/blog.ch.old && ./x
0 4 * * * other /home/other/run
@daily root tar c /home/blog/htdocs/blog.ch
@daily root tar c /home/blog/htdocs/blog.ch.old
`

func TestCronJobsOfASite(t *testing.T) {
	m, _, root, s := cronSetup(t)
	os.WriteFile(filepath.Join(root, cronDir, "blog"), []byte(blogCron), 0o644)
	os.WriteFile(filepath.Join(root, cronDir, "blog.bak"), []byte(blogCron), 0o644) // cron skips it
	os.WriteFile(filepath.Join(root, spoolDir, "blog"), []byte("MAILTO=a@b.ch\n0 5\t* * 1  echo 100\\% done\n"), 0o600)
	js := m.CronJobs(s)
	var got []string
	for _, j := range js {
		got = append(got, j.Where()+" "+j.User)
	}
	want := "/etc/cron.d/blog:4 blog|/etc/cron.d/blog:7 root|/var/spool/cron/crontabs/blog:2 blog"
	if strings.Join(got, "|") != want {
		t.Fatalf("%v", got)
	}
	if tk, err := js[0].Task(s); err != nil || tk.Name != "scheduler" || tk.Schedule != "minutely" || tk.Command != "/usr/bin/php8.4 artisan schedule:run" {
		t.Errorf("%+v %v", tk, err)
	}
	if _, err := js[1].Task(s); err == nil {
		t.Error("a job of root became the site user's")
	}
	if tk, err := js[2].Task(s); err != nil || tk.Command != "cd && echo 100% done" || tk.Schedule != "Mon *-*-* 05:00" {
		t.Errorf("%+v %v", tk, err)
	}
	for _, text := range []string{"CRON_TZ=Asia/Tokyo\n0 5 * * * x\n", "PATH=/opt/bin:/bin\n0 5 * * * x\n", "0 5 * * * mail x%hello\n", "0 5 * * * x \x1b[2J\n"} {
		if tk, err := parseCron("f", "blog", text)[0].Task(s); err == nil {
			t.Errorf("%q translated to %+v", text, tk)
		}
	}
}

func TestAdopt(t *testing.T) {
	m, r, root, s := cronSetup(t)
	ctx := context.Background()
	file := filepath.Join(root, cronDir, "blog")
	os.WriteFile(file, []byte(blogCron), 0o644)
	if err := m.Add(ctx, s, Laravel(s)); err == nil || !strings.Contains(err.Error(), "/etc/cron.d/blog:4") {
		t.Fatalf("a second scheduler next to cron's: %v", err)
	}
	j := m.CronJobs(s)[0]
	tk, _ := j.Task(s)

	// systemd refuses: cron goes on as before
	enable := sys.CommandLine("systemctl", "enable", "--now", "--quiet", "tuimgmt-task-blog.ch--scheduler.timer")
	r.On(enable, sys.Result{ExitCode: 1, Stderr: "no"})
	if err := m.Adopt(ctx, s, j, tk); err == nil {
		t.Fatal("no error")
	}
	if b, _ := os.ReadFile(file); string(b) != blogCron {
		t.Errorf("not restored:\n%s", b)
	}
	if m.F.Exists(Dir + "/tuimgmt-task-blog.ch--scheduler.timer") {
		t.Error("units left")
	}

	r.On(enable, sys.Result{})
	if err := m.Adopt(ctx, s, j, tk); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(file)
	if !strings.Contains(string(b), "\n# moved to the tuimgmt task scheduler of blog.ch: * * * * * blog cd") || strings.Count(string(b), "\n") != strings.Count(blogCron, "\n") {
		t.Errorf("%s", b)
	}
	if ts, _ := m.List(ctx, s.Domain); len(ts) != 1 || ts[0].Command != "/usr/bin/php8.4 artisan schedule:run" {
		t.Errorf("%+v", ts)
	}
	for _, x := range m.CronJobs(s) {
		if x.User == "blog" {
			t.Errorf("still a cron job: %+v", x)
		}
	}
	if err := m.Adopt(ctx, s, j, Task{Name: "other", Schedule: "daily", Command: "x"}); err == nil {
		t.Error("moved a line that isn't there any more")
	}

	// the user's own crontab goes through crontab(1)
	os.WriteFile(filepath.Join(root, spoolDir, "blog"), []byte("0 5 * * * ./x\n"), 0o600)
	js := m.CronJobs(s)
	j = js[len(js)-1]
	if tk, _ = j.Task(s); m.Adopt(ctx, s, j, Task{Name: "scheduler", Schedule: "daily", Command: "x"}) == nil {
		t.Error("replaced another task")
	}
	if err := m.Adopt(ctx, s, j, tk); err != nil {
		t.Fatal(err)
	}
	if in := r.Stdins(); len(in) != 1 || in[0] != "# moved to the tuimgmt task cron of blog.ch: 0 5 * * * ./x\n" {
		t.Errorf("%q", in)
	}
}

// What a run leaves in the background (Laravel's runInBackground) must go on.
func TestBackgroundProcessesSurvive(t *testing.T) {
	m, _, root, s := cronSetup(t)
	ctx := context.Background()
	if err := m.Add(ctx, s, Laravel(s)); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(root, Dir, "tuimgmt-task-blog.ch--scheduler.service")
	b, _ := os.ReadFile(f)
	if !strings.Contains(string(b), "\nKillMode=process\n") {
		t.Fatalf("%s", b)
	}
	os.WriteFile(f, []byte(strings.Replace(string(b), "KillMode=process\n", "", 1)), 0o644) // as older versions wrote it
	if n, err := m.Repair(ctx); n != 1 || err != nil {
		t.Errorf("%d %v", n, err)
	}
	if n, err := m.Repair(ctx); n != 0 || err != nil {
		t.Errorf("second run: %d %v", n, err)
	}
	if c, _ := os.ReadFile(f); string(c) != string(b) {
		t.Errorf("%s", c)
	}
}
