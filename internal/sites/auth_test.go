package sites

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestAuth(t *testing.T) {
	m, f, root := testManager(t)
	ctx := context.Background()
	s := Site{Domain: "shop.ch", User: "shop", Type: Static}
	if err := m.Create(ctx, s, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	s, _ = m.Get("shop.ch")
	f.On("openssl passwd -6 -stdin", sys.Result{Stdout: "$6$salt$hash1\n"})
	if err := m.SetAuthUser(ctx, s, "bad:name", "pw"); err == nil {
		t.Fatal("a name with : must be refused")
	}
	if err := m.SetAuthUser(ctx, s, "anna", "two\nlines"); err == nil {
		t.Fatal("a password with a newline must be refused")
	}
	if err := m.SetAuthUser(ctx, s, "anna", "secret"); err != nil {
		t.Fatal(err)
	}
	if st := f.Stdins(); st[len(st)-1] != "secret\n" {
		t.Errorf("stdin %q", st)
	}
	if strings.Contains(strings.Join(f.Calls(), "\n"), "secret") {
		t.Error("the password must not be in argv")
	}
	s, _ = m.Get("shop.ch")
	conf, _ := os.ReadFile(filepath.Join(root, s.Conf))
	if !s.Auth || !strings.Contains(string(conf), "auth_basic_user_file /etc/nginx/tuimgmt/auth/shop.ch.htpasswd;") ||
		!strings.Contains(string(conf), "auth_basic off;") {
		t.Fatalf("vhost:\n%s", conf)
	}
	pw := filepath.Join(root, s.AuthFile())
	st, err := os.Stat(pw)
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("htpasswd %v %v", st, err)
	}
	if !strings.Contains(strings.Join(f.Calls(), "\n"), "chgrp www-data /etc/nginx/tuimgmt/auth/shop.ch.htpasswd") {
		t.Error("no chgrp")
	}
	f.On("openssl passwd -6 -stdin", sys.Result{Stdout: "$6$salt$hash2\n"})
	_ = m.SetAuthUser(ctx, s, "ben", "other")
	_ = m.SetAuthUser(ctx, s, "anna", "new")
	b, _ := os.ReadFile(pw)
	if string(b) != "anna:$6$salt$hash2\nben:$6$salt$hash2\n" {
		t.Fatalf("htpasswd:\n%s", b)
	}
	if us, _ := m.AuthUsers(s); strings.Join(us, ",") != "anna,ben" {
		t.Errorf("users %v", us)
	}
	if err := m.RemoveAuthUser(ctx, s, "anna"); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveAuthUser(ctx, s, "ben"); err == nil {
		t.Fatal("removing the last user would open the site")
	}
	if s, _ = m.Get("shop.ch"); !s.Auth {
		t.Fatal("protection off")
	}
	if err := m.AuthOff(ctx, s); err != nil {
		t.Fatal(err)
	}
	s, _ = m.Get("shop.ch")
	conf, _ = os.ReadFile(filepath.Join(root, s.Conf))
	if s.Auth || strings.Contains(string(conf), "auth_basic") {
		t.Fatalf("still protected:\n%s", conf)
	}
	if _, err := os.Stat(pw); !os.IsNotExist(err) {
		t.Error("htpasswd left behind")
	}
}
