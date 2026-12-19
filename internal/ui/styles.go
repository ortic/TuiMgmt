package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Colors are ANSI 0–15 so they look right in any SSH terminal.
var (
	colAccent = lipgloss.Color("12") // bright blue
	colOK     = lipgloss.Color("10")
	colWarn   = lipgloss.Color("11")
	colErr    = lipgloss.Color("9")
	colDim    = lipgloss.Color("8")

	styleHeader      = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	styleDim         = lipgloss.NewStyle().Foreground(colDim)
	styleOK          = lipgloss.NewStyle().Foreground(colOK)
	styleWarn        = lipgloss.NewStyle().Foreground(colWarn)
	styleErr         = lipgloss.NewStyle().Foreground(colErr)
	styleBold        = lipgloss.NewStyle().Bold(true)
	styleSection     = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	// No Bold on black text: many terminals (Windows Terminal by default)
	// show bold color 0 as bright black, i.e. gray, which is unreadable on
	// a colored background. Selections use white on normal blue instead.
	styleBadge       = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(colWarn).Padding(0, 1)
	styleMenuItem    = lipgloss.NewStyle().Padding(0, 1)
	styleMenuActive  = lipgloss.NewStyle().Padding(0, 1).Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("4"))
	styleMenuCurrent = lipgloss.NewStyle().Padding(0, 1).Bold(true).Foreground(colAccent)
)

func panelStyle(focused bool) lipgloss.Style {
	c := colDim
	if focused {
		c = colAccent
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(c)
}

// humanBytes formats a size with binary units: 1.5 GiB.
func humanBytes(b uint64) string {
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

// humanDuration formats an uptime: 3d 4h 12m.
func humanDuration(d time.Duration) string {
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

// bar draws a usage bar, colored by how full it is.
func bar(used, total uint64, width int) string {
	if width < 1 {
		return ""
	}
	frac := 0.0
	if total > 0 {
		frac = float64(used) / float64(total)
	}
	n := min(width, max(0, int(frac*float64(width)+0.5)))
	st := styleOK
	switch {
	case frac >= 0.9:
		st = styleErr
	case frac >= 0.75:
		st = styleWarn
	}
	return st.Render(strings.Repeat("█", n)) + styleDim.Render(strings.Repeat("░", width-n))
}

// fit cuts or pads s to exactly w x h cells so panels never overflow.
// Long lines are cut, not wrapped, so screens control their own layout.
func fit(s string, w, h int) string {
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

// wrap breaks text into lines of at most w cells.
func wrap(s string, w int) string {
	return lipgloss.NewStyle().Width(w).Render(s)
}
