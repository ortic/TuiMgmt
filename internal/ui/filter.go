package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

var (
	kListFilter = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	kFilterIn   = key.NewBinding(key.WithKeys("enter", "esc"), key.WithHelp("enter/esc", "keep/clear filter"))
)

// listFilter narrows a list to the entries that contain a text (any case).
// `/` starts typing (the list follows each key), enter keeps the filter,
// esc clears it — while typing or afterwards.
type listFilter struct {
	text   string
	typing bool
	input  textinput.Model
}

// key handles the filter's keys: handled says the key was the filter's,
// changed that the list must be filtered again.
func (f *listFilter) key(msg tea.KeyMsg) (handled, changed bool, cmd tea.Cmd) {
	k := msg.String()
	if f.typing {
		switch k {
		case "esc":
			f.typing, f.text = false, ""
			return true, true, nil
		case "enter":
			f.typing = false
			return true, false, nil
		}
		f.input, cmd = f.input.Update(msg)
		f.text = strings.ToLower(strings.TrimSpace(f.input.Value()))
		return true, true, cmd
	}
	switch {
	case k == "/":
		f.input = textinput.New()
		f.input.Prompt = "filter: "
		f.input.CharLimit = 100
		f.input.SetValue(f.text)
		f.input.CursorEnd()
		f.input.Focus()
		f.typing = true
		return true, false, nil
	case k == "esc" && f.text != "":
		f.text = ""
		return true, true, nil
	}
	return false, false, nil
}

// match: no filter, or one of the fields contains it.
func (f *listFilter) match(fields ...string) bool {
	if f.text == "" {
		return true
	}
	for _, x := range fields {
		if strings.Contains(strings.ToLower(x), f.text) {
			return true
		}
	}
	return false
}

// active: typing, or a filter is set (esc belongs to the filter then).
func (f *listFilter) active() bool { return f.typing || f.text != "" }

// line is the filter's status line ("" without a filter).
func (f *listFilter) line(width, shown, total int) string {
	switch {
	case f.typing:
		f.input.Width = max(10, width-len(f.input.Prompt)-1)
		return f.input.View()
	case f.text != "":
		return fit(styleWarn.Render(fmt.Sprintf("filter “%s”: %d of %d", f.text, shown, total))+styleDim.Render(" · / change · esc clear"), width, 1)
	}
	return ""
}

// keep returns the entries ok accepts.
func keep[T any](xs []T, ok func(T) bool) []T {
	out := make([]T, 0, len(xs))
	for _, x := range xs {
		if ok(x) {
			out = append(out, x)
		}
	}
	return out
}
