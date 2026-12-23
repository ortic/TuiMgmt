// Package status is the answer of `tuimgmt status --json`: what
// tuimgmt-fleet and scripts read about a server. Both programs share these
// types, so the package has no code that only works on a server.
package status

import "time"

// Schema is the version of the format. New fields don't change it; it goes
// up only when a field changes its meaning or goes away.
const Schema = 1

// Status is one server at a glance.
type Status struct {
	Schema  int       `json:"schema"` // first, so that a line of the output can be recognised
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	Host    string    `json:"host"`
	OS      string    `json:"os"`
	Setup   bool      `json:"setup"` // the setup has run

	UptimeSeconds  int64      `json:"uptime_seconds"`
	CPUs           int        `json:"cpus"`
	Load           [3]float64 `json:"load"`
	MemTotal       uint64     `json:"mem_total"` // bytes
	MemAvailable   uint64     `json:"mem_available"`
	DiskTotal      uint64     `json:"disk_total"` // of /
	DiskAvail      uint64     `json:"disk_avail"`
	RebootRequired bool       `json:"reboot_required"`
	Updates        *int       `json:"updates"` // packages that can be upgraded; null: unknown

	Services []Service `json:"services"`
	Sites    []Site    `json:"sites"`
	Apps     []App     `json:"apps"`
	Certs    []Cert    `json:"certs"`
	Problems []Problem `json:"problems"` // what the alerts would report
}

// Service is a systemd unit tuimgmt cares about; only installed ones.
type Service struct {
	Name  string `json:"name"`
	State string `json:"state"` // active, failed, …
}

// Site is a website.
type Site struct {
	Domain  string   `json:"domain"`
	Aliases []string `json:"aliases,omitempty"`
	Type    string   `json:"type,omitempty"` // "" for one tuimgmt didn't make
	HTTPS   bool     `json:"https"`
	Enabled bool     `json:"enabled"`
}

// App is a Supervisor program; with several processes the worst state.
type App struct {
	Name  string `json:"name"`
	State string `json:"state"` // RUNNING, FATAL, …; "" unknown
}

// Cert is a certificate.
type Cert struct {
	Name     string `json:"name"`
	DaysLeft int    `json:"days_left"`
}

// Problem is something that needs attention. Key stays while it lasts.
type Problem struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// Running counts the apps that run.
func (s *Status) Running() int {
	n := 0
	for _, a := range s.Apps {
		if a.State == "RUNNING" {
			n++
		}
	}
	return n
}

// NextExpiry is the days left of the certificate that expires first.
func (s *Status) NextExpiry() (days int, ok bool) {
	for _, c := range s.Certs {
		if !ok || c.DaysLeft < days {
			days, ok = c.DaysLeft, true
		}
	}
	return days, ok
}

// Percent is how much of total is used, 0 to 100.
func Percent(total, avail uint64) int {
	if total == 0 || avail > total {
		return 0
	}
	return int((total - avail) * 100 / total)
}
