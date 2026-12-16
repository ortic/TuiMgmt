package logs

import (
	"context"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/sys"
)

func TestParseRange(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	now := time.Date(2026, 12, 16, 12, 30, 0, 0, loc)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, loc) }
	cases := []struct {
		in       string
		from, to time.Time
	}{
		{"", time.Time{}, time.Time{}},
		{"1h", at(16, 11, 30), time.Time{}},
		{"30m", at(16, 12, 0), time.Time{}},
		{"2d", at(14, 12, 30), time.Time{}},
		{"today", at(16, 0, 0), time.Time{}},
		{"yesterday", at(15, 0, 0), at(16, 0, 0)},
		{"10:00..11:30", at(16, 10, 0), at(16, 11, 30)},
		{"2026-12-15 08:00", at(15, 8, 0), time.Time{}},
		{"2026-12-14..2026-12-15", at(14, 0, 0), at(16, 0, 0)},
		{"..09:00", time.Time{}, at(16, 9, 0)},
	}
	for _, c := range cases {
		r, err := ParseRange(c.in, now)
		if err != nil || !r.From.Equal(c.from) || !r.To.Equal(c.to) {
			t.Errorf("%q: %v..%v %v", c.in, r.From, r.To, err)
		}
	}
	for _, bad := range []string{"soon", "11:00..10:00", "25:00", "1y"} {
		if _, err := ParseRange(bad, now); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	r, _ := ParseRange("10:00..11:30", now)
	if a := strings.Join(r.JournalArgs(), " "); !strings.Contains(a, "--since=") || !strings.Contains(a, "--until=") {
		t.Errorf("journal args: %s", a)
	}
}

func TestLineTime(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	want := time.Date(2026, 12, 16, 10, 9, 37, 0, time.UTC)
	for _, l := range []string{
		`1.2.3.4 - - [16/Dec/2026:10:09:37 +0000] "GET / HTTP/1.1" 200 5 "-" "x"`,
		`2026/12/16 10:09:37 [error] 12#12: *1 open() failed`,
		`2026-12-16T10:09:37Z  bootstrap: started`,
		`2026-12-16T10:09:37+00:00 host sshd[1]: Accepted publickey`,
		`2026-12-16T11:09:37+0100 host kernel: x`,
		`2026-12-16 10:09:37,123 fail2ban.actions [1]: NOTICE [sshd] Ban 1.2.3.4`,
		`2026-12-16 10:09:37 0 [Note] mariadbd: ready`,
		`Dec 16 10:09:37 host CRON[1]: x`,
	} {
		got, ok := LineTime(l, now)
		if !ok || !got.Equal(want) {
			t.Errorf("%.40s: %v %v", l, got, ok)
		}
	}
	if _, ok := LineTime("panic: something", now); ok {
		t.Error("time in a line without one")
	}
	// December lines read on January 2nd belong to the year before
	jan := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	if got, _ := LineTime("Dec 31 23:00:00 host x", jan); got.Year() != 2026 {
		t.Errorf("year: %v", got)
	}
}

func TestJournalSinceDropsSince(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	l := &Logs{R: r}
	_, _, _ = l.JournalSince(context.Background(), []string{"-u", "x", "--since=2026-12-16 10:00:00", "--until=2026-12-16 11:00:00"}, "c1")
	c := strings.Join(r.Calls(), "\n")
	if strings.Contains(c, "--since") || !strings.Contains(c, "--until") || !strings.Contains(c, "--after-cursor=c1") {
		t.Errorf("calls: %s", c)
	}
}
