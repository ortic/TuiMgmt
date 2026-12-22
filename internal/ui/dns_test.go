package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/certs"
	"tuimgmt/internal/sys"
)

type waitingRunner struct {
	sys.FakeRunner
	root string
}

func (w *waitingRunner) Exec(ctx context.Context, name string, args ...string) (sys.Result, error) {
	res, err := w.FakeRunner.Exec(ctx, name, args...)
	if name != "certbot" {
		return res, err
	}
	d := filepath.Join(w.root, "run/tuimgmt-dns")
	os.WriteFile(d+"/records", []byte("intern.shop.invalid "+strings.Repeat("x", 43)+"\n"), 0o600)
	os.WriteFile(d+"/ready", nil, 0o600)
	for range 1000 {
		if _, err := os.Stat(d + "/stop"); err == nil {
			return res, errors.New("killed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return res, nil
}

// The records of a waiting DNS validation show on the busy screen; x stops it.
func TestDNSValidationView(t *testing.T) {
	root := t.TempDir()
	r := &waitingRunner{root: root}
	r.Default(sys.Result{})
	deps := Deps{Runner: r, Files: sys.NewRealFiles(root, ""), Paths: sys.PathsUnder(root), DNS: &certs.DNSPrompt{}}
	s := newSitesScreen(deps)
	s.mode, s.busy = modeBusy, "HTTPS for intern.shop.invalid"
	sm, _ := deps.managers(nil)
	sm.Certs.CheckTXT = func(context.Context, string, string) error { return errors.New("not on ns1 yet") }
	res := make(chan error, 1)
	go func() {
		res <- sm.Certs.RequestDNS(context.Background(), "intern.shop.invalid", []string{"intern.shop.invalid"}, false)
	}()
	var v string
	for range 300 {
		if v = s.View(60, 20); strings.Contains(v, "not on ns1 yet") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	checkSize(t, fit(v, 60, 20), 60, 20)
	for _, want := range []string{"_acme-challenge.intern.shop.invalid", strings.Repeat("x", 43), "not on ns1 yet"} {
		if !strings.Contains(v, want) {
			t.Fatalf("lacks %q:\n%s", want, v)
		}
	}
	if len(s.Keys()) != 2 {
		t.Error("keys missing")
	}
	s.Update(press("x"))
	if err := <-res; err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("%v", err)
	}
}
