package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"tuimgmt/internal/alerts"
	"tuimgmt/internal/certs"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/supervisor"
	"tuimgmt/internal/sys"
)

func TestBuildStatus(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	in := alerts.Inputs{
		Now: now, DiskTotal: 100, DiskAvail: 5,
		Services: []sys.ServiceState{{Label: "nginx", Installed: true, Active: "active"}, {Label: "Redis"}},
		Apps: map[string][]supervisor.Status{
			"shop":   {{Name: "shop", State: "RUNNING"}},
			"worker": {{Name: "worker:0", State: "RUNNING"}, {Name: "worker:1", State: "FATAL"}, {Name: "worker:2", State: "RUNNING"}},
		},
		Certs: []certs.Cert{{Name: "a.ch", Expiry: now.Add(60 * 24 * time.Hour)}, {Name: "b.ch", Expiry: now.Add(5 * 24 * time.Hour)}},
	}
	s := buildStatus(sys.HostInfo{Hostname: "web1", DiskTotal: 100, DiskAvail: 5}, in,
		[]sites.Site{{Domain: "a.ch", Type: "proxy", Enabled: true}}, []supervisor.Program{{Name: "shop"}, {Name: "worker"}, {Name: "gone"}})
	if len(s.Services) != 1 || s.Running() != 1 || s.Apps[1].State != "FATAL" || s.Apps[2].State != "" {
		t.Errorf("services %v apps %v", s.Services, s.Apps)
	}
	if n, ok := s.NextExpiry(); !ok || n != 5 {
		t.Errorf("next expiry %d %v", n, ok)
	}
	if len(s.Problems) != 3 {
		t.Errorf("problems %v", s.Problems)
	}
	var b bytes.Buffer
	printStatus(&b, s)
	if !strings.Contains(b.String(), "95% of") || !strings.Contains(b.String(), "⚠ disk / is 95% full") {
		t.Errorf("text:\n%s", b.String())
	}
	j, _ := json.Marshal(buildStatus(sys.HostInfo{}, alerts.Inputs{Now: now}, nil, nil))
	if !strings.HasPrefix(string(j), `{"schema":1,`) || strings.Count(string(j), "null") != 1 { // updates
		t.Errorf("json %s", j)
	}
}
