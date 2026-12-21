package runcloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestCopy(t *testing.T) {
	ctx := context.Background()
	apps := realServer(t)
	a := apps[0]
	s, _, err := a.Site([]string{"8.3"})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write(t, root, map[string]string{"opt/RunCloud/.ssh/demo_app_rsa": "KEY\n"})
	if err := os.MkdirAll(filepath.Join(root, "home/demo_app/.ssh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a.DeployKey, filepath.Join(root, "home/demo_app/.ssh/id_rsa")); err != nil {
		t.Fatal(err)
	}
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	r.On(sys.CommandLine("mariadb", "--batch", "-N", "-e", "SELECT Host FROM mysql.user WHERE User = 'demo_app'"), sys.Result{Stdout: "%\n"})
	r.On(sys.CommandLine("mariadb", "--batch", "-N", "--raw", "-e", "SHOW CREATE USER 'demo_app'@'%'"),
		sys.Result{Stdout: "CREATE USER `demo_app`@`%` IDENTIFIED BY PASSWORD '*ABC'\n"})
	r.On(sys.CommandLine("mariadb", "--batch", "-N", "--raw", "-e", "SHOW GRANTS FOR 'demo_app'@'%'"),
		sys.Result{Stdout: "GRANT USAGE ON *.* TO `demo_app`@`%` IDENTIFIED BY PASSWORD '*ABC'\nGRANT ALL PRIVILEGES ON `demo\\_app`.* TO `demo_app`@`%`\n"})
	f := sys.NewRealFiles(root, t.TempDir())
	c := &Copier{R: r, F: f}
	if err := c.Copy(ctx, a, s); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, w := range []string{
		"runuser -u demo_app -- sh -c",
		"/home/demo_app/webapps/demo-app /home/demo_app/htdocs/card.example.com /home/demo_app/htdocs",
		"mariadb --batch",
		"bootstrap/cache/*.php",
	} {
		if !strings.Contains(calls, w) {
			t.Errorf("no %q in\n%s", w, calls)
		}
	}
	if strings.Contains(calls, "*ABC") {
		t.Error("the password hash went into argv")
	}
	in := r.Stdins()
	if len(in) != 4 || in[2] != "KEY\n" {
		t.Fatalf("stdins: %q", in)
	}
	want := "CREATE USER `demo_app`@`localhost` IDENTIFIED BY PASSWORD '*ABC';\n" +
		"GRANT USAGE ON *.* TO `demo_app`@`localhost` IDENTIFIED BY PASSWORD '*ABC';\n" +
		"GRANT ALL PRIVILEGES ON `demo\\_app`.* TO `demo_app`@`localhost`;\n"
	if in[3] != want {
		t.Errorf("SQL:\n%s\nwant\n%s", in[3], want)
	}
	if c.Copied()[s.Dir()] != a.Root {
		t.Errorf("state: %v", c.Copied())
	}

	// A second run syncs the same folder; another site's folder is refused.
	if err := c.CopyFiles(ctx, a, s); err != nil {
		t.Errorf("again: %v", err)
	}
	write(t, root, map[string]string{"home/demo_app/htdocs/other.example.com/x": ""})
	s.Domain = "other.example.com"
	if err := c.CopyFiles(ctx, a, s); err == nil || !strings.Contains(err.Error(), "wasn't filled by the import") {
		t.Errorf("existing folder: %v", err)
	}
}

func TestLocalDBUserExists(t *testing.T) {
	r := &sys.FakeRunner{}
	r.On(sys.CommandLine("mariadb", "--batch", "-N", "-e", "SELECT Host FROM mysql.user WHERE User = 'shop'"), sys.Result{Stdout: "%\nlocalhost\n"})
	c := &Copier{R: r}
	a := App{Env: map[string]string{"DB_USERNAME": "shop", "DB_HOST": "127.0.0.1"}}
	if err := c.LocalDBUser(context.Background(), a); err != nil || len(r.Stdins()) != 0 {
		t.Errorf("%v %v", err, r.Stdins())
	}
	a.Env["DB_HOST"] = "db.example.com"
	if err := c.LocalDBUser(context.Background(), a); err != nil {
		t.Error(err)
	}
	a.Env["DB_USERNAME"], a.Env["DB_HOST"] = "x'; DROP", "localhost"
	if err := c.LocalDBUser(context.Background(), a); err == nil {
		t.Error("odd name accepted")
	}
}
