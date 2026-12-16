package users

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

const (
	keyEd    = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICGzp8etvtezXbcj6fZMAUNCrU4YagNXJd0ikZi44OgB anna@laptop"
	keyRSA   = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQDMHvycU4Veni8pa488STfH0P57YlmP52zAfRXtuF/JsEOkSVvk+KFDZvPg0BXRVsPEQETFTGXz/DK387q35Sm3u+EZV/jRHDgOD1cBGwAgLuqrG2XTvYgVF9N08OWg+QaFJ8tUVnTA1Co2oFHAm3LQb9IIZibeaFY/QFyPRpuvw3SHUyGR474l9F4jmbpw8wMrJMSvKSvh/qBat5nxN4dp2hXDrviTGV9nvDARn9iLCKI8FW3hetd8LqbtL+DMozFCA8DJuKcVTisEnb2LSbTJo68qYSW/MyTnEuN0zOMjtpSSYJreaPmnwX8WMw/S58DTZ9c0xVn9nK7vv/dCgair2XXatDTlVsdarDmNkWRCmHDKVCE8OeYMCo5c7wGtEpS8+bhe0RcS2pWCTDX1skfJfCRhyATb1z7/oC6v2WUBtD9cf76PYr0mjxDHPhMn39yIYvQCIpp+NyYxXpb5tBv0cbI+I7znTi/rN260Q9ssppSFX0E3Ch4I4tV8Q98hGhc= bob"
	keyECDSA = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBNlL5/G66VvVsDh4aX6dNyqDixCZlwE7hPSy7fnz0os+mTqxVGIgijhnEAgZGmbAkJufvqxQQOkBgP6VRWlIflY="
	keyWeak  = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQCd5YzHVPw+EClSho2TOgExmClu9fC13tCRLDAK8x73+laBRwRG8f1NpQJbjrY+nYD65ETnPrEgTPjniUbj1tHQ4j4Jp+Bmg6MGJnz7E/3qCTI5+x/dEMLkFRvBI/XhRUwNUhV6qFYLX3I2xO9Mcq8RVM4zujZjO+0Ym+VfgO6Gzw=="
)

func TestParseKey(t *testing.T) {
	cases := []struct{ line, fp, typ string }{
		{keyEd, "SHA256:00WcX3Pc1fCcYdV9NjtFlJ9cyvIaKvsdW70KoQvNAgY", "ED25519"},
		{keyRSA, "SHA256:hnGMUZly1oNzJ6WWJCK2YpF09poeTdO5ZKbPb88TF6c", "RSA"},
		{keyECDSA, "SHA256:xMDhmwfHNS7bIhvb/EZcrrrGTGpBP6h44tLAF7sqTac", "ECDSA"},
		{`from="10.0.0.1,10.0.0.2",command="echo hi there" ` + keyEd, "SHA256:00WcX3Pc1fCcYdV9NjtFlJ9cyvIaKvsdW70KoQvNAgY", "ED25519"},
	}
	for _, c := range cases {
		k, err := ParseKey(c.line)
		if err != nil {
			t.Fatalf("%.40s: %v", c.line, err)
		}
		if k.Fingerprint() != c.fp || k.ShortType() != c.typ {
			t.Errorf("%.40s: %s %s", c.line, k.Fingerprint(), k.ShortType())
		}
		if k.Line() != strings.TrimSpace(c.line) {
			t.Errorf("line changed: %q", k.Line())
		}
	}
	k, _ := ParseKey(keyRSA)
	if k.Bits != 3072 || k.Comment != "bob" {
		t.Errorf("rsa: %d %q", k.Bits, k.Comment)
	}
	for _, bad := range []string{"", "hello", "ssh-ed25519 notbase64!", "ssh-rsa " + strings.Fields(keyEd)[1], keyWeak, keyEd + "\nssh-rsa x"} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("accepted %.50q", bad)
		}
	}
}

func fixture(t *testing.T) (*Manager, *sys.FakeRunner) {
	t.Helper()
	root := t.TempDir()
	w := func(p, s string) {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	w("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nanna:x:1000:1000::/home/anna:/bin/bash\nshop:x:1001:1001::/home/shop:/usr/sbin/nologin\nnobody:x:65534:65534::/nonexistent:/usr/sbin/nologin\n")
	w("/etc/group", "sudo:x:27:anna\nwww-data:x:33:\nanna:x:1000:\nshop:x:1001:www-data\n")
	w("/etc/shadow", "anna:$y$j9T$abc:20000:0:99999:7:::\nshop:!:20000:0:99999:7::1:\n")
	w("/etc/shells", "/bin/sh\n/bin/bash\n/usr/bin/bash\n/bin/rbash\n/bin/dash\n")
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	return &Manager{R: r, F: sys.NewRealFiles(root, "")}, r
}

func TestList(t *testing.T) {
	m, r := fixture(t)
	readAnna := "runuser -u anna -- sh -c '[ -e \"$1\" ] || exit 0; exec cat -- \"$1\"' sh /home/anna/.ssh/authorized_keys"
	r.On(readAnna, sys.Result{Stdout: "# mine\n" + keyEd + "\n" + keyRSA + "\n"})
	us, err := m.List(context.Background(), true)
	if err != nil || len(us) != 2 {
		t.Fatalf("%+v %v", us, err)
	}
	a, s := us[0], us[1]
	if !a.Sudo() || a.Password != "set" || a.Locked || a.Keys != 2 || !a.CanLogin() {
		t.Errorf("anna: %+v", a)
	}
	if s.Sudo() || s.Password != "none" || !s.Locked || s.Keys != 0 || s.CanLogin() {
		t.Errorf("shop: %+v", s)
	}
	if got := strings.Join(m.Shells(), ","); got != "/bin/bash,/bin/sh,/bin/dash,/usr/sbin/nologin" {
		t.Errorf("shells: %s", got)
	}
}

func TestCreateAndGuards(t *testing.T) {
	m, r := fixture(t)
	r.On("getent passwd newbie", sys.Result{ExitCode: 2})
	r.On("getent group newbie", sys.Result{ExitCode: 2})
	err := m.Create(context.Background(), "newbie", CreateOptions{Shell: "/bin/bash", Sudo: true, Key: keyEd, Password: "secret-password"})
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	for _, want := range []string{
		"useradd --create-home --home-dir /home/newbie --shell /bin/bash --user-group --groups sudo newbie",
		"chmod 750 /home/newbie", "chpasswd", "runuser -u newbie -- sh -c",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "secret-password") {
		t.Error("password in argv")
	}
	stdin := strings.Join(r.Stdins(), "|")
	if !strings.Contains(stdin, "newbie:secret-password\n") || !strings.Contains(stdin, keyEd+"\n") {
		t.Errorf("stdin: %q", stdin)
	}
	if err := m.Create(context.Background(), "x", CreateOptions{Shell: "/bin/evil"}); err == nil {
		t.Error("accepted an unknown shell")
	}
	t.Setenv("SUDO_USER", "anna")
	anna := User{Name: "anna", UID: 1000, Home: "/home/anna", Groups: []string{"sudo"}}
	ctx := context.Background()
	for name, err := range map[string]error{
		"delete": m.Delete(ctx, anna, DeleteOptions{Home: true}),
		"lock":   m.Lock(ctx, anna),
		"sudo":   m.SetSudo(ctx, anna, false),
		"groups": m.SetGroups(ctx, anna, []string{"www-data"}),
		"shell":  m.SetShell(ctx, anna, Nologin),
	} {
		if err == nil || !strings.Contains(err.Error(), "that's you") {
			t.Errorf("%s of yourself: %v", name, err)
		}
	}
	shop := User{Name: "shop", UID: 1001, Home: "/home/shop"}
	if err := m.Delete(ctx, shop, DeleteOptions{Sites: []string{"shop.ch"}}); err == nil {
		t.Error("deleted a user with sites")
	}
	if err := m.Delete(ctx, User{Name: "root"}, DeleteOptions{}); err == nil {
		t.Error("deleted root")
	}
}

func TestKeys(t *testing.T) {
	m, r := fixture(t)
	t.Setenv("SUDO_USER", "anna")
	read := "runuser -u anna -- sh -c '[ -e \"$1\" ] || exit 0; exec cat -- \"$1\"' sh /home/anna/.ssh/authorized_keys"
	r.On(read, sys.Result{Stdout: "# mine\n" + keyEd + "\n"})
	anna := User{Name: "anna", UID: 1000, Home: "/home/anna"}
	ctx := context.Background()
	if _, err := m.AddKey(ctx, anna, keyEd); err == nil {
		t.Error("added a duplicate")
	}
	if _, err := m.AddKey(ctx, anna, keyRSA); err != nil {
		t.Fatal(err)
	}
	if got := r.Stdins()[len(r.Stdins())-1]; got != "# mine\n"+keyEd+"\n"+keyRSA+"\n" {
		t.Errorf("written: %q", got)
	}
	k, _ := ParseKey(keyEd)
	if err := m.RemoveKey(ctx, anna, k.Fingerprint()); err == nil || !strings.Contains(err.Error(), "that's you") {
		t.Errorf("removed own last key: %v", err)
	}
	t.Setenv("SUDO_USER", "")
	t.Setenv("USER", "root")
	if err := m.RemoveKey(ctx, anna, k.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := r.Stdins()[len(r.Stdins())-1]; got != "# mine\n" {
		t.Errorf("after remove: %q", got)
	}
}
