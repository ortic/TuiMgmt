package firewall

import (
	"context"
	"net"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

const numbered = `Status: active

     To                         Action      From
     --                         ------      ----
[ 1] 22/tcp                     ALLOW IN    Anywhere                   # SSH
[ 2] 80/tcp                     ALLOW IN    Anywhere                   # HTTP
[ 3] 8000:8100/tcp              ALLOW IN    10.0.0.0/8
[ 4] 22/tcp (v6)                ALLOW IN    Anywhere (v6)              # SSH
[ 5] 3306                       DENY IN     192.0.2.9
`

func TestParse(t *testing.T) {
	st := ParseNumbered(numbered)
	if !st.Active || len(st.Rules) != 5 {
		t.Fatalf("%+v", st)
	}
	r := st.Rules[0]
	if r.Num != 1 || r.To != "22/tcp" || r.Action != "ALLOW" || r.Dir != "IN" || r.From != "Anywhere" || r.Comment != "SSH" || r.V6 {
		t.Fatalf("%+v", r)
	}
	if r := st.Rules[3]; !r.V6 || r.To != "22/tcp" || r.From != "Anywhere" {
		t.Fatalf("%+v", r)
	}
	if r := st.Rules[4]; r.Action != "DENY" || r.From != "192.0.2.9" || r.To != "3306" {
		t.Fatalf("%+v", r)
	}
	if d := ParseDefaults("Status: active\nDefault: deny (incoming), allow (outgoing), deny (routed)\n"); d != "deny (incoming), allow (outgoing), deny (routed)" {
		t.Fatal(d)
	}
	if !PortCovers("8000:8100/tcp", 8050) || PortCovers("53/udp", 53) || !PortCovers("OpenSSH", 22) || !PortCovers("80,443/tcp", 443) {
		t.Fatal("port cover")
	}
}

func TestCheckSSH(t *testing.T) {
	st := ParseNumbered(numbered)
	if err := CheckSSH(st.Rules, []int{22}, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckSSH(st.Rules[1:], []int{22}, nil); err == nil {
		t.Fatal("without the v4 rule SSH over IPv4 is gone")
	}
	if err := CheckSSH(st.Rules[1:], []int{22}, net.ParseIP("2001:db8::1")); err != nil {
		t.Fatal("v6 client still has the v6 rule")
	}
	if err := CheckSSH(st.Rules, []int{2222}, nil); err == nil || !strings.Contains(err.Error(), "lock yourself out") {
		t.Fatal("port 2222 has no rule")
	}
}

func TestSpecAndManager(t *testing.T) {
	s := Spec{Action: "allow", Port: "8000:8100", Proto: "tcp", From: "10.0.0.0/8", Comment: "apps"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.Args(), " "); got != "allow from 10.0.0.0/8 to any port 8000:8100 proto tcp comment apps" {
		t.Fatal(got)
	}
	for _, bad := range []Spec{{Action: "allow", Port: "8000:8100"}, {Action: "drop", Port: "1"}, {Action: "allow", Port: "70000"},
		{Action: "allow", Port: "1", From: "x"}, {Action: "allow", Port: "1", Comment: "a'b"}} {
		if bad.Validate() == nil {
			t.Errorf("should fail: %+v", bad)
		}
	}

	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	f.On("ufw status numbered", sys.Result{Stdout: numbered})
	m := &Manager{R: f, SSHPorts: []int{22}, Client: net.ParseIP("203.0.113.7")}
	ctx := context.Background()
	if err := m.Add(ctx, Spec{Action: "deny", Port: "22", Proto: "tcp"}); err == nil {
		t.Fatal("deny SSH from anywhere must be refused")
	}
	if err := m.Add(ctx, Spec{Action: "deny", Port: "20:30", Proto: "tcp", From: "203.0.113.0/24"}); err == nil {
		t.Fatal("deny SSH from own net must be refused")
	}
	if err := m.Add(ctx, Spec{Action: "deny", Port: "22", Proto: "tcp", From: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Status(ctx)
	if err := m.Delete(ctx, st.Rules[0]); err == nil || !strings.Contains(err.Error(), "lock yourself out") {
		t.Fatalf("deleting the SSH rule: %v", err)
	}
	if err := m.Delete(ctx, st.Rules[2]); err != nil {
		t.Fatal(err)
	}
	changed := st.Rules[2]
	changed.Raw = "something else"
	if err := m.Delete(ctx, changed); err == nil {
		t.Fatal("a changed rule must not be deleted")
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "ufw --force delete 3") || strings.Contains(calls, "ufw --force delete 1") {
		t.Fatal(calls)
	}
	if err := m.Enable(ctx); err != nil || !strings.Contains(strings.Join(f.Calls(), "\n"), "ufw allow 22/tcp comment SSH\nufw --force enable") {
		t.Fatalf("enable: %v %v", err, f.Calls())
	}
}

func TestExposure(t *testing.T) {
	st := ParseNumbered(numbered)
	ls := []sys.Listener{{Addr: "0.0.0.0", Port: 22, Process: "sshd"}, {Addr: "[::]", Port: 22}, {Addr: "127.0.0.1", Port: 3306, Process: "mariadbd"},
		{Addr: "0.0.0.0", Port: 8050}, {Addr: "*", Port: 9000, Process: "x"}}
	ex := Exposure(ls, st)
	got := map[int]string{}
	for _, e := range ex {
		got[e.Port] = e.State
	}
	if got[22] != "open" || got[3306] != "local" || got[8050] != "restricted" || got[9000] != "blocked" || ex[0].Process != "sshd" {
		t.Fatalf("%+v", ex)
	}
	st.Active = false
	if Exposure(ls, st)[3].State != "open" {
		t.Fatal("no firewall: open")
	}
}
