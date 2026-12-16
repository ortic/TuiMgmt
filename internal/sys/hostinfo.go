package sys

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// HostInfo is the overview the dashboard shows.
type HostInfo struct {
	Hostname       string
	Kernel         string
	CPUs           int
	Uptime         time.Duration
	Load           [3]float64
	MemTotal       uint64 // bytes
	MemAvailable   uint64
	SwapTotal      uint64
	SwapFree       uint64
	DiskTotal      uint64 // of /
	DiskAvail      uint64
	RebootRequired bool
}

// ReadHostInfo reads /proc and friends. Missing parts stay zero.
func ReadHostInfo() (HostInfo, error) {
	var h HostInfo
	var errs []string
	h.Hostname, _ = os.Hostname()
	h.CPUs = runtime.NumCPU()
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		h.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		h.Uptime, _ = ParseUptime(string(b))
	} else {
		errs = append(errs, err.Error())
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		h.Load, _ = ParseLoadAvg(string(b))
	} else {
		errs = append(errs, err.Error())
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		m := ParseMeminfo(string(b))
		h.MemTotal, h.MemAvailable = m["MemTotal"], m["MemAvailable"]
		h.SwapTotal, h.SwapFree = m["SwapTotal"], m["SwapFree"]
	} else {
		errs = append(errs, err.Error())
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		h.DiskTotal = st.Blocks * uint64(st.Bsize)
		h.DiskAvail = st.Bavail * uint64(st.Bsize)
	} else {
		errs = append(errs, err.Error())
	}
	_, err := os.Stat("/var/run/reboot-required")
	h.RebootRequired = err == nil
	if len(errs) > 0 {
		return h, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return h, nil
}

// ParseUptime parses /proc/uptime ("12345.67 54321.00").
func ParseUptime(s string) (time.Duration, error) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0, fmt.Errorf("empty uptime")
	}
	secs, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, err
	}
	return time.Duration(secs * float64(time.Second)), nil
}

// ParseLoadAvg parses /proc/loadavg.
func ParseLoadAvg(s string) ([3]float64, error) {
	var l [3]float64
	f := strings.Fields(s)
	if len(f) < 3 {
		return l, fmt.Errorf("bad loadavg %q", s)
	}
	for i := range 3 {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return l, err
		}
		l[i] = v
	}
	return l, nil
}

// ParseMeminfo parses /proc/meminfo into bytes per key.
func ParseMeminfo(s string) map[string]uint64 {
	m := map[string]uint64{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		k, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		v, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			continue
		}
		if len(f) > 1 && f[1] == "kB" {
			v *= 1024
		}
		m[k] = v
	}
	return m
}

// PendingUpgrades counts the packages apt would upgrade (simulated, no lock).
func PendingUpgrades(ctx context.Context, r Runner) (int, error) {
	res, err := r.Query(ctx, "apt-get", "-s", "-o", "Debug::NoLocking=1", "upgrade")
	if err != nil {
		return 0, err
	}
	n := 0
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		if strings.HasPrefix(line, "Inst ") {
			n++
		}
	}
	return n, nil
}
