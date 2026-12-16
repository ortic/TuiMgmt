package sites

import (
	"strings"
	"testing"
)

func TestParseAllow(t *testing.T) {
	got, err := ParseAllow("203.0.113.7, 10.1.2.3/8 2001:db8::1  2001:db8:1::/48,203.0.113.7")
	if err != nil || strings.Join(got, " ") != "203.0.113.7 10.0.0.0/8 2001:db8::1 2001:db8:1::/48" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := ParseAllow(" none "); err != nil || got != nil {
		t.Fatalf("none: %v %v", got, err)
	}
	for _, bad := range []string{"1.2.3", "1.2.3.4/33", "all", "1.2.3.4;deny", "fe80::1%eth0", "example.com"} {
		if _, err := ParseAllow(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	s := Site{Domain: "a.ch", User: "a", Type: Static, Auth: true, Allow: []string{"203.0.113.7", "10.0.0.0/8"}}
	b, err := RenderVhost(s, VhostEnv{})
	if err != nil {
		t.Fatal(err)
	}
	c := string(b)
	for _, want := range []string{"    allow 203.0.113.7;\n    allow 10.0.0.0/8;\n    deny all;\n    satisfy any;", "auth_basic off;\n        allow all;"} {
		if !strings.Contains(c, want) {
			t.Errorf("vhost lacks %q:\n%s", want, c)
		}
	}
	if got, ok := parseVhost(c); !ok || len(got.Allow) != 2 {
		t.Errorf("parse back %+v", got)
	}
	s.Allow = []string{"1.2.3.4; deny all"}
	if _, err := RenderVhost(s, VhostEnv{}); err == nil {
		t.Error("an injected directive must be refused")
	}
}
