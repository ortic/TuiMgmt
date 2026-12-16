package ui

import (
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
)

// placeholder stands for a screen that a later milestone builds.
type placeholder struct {
	title, milestone, desc string
}

func newPlaceholder(title, milestone, desc string) Screen {
	return placeholder{title: title, milestone: milestone, desc: desc}
}

func (p placeholder) Title() string                    { return p.title }
func (p placeholder) Init() tea.Cmd                    { return nil }
func (p placeholder) Update(tea.Msg) (Screen, tea.Cmd) { return p, nil }
func (p placeholder) Keys() []key.Binding              { return nil }

func (p placeholder) View(width, height int) string {
	return styleSection.Render(p.title) + "\n\n" + wrap(p.desc, width) + "\n\n" +
		styleDim.Render(wrap("Comes with milestone "+p.milestone+" (see PLAN.md).", width))
}
