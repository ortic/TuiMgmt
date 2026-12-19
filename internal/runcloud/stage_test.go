package runcloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestStageRunner(t *testing.T) {
	ctx := context.Background()
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	var logs []string
	r := StageRunner{Runner: f, Nginx: NginxBin, Log: func(l string) { logs = append(logs, l) }}
	_, _ = r.Exec(ctx, "nginx", "-t")
	_, _ = r.Exec(ctx, "systemctl", "reload", "nginx")
	_, _ = r.Exec(ctx, "systemctl", "reload-or-restart", "nginx")
	_, _ = r.Exec(ctx, "chmod", "750", "/home/shop")
	_, _ = r.Exec(ctx, "chmod", "750", "/home/shop/htdocs")
	_, _ = r.Exec(ctx, "systemctl", "reload", "php8.3-fpm")
	_, _ = r.Stream(ctx, nil, "certbot", "certonly", "--webroot", "-w", "/var/www/acme", "-d", "a.example")
	want := []string{
		NginxBin + " -t",
		"chmod 750 /home/shop/htdocs",
		"systemctl reload php8.3-fpm",
		"certbot certonly --webroot -w " + ACMEWebroot + " -d a.example",
	}
	if got := f.Calls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(logs) != 3 {
		t.Errorf("logs: %q", logs)
	}
}

func TestPHPExtras(t *testing.T) {
	rc := []string{"php82rc", "php82rc-pecl-imagick", "php82rc-soap", "php82rc-pecl-swoole", "php82rc-gd", "php82rc-sqlite", "php83rc-tidy"}
	avail := []string{"php8.3-imagick", "php8.3-soap", "php8.3-sqlite3", "php8.3-tidy", "php8.3-swoole", "php8.3-gd"}
	got := PHPExtras("8.2", "8.3", rc, avail)
	if strings.Join(got, " ") != "php8.3-imagick php8.3-soap php8.3-sqlite3" {
		t.Errorf("got %v", got)
	}
}

func TestKeepPDFPolicy(t *testing.T) {
	root := t.TempDir()
	deny := `<policymap>
  <policy domain="coder" rights="none" pattern="PS" />
  <policy domain="coder" rights="none" pattern="PDF" />
</policymap>`
	write(t, root, map[string]string{
		"etc/ImageMagick-6/policy.xml": `<policy domain="coder" rights="read|write" pattern="PDF" />`,
		"etc/ImageMagick-7/policy.xml": deny,
	})
	f := sys.NewRealFiles(root, t.TempDir())
	changed, err := KeepPDFPolicy(f)
	if err != nil || len(changed) != 1 || changed[0] != "/etc/ImageMagick-7/policy.xml" {
		t.Fatalf("%v %v", changed, err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/ImageMagick-7/policy.xml"))
	if !strings.Contains(string(b), `rights="read|write" pattern="PDF"`) || !strings.Contains(string(b), `rights="none" pattern="PS"`) {
		t.Error(string(b))
	}
	// Without RunCloud's allowance nothing changes.
	root2 := t.TempDir()
	write(t, root2, map[string]string{"etc/ImageMagick-7/policy.xml": deny})
	if changed, _ := KeepPDFPolicy(sys.NewRealFiles(root2, t.TempDir())); len(changed) != 0 {
		t.Error(changed)
	}
}

func TestStagingConf(t *testing.T) {
	in := `server {
    listen 80;
    listen [::]:80;
    server_name a.example;
}
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
}
server {
    listen 80 default_server;
    listen 443 ssl default_server;
    ssl_reject_handshake on;
}`
	out := StagingConf(in)
	for _, w := range []string{"listen 127.0.0.1:18080;", "listen 127.0.0.1:18443 ssl;", "listen 127.0.0.1:18080 default_server;", "listen 127.0.0.1:18443 ssl default_server;"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in\n%s", w, out)
		}
	}
	if strings.Contains(out, "[::]") || strings.Contains(out, "listen 80") || strings.Contains(out, "listen 443") {
		t.Errorf("left over:\n%s", out)
	}
}

func TestLoadStateOldFormat(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{"etc/tuimgmt/runcloud-import.json": `{"/home/a/htdocs/a.example": "/home/a/webapps/a"}`})
	st := LoadState(sys.NewRealFiles(root, t.TempDir()))
	if st.Copied["/home/a/htdocs/a.example"] != "/home/a/webapps/a" || st.Phase != "" {
		t.Errorf("%+v", st)
	}
}
