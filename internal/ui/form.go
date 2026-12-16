package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

type fieldKind int

const (
	fText fieldKind = iota
	fChoice
	fCheck
)

type field struct {
	key, label, hint string
	kind             fieldKind
	input            textinput.Model
	options          []string
	sel              int
	on               bool
	show             func() bool // nil: always shown
}

type formAction int

const (
	formNone formAction = iota
	formSubmit
	formCancel
)

var formKeys = []key.Binding{
	key.NewBinding(key.WithKeys("tab"), key.WithHelp("↑↓/tab", "move")),
	key.NewBinding(key.WithKeys(" "), key.WithHelp("space/←→", "change")),
	key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "next/submit")),
	key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
}

// form is a list of fields with a submit button at the end. Only arrows
// and tab move, so every letter can be typed into the text fields.
type form struct {
	title, intro string
	fields       []*field
	cursor       int // len(fields) is the submit button
	submit       string
	err          string
}

func newForm(title, submit string) *form { return &form{title: title, submit: submit} }

func (f *form) add(fl *field) *field {
	f.fields = append(f.fields, fl)
	if len(f.fields) == 1 {
		f.focus()
	}
	return fl
}

func (f *form) text(key, label, value, hint string) *field {
	ti := textinput.New()
	ti.Prompt = ""
	ti.CharLimit = 512
	ti.SetValue(value)
	return f.add(&field{key: key, label: label, hint: hint, kind: fText, input: ti})
}

func (f *form) choice(key, label string, options []string, sel int, hint string) *field {
	return f.add(&field{key: key, label: label, hint: hint, kind: fChoice, options: options, sel: sel})
}

func (f *form) check(key, label string, on bool, hint string) *field {
	return f.add(&field{key: key, label: label, hint: hint, kind: fCheck, on: on})
}

func (f *form) get(key string) *field {
	for _, fl := range f.fields {
		if fl.key == key {
			return fl
		}
	}
	panic("form: no field " + key)
}

// val is the trimmed text or the chosen option.
func (f *form) val(key string) string {
	fl := f.get(key)
	if fl.kind == fChoice {
		return fl.options[fl.sel]
	}
	return strings.TrimSpace(fl.input.Value())
}

func (f *form) on(key string) bool { return f.get(key).on }

// has tells whether the form has a field (some are only added sometimes).
func (f *form) has(key string) bool {
	for _, fl := range f.fields {
		if fl.key == key {
			return true
		}
	}
	return false
}

func (f *form) visible(i int) bool {
	return i >= len(f.fields) || f.fields[i].show == nil || f.fields[i].show()
}

func (f *form) focus() {
	for i, fl := range f.fields {
		if i == f.cursor && fl.kind == fText {
			fl.input.Focus()
		} else {
			fl.input.Blur()
		}
	}
}

func (f *form) move(d int) {
	n := len(f.fields) + 1
	for range n {
		f.cursor = (f.cursor + d + n) % n
		if f.visible(f.cursor) {
			break
		}
	}
	f.focus()
}

func (f *form) Update(msg tea.KeyMsg) (formAction, tea.Cmd) {
	k := msg.String()
	switch k {
	case "esc":
		return formCancel, nil
	case "up", "shift+tab":
		f.move(-1)
		return formNone, nil
	case "down", "tab":
		f.move(1)
		return formNone, nil
	}
	if f.cursor == len(f.fields) {
		if k == "enter" || k == " " {
			return formSubmit, nil
		}
		return formNone, nil
	}
	fl := f.fields[f.cursor]
	switch fl.kind {
	case fText:
		if k == "enter" {
			f.move(1)
			return formNone, nil
		}
		var cmd tea.Cmd
		fl.input, cmd = fl.input.Update(msg)
		return formNone, cmd
	case fChoice:
		switch k {
		case "left":
			fl.sel = (fl.sel - 1 + len(fl.options)) % len(fl.options)
		case "right", " ":
			fl.sel = (fl.sel + 1) % len(fl.options)
		case "enter":
			f.move(1)
		}
	case fCheck:
		switch k {
		case " ", "x":
			fl.on = !fl.on
		case "enter":
			f.move(1)
		}
	}
	return formNone, nil
}

const formLabelW = 18

func (f *form) View(width int) string {
	var b strings.Builder
	b.WriteString(styleSection.Render(f.title) + "\n")
	if f.intro != "" {
		b.WriteString(wrap(f.intro, width) + "\n")
	}
	b.WriteString("\n")
	inputW := max(10, min(40, width-formLabelW-4))
	for i, fl := range f.fields {
		if !f.visible(i) {
			continue
		}
		marker, label := "  ", fmt.Sprintf("%-*s", formLabelW, fl.label)
		if i == f.cursor {
			marker, label = styleHeader.Render("› "), styleBold.Render(label)
		}
		var v string
		switch fl.kind {
		case fText:
			fl.input.Width = inputW
			v = fl.input.View()
		case fChoice:
			v = "‹ " + fl.options[fl.sel] + " ›"
			if i == f.cursor {
				v = styleHeader.Render(v)
			}
		case fCheck:
			v = "[ ]"
			if fl.on {
				v = "[x]"
			}
		}
		b.WriteString(marker + label + " " + v + "\n")
		if fl.hint != "" && i == f.cursor {
			b.WriteString(strings.Repeat(" ", formLabelW+3) + styleDim.Render(fl.hint) + "\n")
		}
	}
	btn := "[ " + f.submit + " ]"
	if f.cursor == len(f.fields) {
		b.WriteString("\n" + styleHeader.Render("› ") + styleMenuActive.Render(btn) + "\n")
	} else {
		b.WriteString("\n  " + btn + "\n")
	}
	if f.err != "" {
		b.WriteString("\n" + styleErr.Render(wrap(f.err, width)) + "\n")
	}
	return b.String()
}
