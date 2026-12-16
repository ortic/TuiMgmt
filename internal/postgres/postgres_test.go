package postgres

import (
	"context"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestSetupForSite(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(t.TempDir(), ""))
	pw, err := m.SetupForSite(context.Background(), "shop_ch")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(r.Calls(), "\n"), pw) {
		t.Error("password on a command line")
	}
	in := strings.Join(r.Stdins(), "\n")
	for _, want := range []string{`CREATE ROLE "shop_ch" LOGIN PASSWORD '` + pw + `'`, `CREATE DATABASE "shop_ch" OWNER "shop_ch"`, `REVOKE ALL ON DATABASE "shop_ch" FROM PUBLIC`} {
		if !strings.Contains(in, want) {
			t.Errorf("missing %q in %s", want, in)
		}
	}
	for _, bad := range []string{"postgres", "pg_x", "a-b", `a"b`, "A", ""} {
		if _, err := m.SetupForSite(context.Background(), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if u := DatabaseURL("a", "p", "a"); u != "postgres://a:p@127.0.0.1:5432/a" {
		t.Error(u)
	}
}

func TestSetupExists(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{Stdout: "1\n"})
	m := NewManager(r, sys.NewRealFiles(t.TempDir(), ""))
	if _, err := m.SetupForSite(context.Background(), "shop_ch"); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("err %v", err)
	}
}
