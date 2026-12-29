package sites

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/sys"
)

// An open TUI holds the sites as they were; a change from there must not
// undo what the CLI changed since.
func TestChangesFromAnOldList(t *testing.T) {
	m, f, _ := testManager(t)
	f.On("openssl passwd -6 -stdin", sys.Result{Stdout: "$6$abc\n"})
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "shop.ch", User: "shop", Type: Static}, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	stale, _ := m.Get("shop.ch")
	if err := m.SetAuthUser(ctx, stale, "anna", "pw"); err != nil {
		t.Fatal(err)
	}
	ns := stale
	ns.Allow = []string{"10.0.0.0/8"}
	if err := m.Edit(ctx, stale, ns, true); err != nil {
		t.Fatal(err)
	}
	ns = stale
	ns.Aliases = []string{"www.shop.ch"}
	for what, err := range map[string]error{"edit": m.Edit(ctx, stale, ns, true), "limits": m.SetLimits(ctx, stale, 10, 0, 0), "https off": m.DisableHTTPS(ctx, stale, false)} {
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	s, _ := m.Get("shop.ch")
	if !s.Auth || !slices.Equal(s.Allow, []string{"10.0.0.0/8"}) || len(s.Aliases) != 1 || s.UploadMB != 10 {
		t.Errorf("%+v", s)
	}
	if err := m.Delete(ctx, stale, DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetLimits(ctx, stale, 10, 0, 0); err == nil {
		t.Error("changed a deleted site")
	}
}

type fakeTasks struct{ removed string }

func (f *fakeTasks) RemoveSite(_ context.Context, d string) error            { f.removed = d; return nil }
func (f *fakeTasks) Repair(context.Context) (int, error)                     { return 0, nil }
func (f *fakeTasks) ChangePHP(context.Context, string, string, string) error { return nil }

func TestDeleteGoesOnWithoutCertbot(t *testing.T) {
	m, f, _ := testManager(t)
	m.Certs = certs.NewManager(f, m.F, "a@b.ch")
	k := &fakeTasks{}
	m.Tasks = k
	ctx := context.Background()
	if err := m.Create(ctx, Site{Domain: "shop.ch", User: "shop", Type: Static}, CreateOptions{HTTPS: true, TLS: HTTPSOptions{SkipDNS: true}}); err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get("shop.ch")
	f.On(sys.CommandLine("certbot", "delete", "--cert-name", "shop.ch", "--non-interactive"), sys.Result{ExitCode: 1, Stderr: "Another instance of Certbot is already running."})
	err := m.Delete(ctx, s, DeleteOptions{Files: true})
	var ee *sys.ExitError
	if !errors.As(err, &ee) || !strings.Contains(err.Error(), "tuimgmt cert rm shop.ch") {
		t.Errorf("error: %v", err)
	}
	if k.removed != "shop.ch" || !strings.Contains(strings.Join(f.Calls(), "\n"), `rm -rf -- "$1"' sh /home/shop/htdocs/shop.ch`) {
		t.Errorf("tasks %q; calls:\n%s", k.removed, strings.Join(f.Calls(), "\n"))
	}
}
