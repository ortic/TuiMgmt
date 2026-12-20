package validate

import (
	"strings"
	"testing"
)

// check runs f over inputs that must pass and inputs that must be refused.
func check(t *testing.T, name string, f func(string) error, good, bad []string) {
	t.Helper()
	for _, s := range good {
		if err := f(s); err != nil {
			t.Errorf("%s(%q) refused: %v", name, s, err)
		}
	}
	for _, s := range bad {
		if err := f(s); err == nil {
			t.Errorf("%s(%q) accepted", name, s)
		}
	}
}

// hostile are inputs no name check may let through: they would break out of
// an nginx conf, a shell command line, an SQL statement or a path.
var hostile = []string{
	"", " ", "a b", "a;b", "a\nb", "a\rb", "a\x00b", "a{b", "a}b", "a$b", "a`b", "a'b", `a"b`, `a\b`,
	"a|b", "a&b", "a>b", "a<b", "a*b", "a?b", "a#b", "a%b", "a(b)", "../etc", "a/../b", "a/b", "$(id)", "ä",
}

func TestDomain(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	check(t, "Domain", Domain,
		[]string{"example.com", "a.ch", "my-shop.co.uk", "xn--bcher-kva.ch", "1.example.com", "a.b.c.d.example.org", label63 + ".com"},
		append([]string{
			"example", "localhost", "Example.com", "example.com.", ".example.com", "example..com", "-a.com", "a-.com",
			"a.-com", "a.com-", "a.1", "a.1com", "*.example.com", "a_b.com", "example.com/x", "example.com:80",
			"example.com;", "example.com server_name evil.com", "exa mple.com", "1.2.3.4", "[::1]", "a.com\n", "\na.com",
			label63 + "a.com", strings.Repeat("a.", 127) + "com", // 257 characters
		}, hostile...))
	// 253 is the limit
	long := strings.Repeat(strings.Repeat("a", 61)+".", 4) + "abcde" // 4*62+5 = 253
	if len(long) != 253 || Domain(long) != nil {
		t.Errorf("a domain of %d characters refused: %v", len(long), Domain(long))
	}
	if Domain(long+"f") == nil {
		t.Error("a domain of 254 characters accepted")
	}
}

func TestUser(t *testing.T) {
	check(t, "User", User,
		[]string{"shop", "my-shop", "my_shop", "_x", "a", "a1", strings.Repeat("a", 32)},
		append([]string{
			"1shop", "-shop", "Shop", "sh.op", "shop$", strings.Repeat("a", 33), "shop\n",
			// system names: a site must never get their home or files
			"root", "www-data", "mysql", "nginx", "adm", "sudo", "admin", "nobody", "_apt", "sshd", "backup", "supervisor",
		}, hostile...))
}

func TestPort(t *testing.T) {
	for _, p := range []int{1024, 3000, 8080, 65535} {
		if err := Port(p); err != nil {
			t.Errorf("Port(%d): %v", p, err)
		}
	}
	for _, p := range []int{-1, 0, 22, 80, 443, 1023, 65536, 1 << 20} {
		if Port(p) == nil {
			t.Errorf("Port(%d) accepted", p)
		}
	}
}

func TestProgram(t *testing.T) {
	check(t, "Program", Program,
		[]string{"shop-ch", "Shop_1", "a", "0", strings.Repeat("a", 64)},
		append([]string{"shop.ch", "shop:1", "a,b", "[program:x]", strings.Repeat("a", 65), "a\n"}, hostile...))
}

func TestURLPath(t *testing.T) {
	check(t, "URLPath", URLPath,
		[]string{"/", "/static/", "/health", "/a/b-c/d_e.f~", "/.well-known/x"},
		[]string{
			"", "static", "static/", "/a b", "/a;b", "/a{", "/a}", "/a$b", "/a\nb", "/a\"b", "/a'b", "/a\\b", "/a?b=1", "/a#b",
			"/a%2e", "/..", "/../etc/passwd", "/a/../b", "/a/..", "/a..b", "/ä", "/a*", "/a|b", "/a\x00",
		})
}

func TestEnvKey(t *testing.T) {
	check(t, "EnvKey", EnvKey,
		[]string{"A", "DATABASE_URL", "_x", "a1", "Path"},
		append([]string{"1A", "A-B", "A.B", "A=B", "A B", "A\n", "A=1\nB"}, hostile...))
}

func TestOneLine(t *testing.T) {
	check(t, "OneLine", OneLine,
		[]string{"", "a", "a b; c {} $x 'y' \"z\" # ä", "tab\there"},
		[]string{"a\nb", "a\r", "\n", "a\x00b", "a\r\nb"})
}

func TestUserFromDomain(t *testing.T) {
	for d, want := range map[string]string{
		"example.com":                   "example",
		"www.example.com":               "example",
		"my-shop.co.uk":                 "my-shop",
		"1a.ch":                         "site1a",
		"-x.ch":                         "site-x",
		"":                              "site",
		"www.":                          "site",
		"Shop.ch":                       "hop", // only what a user name may have
		"a_b.ch":                        "a_b",
		"xn--bcher-kva.ch":              "xn--bcher-kva",
		"mail.example.com":              "mail-site",
		"root.ch":                       "root-site",
		"www.admin.ch":                  "admin-site",
		"adm.ch":                        "adm-site",
		strings.Repeat("a", 40) + ".ch": strings.Repeat("a", 32),
		"a;rm -rf.ch":                   "arm-rf",
		"$(id).ch":                      "id",
	} {
		got := UserFromDomain(d)
		if got != want {
			t.Errorf("UserFromDomain(%q) = %q, want %q", d, got, want)
		}
		// whatever comes in, the suggestion is a name User accepts
		if err := User(got); err != nil {
			t.Errorf("UserFromDomain(%q) = %q, which User refuses: %v", d, got, err)
		}
	}
	// also for names that fill the 32 characters and are then reserved, or odd input
	for _, d := range []string{strings.Repeat("-", 40), "www.www.ch", "_apt.ch", "systemd-network.x", "..", "ä.ch", "9" + strings.Repeat("z", 40)} {
		if err := User(UserFromDomain(d)); err != nil {
			t.Errorf("UserFromDomain(%q) = %q, which User refuses: %v", d, UserFromDomain(d), err)
		}
	}
}
