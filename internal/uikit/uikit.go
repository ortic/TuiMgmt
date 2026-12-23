// Package uikit has the colors and text helpers shared by tuimgmt (on the
// server) and tuimgmt-fleet (on your computer). It must stay portable: no
// Linux-only code and no imports of the packages that manage the server.
package uikit

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Colors are ANSI 0–15 so they look right in any SSH terminal.
var (
	ColAccent = lipgloss.Color("12") // bright blue
	ColOK     = lipgloss.Color("10")
	ColWarn   = lipgloss.Color("11")
	ColErr    = lipgloss.Color("9")
	ColDim    = lipgloss.Color("8")

	Header  = lipgloss.NewStyle().Bold(true).Foreground(ColAccent)
	Dim     = lipgloss.NewStyle().Foreground(ColDim)
	OK      = lipgloss.NewStyle().Foreground(ColOK)
	Warn    = lipgloss.NewStyle().Foreground(ColWarn)
	Err     = lipgloss.NewStyle().Foreground(ColErr)
	Bold    = lipgloss.NewStyle().Bold(true)
	Section = lipgloss.NewStyle().Bold(true).Foreground(ColAccent)
	// No Bold on black text: many terminals (Windows Terminal by default)
	// show bold color 0 as bright black, i.e. gray, which is unreadable on
	// a colored background. Selections use white on normal blue instead.
	Badge       = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(ColWarn).Padding(0, 1)
	MenuItem    = lipgloss.NewStyle().Padding(0, 1)
	MenuActive  = lipgloss.NewStyle().Padding(0, 1).Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("4"))
	MenuCurrent = lipgloss.NewStyle().Padding(0, 1).Bold(true).Foreground(ColAccent)
)

func PanelStyle(focused bool) lipgloss.Style {
	c := ColDim
	if focused {
		c = ColAccent
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c)
}

// HumanBytes formats a size with binary units: 1.5 GiB.
func HumanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// HumanDuration formats an uptime: 3d 4h 12m.
func HumanDuration(d time.Duration) string {
	d = d.Truncate(time.Minute)
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	m := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, h, m)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// Bar draws a usage Bar, colored by how full it is.
func Bar(used, total uint64, width int) string {
	if width < 1 {
		return ""
	}
	frac := 0.0
	if total > 0 {
		frac = float64(used) / float64(total)
	}
	n := min(width, max(0, int(frac*float64(width)+0.5)))
	st := OK
	switch {
	case frac >= 0.9:
		st = Err
	case frac >= 0.75:
		st = Warn
	}
	return st.Render(strings.Repeat("█", n)) + Dim.Render(strings.Repeat("░", width-n))
}

// Fit cuts or pads s to exactly w x h cells so panels never overflow.
// Long lines are cut, not wrapped, so screens control their own layout.
func Fit(s string, w, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	for i, l := range lines {
		l = ansi.Truncate(l, w, "…")
		lines[i] = l + strings.Repeat(" ", max(0, w-ansi.StringWidth(l)))
	}
	return strings.Join(lines, "\n")
}

// Wrap breaks text into lines of at most w cells.
func Wrap(s string, w int) string {
	return lipgloss.NewStyle().Width(w).Render(s)
}

// Clean makes a log line safe to print: no escape sequences or other
// control characters (a log can contain anything a client sent), tabs
// become spaces.
func Clean(s string) string {
	s = strings.TrimSuffix(s, "\r")
	ok := true
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == unicode.ReplacementChar {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			b.WriteRune('·')
		case r == unicode.ReplacementChar:
			b.WriteRune('?')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
