package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	lg "tuimgmt/internal/logs"
	"tuimgmt/internal/mariadb"
)

var (
	kSQLRun    = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "run"))
	kSQLHist   = key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "history"))
	kSQLScroll = key.NewBinding(key.WithKeys("pgup", "pgdown", "shift+left", "shift+right"), key.WithHelp("pgup/pgdn shift+←→", "scroll"))
	kSQLWrite  = key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "read-only/write"))
	kSQLClose  = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close"))
	kConsole   = key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "SQL console"))
)

const consoleOwner = "mariadb-console"

// dbConsole is the SQL console of one database (or none).
type dbConsole struct {
	db      string
	input   textinput.Model
	write   bool
	busy    bool
	ran     string // the statement the result belongs to
	lines   []string
	cut     bool
	err     string
	top     int // first result line shown
	left    int // columns scrolled to the right
	hist    []string
	hidx    int // len(hist): the new line
	draft   string
	pending *mariadb.QueryResult
}

func newDBConsole(db string) *dbConsole {
	ti := textinput.New()
	ti.Prompt = "SQL> "
	ti.CharLimit = 8192
	ti.Placeholder = "e.g. SELECT * FROM t LIMIT 10, SHOW TABLES or DESCRIBE t"
	ti.Focus()
	return &dbConsole{db: db, input: ti}
}

func (s *mariadbScreen) runSQL() tea.Cmd {
	c := s.console
	sql := strings.TrimSpace(c.input.Value())
	if sql == "" {
		return nil
	}
	if len(c.hist) == 0 || c.hist[len(c.hist)-1] != sql {
		c.hist = append(c.hist, sql)
	}
	c.hidx, c.draft = len(c.hist), ""
	c.input.SetValue("")
	res := new(mariadb.QueryResult)
	c.pending, c.busy, c.ran, c.err = res, true, sql, ""
	db, write := c.db, c.write
	if write {
		title := "SQL"
		if db != "" {
			title += " in " + db
		}
		title += ": " + ansi.Truncate(mariadb.MaskSQL(strings.Join(strings.Fields(sql), " ")), 200, "…")
		return runFree(s.deps, consoleOwner, title, func(ctx context.Context, log func(string)) error {
			r, err := s.manager(log).Console(ctx, db, sql, true)
			*res = r
			return err
		})
	}
	m := s.manager(nil)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		r, err := m.Console(ctx, db, sql, false)
		*res = r
		return opMsg{owner: consoleOwner, err: err}
	}
}

// consoleDone shows the result of the statement that ran.
func (s *mariadbScreen) consoleDone(msg opMsg) tea.Cmd {
	c := s.console
	if c == nil || c.pending == nil {
		return nil
	}
	r := c.pending
	c.busy, c.pending = false, nil
	c.lines, c.cut, c.top, c.left = r.Lines, r.Cut, 0, 0
	for i, l := range c.lines {
		c.lines[i] = lg.Clean(l)
	}
	if msg.err != nil {
		c.err = lg.Clean(msg.err.Error())
	}
	if c.write && msg.err == nil {
		return func() tea.Msg { return dataChangedMsg{} }
	}
	return nil
}

func (s *mariadbScreen) consoleKey(msg tea.KeyMsg) tea.Cmd {
	c := s.console
	page := max(1, s.height-6)
	switch msg.String() {
	case "esc":
		s.console = nil
		return nil
	case "ctrl+t":
		c.write = !c.write
		return nil
	case "pgup":
		c.top = max(0, c.top-page)
		return nil
	case "pgdown":
		c.top = max(0, min(len(c.lines)-1, c.top+page))
		return nil
	case "shift+left":
		c.left = max(0, c.left-20)
		return nil
	case "shift+right":
		c.left += 20
		return nil
	case "up":
		if c.hidx > 0 {
			if c.hidx == len(c.hist) {
				c.draft = c.input.Value()
			}
			c.hidx--
			c.input.SetValue(c.hist[c.hidx])
			c.input.CursorEnd()
		}
		return nil
	case "down":
		if c.hidx < len(c.hist) {
			c.hidx++
			if c.hidx == len(c.hist) {
				c.input.SetValue(c.draft)
			} else {
				c.input.SetValue(c.hist[c.hidx])
			}
			c.input.CursorEnd()
		}
		return nil
	case "enter":
		if c.busy {
			return nil
		}
		return s.runSQL()
	}
	var cmd tea.Cmd
	c.input, cmd = c.input.Update(msg)
	return cmd
}

func (s *mariadbScreen) consoleView(width, height int) string {
	c := s.console
	where := "no database"
	if c.db != "" {
		where = "database " + c.db
	}
	mode := styleOK.Render("read-only")
	if c.write {
		mode = styleErr.Render("WRITE: changes are made, as root")
	}
	out := []string{styleSection.Render("SQL console") + "  " + styleDim.Render(where) + "  " + mode}
	if c.ran != "" {
		out = append(out, styleDim.Render(ansi.Truncate("> "+strings.Join(strings.Fields(lg.Clean(c.ran)), " "), width, "…")))
	}
	room := max(1, height-len(out)-3)
	var body []string
	switch {
	case c.busy:
		body = []string{styleWarn.Render("running …")}
	case c.err != "":
		body = strings.Split(styleErr.Render(wrap(c.err, width)), "\n")
	case len(c.lines) == 0:
		help := "Read-only runs one SELECT, SHOW, DESCRIBE, EXPLAIN or WITH statement in a transaction that is rolled back (30 s at most). ctrl+t switches to write mode."
		body = strings.Split(styleDim.Render(wrap(help, width)), "\n")
	default:
		for _, l := range c.lines[min(c.top, len(c.lines)):] {
			body = append(body, ansi.Truncate(ansi.Cut(l, c.left, c.left+width+1), width, ""))
			if len(body) == room {
				break
			}
		}
	}
	if len(body) > room {
		body = body[:room]
	}
	out = append(out, body...)
	for len(out) < height-2 {
		out = append(out, "")
	}
	status := ""
	if len(c.lines) > 0 && c.err == "" && !c.busy {
		status = fmt.Sprintf("lines %d–%d of %d", c.top+1, min(len(c.lines), c.top+room), len(c.lines))
		if c.left > 0 {
			status += fmt.Sprintf(" · from column %d", c.left+1)
		}
		if c.cut {
			status += fmt.Sprintf(" · cut at %d lines", mariadb.MaxResultLines)
		}
	}
	out = append(out, styleDim.Render(status))
	c.input.Width = max(10, width-len(c.input.Prompt)-1)
	out = append(out, c.input.View())
	return strings.Join(out, "\n")
}
