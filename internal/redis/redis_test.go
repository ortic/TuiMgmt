package redis

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestACLRoundTrip(t *testing.T) {
	acl := RenderACL(defaultOff, "aa", []User{{Name: "shop", Hash: "bb"}, {Name: "blog", Hash: "cc"}})
	if !strings.HasPrefix(acl, "user default off\nuser tuimgmt on #aa ~* &* +@all\nuser blog on #cc resetchannels ~blog:* &blog:* +@all -@dangerous -function -script|flush -script|kill -scan -randomkey -dbsize -pubsub|channels") {
		t.Errorf("acl:\n%s", acl)
	}
	us := parseACL(acl)
	if len(us) != 2 || us[0].Name != "blog" || us[1].Hash != "bb" {
		t.Errorf("%+v", us)
	}
	for _, bad := range []string{"", "default", "tuimgmt", "a b", "x*", "Shop", "a:b"} {
		if ValidName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSetupDrop(t *testing.T) {
	root := t.TempDir()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(root, ""))
	os.MkdirAll(filepath.Join(root, "etc/tuimgmt"), 0o700)
	os.MkdirAll(filepath.Join(root, "etc/redis"), 0o755)
	os.WriteFile(filepath.Join(root, PassFile), []byte("adminpw\n"), 0o600)
	os.WriteFile(filepath.Join(root, ACLFile), []byte(RenderACL(defaultOff, hash("adminpw"), nil)), 0o640)
	pw, err := m.SetupForSite(context.Background(), "shop_ch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetupForSite(context.Background(), "shop_ch"); err == nil {
		t.Error("twice")
	}
	acl, _ := os.ReadFile(filepath.Join(root, ACLFile))
	if !strings.Contains(string(acl), "user shop_ch on #"+hash(pw)+" resetchannels ~shop_ch:*") || strings.Contains(string(acl), pw) {
		t.Errorf("acl:\n%s", acl)
	}
	calls := strings.Join(r.Calls(), "\n")
	if strings.Contains(calls, pw) || strings.Contains(calls, "adminpw") || !strings.Contains(calls, "ACL LOAD") {
		t.Errorf("calls:\n%s", calls)
	}
	if err := m.DropForSite(context.Background(), "shop_ch"); err != nil {
		t.Fatal(err)
	}
	if us, _ := m.Users(); len(us) != 0 {
		t.Errorf("left %+v", us)
	}
	if u := URL("shop_ch", "p"); u != "redis://shop_ch:p@127.0.0.1:6379/0" {
		t.Error(u)
	}
}

func TestRefresh(t *testing.T) {
	root := t.TempDir()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(root, ""))
	os.MkdirAll(filepath.Join(root, "etc/tuimgmt"), 0o700)
	os.MkdirAll(filepath.Join(root, "etc/redis"), 0o755)
	os.WriteFile(filepath.Join(root, PassFile), []byte("adminpw\n"), 0o600)
	old := "user default off\nuser tuimgmt on #" + hash("adminpw") + " ~* &* +@all\nuser shop on #ab resetchannels ~shop:* &shop:* +@all -@dangerous\n"
	os.WriteFile(filepath.Join(root, ACLFile), []byte(old), 0o640)
	if ch, err := m.Refresh(context.Background()); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	acl, _ := os.ReadFile(filepath.Join(root, ACLFile))
	if !strings.Contains(string(acl), "user shop on #ab resetchannels ~shop:* &shop:* +@all -@dangerous -function") || !strings.Contains(strings.Join(r.Calls(), "\n"), "ACL LOAD") {
		t.Errorf("acl:\n%s", acl)
	}
	if ch, err := m.Refresh(context.Background()); err != nil || ch {
		t.Errorf("second refresh: %v %v", ch, err)
	}
}

func TestShared(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ conf, line string }{
		{"port 6379\n# requirepass foobared\n", "user default on nopass ~* &* +@all"},
		{"requirepass \"s3cret\"\n", "user default on #" + hash("s3cret") + " ~* &* +@all"},
	} {
		root := t.TempDir()
		r := &sys.FakeRunner{}
		r.Default(sys.Result{})
		m := NewManager(r, sys.NewRealFiles(root, ""))
		for p, c := range map[string]string{Binary: "", Conf: tc.conf, PassFile: "adminpw\n"} {
			os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
			os.WriteFile(filepath.Join(root, p), []byte(c), 0o600)
		}
		first := func() string {
			b, _ := os.ReadFile(filepath.Join(root, ACLFile))
			l, _, _ := strings.Cut(string(b), "\n")
			return l
		}
		if err := m.Install(ctx, true); err != nil || first() != tc.line {
			t.Fatalf("install: %v %q", err, first())
		}
		// Whatever writes the file later keeps it.
		if _, err := m.SetupForSite(ctx, "shop"); err != nil || first() != tc.line {
			t.Errorf("attach: %v %q", err, first())
		}
		if ch, err := m.Refresh(ctx); err != nil || ch || first() != tc.line {
			t.Errorf("refresh: %v %v %q", ch, err, first())
		}
		if err := m.Install(ctx, false); err != nil || first() != tc.line {
			t.Errorf("install again: %v %q", err, first())
		}
		if err := m.SetShared(ctx, false); err != nil || m.Shared() || first() != defaultOff {
			t.Errorf("off: %v %q", err, first())
		}
		if !strings.Contains(strings.Join(r.Calls(), "\n"), "CLIENT KILL USER default") {
			t.Error("open connections stay")
		}
		// Turned off, an import's setup doesn't open it again.
		if err := m.Install(ctx, true); err != nil || m.Shared() {
			t.Errorf("reopened: %v", err)
		}
		if us, _ := m.Users(); len(us) != 1 {
			t.Errorf("users %+v", us)
		}
		if err := m.SetShared(ctx, true); err != nil || first() != tc.line {
			t.Errorf("on: %v %q", err, first())
		}
	}
}

func TestInstallTurnsTheDefaultUserOff(t *testing.T) {
	root := t.TempDir()
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	m := NewManager(r, sys.NewRealFiles(root, ""))
	for _, p := range []string{Binary, Conf} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), nil, 0o600)
	}
	os.MkdirAll(filepath.Join(root, "etc/tuimgmt"), 0o700)
	if err := m.Install(context.Background(), false); err != nil || m.Shared() {
		t.Errorf("%v %v", err, m.Shared())
	}
}
