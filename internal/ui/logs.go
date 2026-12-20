package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"tuimgmt/internal/logs"
)

// logsInterval is how often a followed log is polled (a var for tests).
var logsInterval = time.Second

const (
	logsInitial = 2000  // lines read when a log is opened
	logsKeep    = 10000 // lines kept while following
)

type (
	// openLogMsg asks the Logs screen to show a file (from Sites or Apps).
	openLogMsg struct{ path, title string }

	logsReadMsg struct {
		gen     int
		lines   []string
		pos     logs.Pos
		cursor  string
		rotated bool
		initial bool
		err     error
	}
	logsTickMsg struct{ gen int }
)

var (
	kOpenLog  = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open"))
	kFollow   = key.NewBinding(key.WithKeys(" "), key.WithHelp("space", "follow/pause"))
	kSearch   = key.NewBinding(key.WithKeys("/"), key.WithHelp("/ n N", "search"))
	kFilter   = key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "filter"))
	kProblems = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "errors only"))
	kWrap     = key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "wrap"))
	kRotated  = key.NewBinding(key.WithKeys("["), key.WithHelp("[", "older file"))
	kNewer    = key.NewBinding(key.WithKeys("]"), key.WithHelp("]", "newer file"))
	kTime     = key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "time range"))
	kStats    = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "stats"))
	kEnds     = key.NewBinding(key.WithKeys("g", "G"), key.WithHelp("g/G", "top/end"))
	kPage     = key.NewBinding(key.WithKeys("pgup", "pgdown"), key.WithHelp("pgup/pgdn", "page"))
	kInput    = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter/esc", "apply/cancel"))
)

var (
	kUnit  = key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "journal of a unit"))
	unitRe = regexp.MustCompile(`^[A-Za-z0-9@._:-]{1,100}$`)
)

var styleMatch = lipgloss.NewStyle().Reverse(true)

type logsScreen struct {
	unitInput      *textinput.Model // asking for a systemd unit
	deps           Deps
	lg             *logs.Logs
	sources        []logs.Source
	allSources     []logs.Source
	filter         listFilter
	cursor, offset int
	v              *logView
	height         int
}

// logView is an open log.
type logView struct {
	src     logs.Source
	files   []string // the log and its rotated files; empty for the journal
	fileIdx int
	gen     int

	lines  []string
	low    []string // lower case, for search and filter
	levels []logs.Level
	times  []time.Time // zero: no time found (none before either)
	rng    logs.Range
	pos    logs.Pos
	cursor string
	loaded bool
	err    error
	note   string

	follow       bool
	bottom       int // index of the last line shown when not following
	newLines     int // arrived while paused
	wrap         bool
	onlyProblems bool
	filter       string
	search       string
	stats        bool

	input     textinput.Model
	inputKind string // "", "search", "filter", "time"
}

func newLogsScreen(deps Deps) *logsScreen {
	return &logsScreen{deps: deps, lg: &logs.Logs{R: deps.Runner, Root: deps.LogRoot}}
}

func (s *logsScreen) Title() string { return "Logs" }
func (s *logsScreen) Init() tea.Cmd {
	s.discover()
	return nil
}
func (s *logsScreen) CapturesInput() bool {
	return s.unitInput != nil || (s.v != nil && s.v.inputKind != "") || (s.v == nil && s.filter.typing)
}
func (s *logsScreen) InSubView() bool { return s.v != nil || s.filter.active() }

func (s *logsScreen) discover() {
	s.allSources = s.lg.Discover(s.deps.Paths.AuditLog)
	s.sources = keep(s.allSources, func(x logs.Source) bool { return s.filter.match(x.Group, x.Name, x.Where()) })
	s.cursor = max(0, min(s.cursor, len(s.sources)-1))
}

func (s *logsScreen) Keys() []key.Binding {
	switch {
	case s.v == nil:
		if s.unitInput != nil {
			return []key.Binding{kInput}
		}
		if s.filter.typing {
			return []key.Binding{kFilterIn}
		}
		return []key.Binding{kMove, kOpenLog, kUnit, kListFilter, kRefresh}
	case s.v.inputKind != "":
		return []key.Binding{kInput}
	case s.v.stats:
		return []key.Binding{kStats, kBack}
	}
	ks := []key.Binding{kMove, kPage, kEnds, kFollow, kSearch, kFilter, kTime, kProblems, kWrap}
	if len(s.v.files) > 1 {
		ks = append(ks, kRotated, kNewer)
	}
	if s.v.src.Access {
		ks = append(ks, kStats)
	}
	return append(ks, kBack)
}

func (s *logsScreen) Update(msg tea.Msg) (Screen, tea.Cmd) {
	switch msg := msg.(type) {
	case openLogMsg:
		s.discover()
		src := logs.Source{Group: "", Name: msg.title, Path: msg.path, Access: strings.HasSuffix(msg.path, ".access.log")}
		for _, x := range s.allSources {
			if x.Path == msg.path {
				src = x
			}
		}
		return s, s.open(src)
	case logsReadMsg:
		if s.v == nil || msg.gen != s.v.gen {
			return s, nil
		}
		s.v.got(msg)
		if !s.v.live() {
			return s, nil
		}
		gen := s.v.gen
		return s, tea.Tick(logsInterval, func(time.Time) tea.Msg { return logsTickMsg{gen} })
	case logsTickMsg:
		if s.v == nil || msg.gen != s.v.gen {
			return s, nil
		}
		return s, s.read(false)
	case BootstrapDoneMsg, dataChangedMsg:
		if s.v == nil {
			s.discover()
		}
	case tea.KeyMsg:
		if s.unitInput != nil {
			switch msg.String() {
			case "esc":
				s.unitInput = nil
			case "enter":
				unit := strings.TrimSpace(s.unitInput.Value())
				s.unitInput = nil
				if !unitRe.MatchString(unit) {
					return s, nil
				}
				return s, s.open(logs.Source{Group: "journal", Name: unit, Journal: []string{"-u", unit}})
			default:
				ti, c := s.unitInput.Update(msg)
				s.unitInput = &ti
				return s, c
			}
			return s, nil
		}
		if s.v != nil {
			return s, s.viewKey(msg)
		}
		if h, ch, cmd := s.filter.key(msg); h {
			if ch {
				s.discover()
			}
			return s, cmd
		}
		switch {
		case key.Matches(msg, keys.Up):
			s.cursor = max(0, s.cursor-1)
		case key.Matches(msg, keys.Down):
			s.cursor = max(0, min(len(s.sources)-1, s.cursor+1))
		case msg.String() == "r":
			s.discover()
		case msg.String() == "u":
			ti := textinput.New()
			ti.Prompt = "unit: "
			ti.CharLimit = 100
			ti.Focus()
			s.unitInput = &ti
		case msg.String() == "enter" && len(s.sources) > 0:
			return s, s.open(s.sources[s.cursor])
		}
	}
	return s, nil
}

func (s *logsScreen) open(src logs.Source) tea.Cmd {
	old := 0
	if s.v != nil {
		old = s.v.gen
	}
	ti := textinput.New()
	ti.CharLimit = 200
	s.v = &logView{src: src, gen: old + 1, follow: true, input: ti}
	if src.Path != "" {
		s.v.files = append([]string{src.Path}, s.lg.Rotated(src.Path)...)
	}
	return s.read(true)
}

// read loads a log (initial) or what was added since the last read.
func (s *logsScreen) read(initial bool) tea.Cmd {
	v, lg := s.v, s.lg
	gen, pos, cursor := v.gen, v.pos, v.cursor
	src := v.src
	src.Journal = append(append([]string{}, src.Journal...), v.rng.JournalArgs()...)
	file := ""
	if len(v.files) > 0 {
		file = v.files[v.fileIdx]
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		m := logsReadMsg{gen: gen, initial: initial}
		switch {
		case file == "" && initial:
			m.lines, m.cursor, m.err = lg.Journal(ctx, src.Journal, logsInitial)
		case file == "":
			m.lines, m.cursor, m.err = lg.JournalSince(ctx, src.Journal, cursor)
		case initial:
			m.lines, m.pos, m.err = lg.Tail(file, logsInitial)
		default:
			m.lines, m.pos, m.rotated, m.err = lg.Since(file, pos)
		}
		return m
	}
}

// live: the view shows the current log (not a rotated file) and polls it.
func (v *logView) live() bool { return v.fileIdx == 0 && v.err == nil }

func (v *logView) got(m logsReadMsg) {
	v.loaded = true
	if m.err != nil {
		v.err = m.err
		return
	}
	if m.initial {
		v.lines, v.low, v.levels, v.times = nil, nil, nil, nil
		v.bottom = 0
	}
	if m.rotated {
		v.note = "the log was rotated at " + time.Now().Format("15:04:05")
	}
	v.pos = m.pos
	if m.cursor != "" {
		v.cursor = m.cursor
	}
	now := time.Now()
	for _, l := range m.lines {
		t, ok := logs.LineTime(l, now)
		if !ok && len(v.times) > 0 {
			t = v.times[len(v.times)-1] // a continuation of the line before
		}
		v.times = append(v.times, t)
		v.lines = append(v.lines, l)
		v.low = append(v.low, strings.ToLower(l))
		v.levels = append(v.levels, logs.Classify(l))
	}
	if !m.initial && !v.follow {
		v.newLines += len(m.lines)
	}
	if cut := len(v.lines) - logsKeep; cut > 0 {
		v.lines, v.low, v.levels, v.times = v.lines[cut:], v.low[cut:], v.levels[cut:], v.times[cut:]
		v.bottom = max(0, v.bottom-cut)
	}
	if m.initial {
		v.bottom = len(v.lines) - 1
		if len(v.files) > 0 {
			v.rangeNote()
		}
	}
}

func (v *logView) visible(i int) bool {
	if v.onlyProblems && v.levels[i] != logs.Bad && v.levels[i] != logs.Warn {
		return false
	}
	if !v.rng.Empty() && (v.times[i].IsZero() || !v.rng.Contains(v.times[i])) {
		return false
	}
	return v.filter == "" || strings.Contains(v.low[i], v.filter)
}

// step moves from line i over n visible lines (n < 0: up) and returns the
// line it ends on; it stops at the first or last visible line.
func (v *logView) step(i, n int) int {
	dir := 1
	if n < 0 {
		dir, n = -1, -n
	}
	at := i
	for j := i + dir; j >= 0 && j < len(v.lines) && n > 0; j += dir {
		if v.visible(j) {
			at, n = j, n-1
		}
	}
	return at
}

func (v *logView) end() int {
	for j := len(v.lines) - 1; j >= 0; j-- {
		if v.visible(j) {
			return j
		}
	}
	return -1
}

func (v *logView) last() int {
	if v.follow {
		return v.end()
	}
	return min(v.bottom, len(v.lines)-1)
}

func (s *logsScreen) viewKey(msg tea.KeyMsg) tea.Cmd {
	v := s.v
	if v.inputKind != "" {
		switch msg.String() {
		case "esc":
			v.inputKind = ""
		case "enter":
			if v.inputKind == "time" {
				v.inputKind = ""
				r, err := logs.ParseRange(v.input.Value(), time.Now())
				if err != nil {
					v.note = err.Error()
					return nil
				}
				v.rng, v.note = r, ""
				v.follow, v.newLines = v.live(), 0
				v.bottom = v.end()
				if len(v.files) == 0 { // the journal is asked again
					v.gen, v.err, v.loaded, v.cursor = v.gen+1, nil, false, ""
					return s.read(true)
				}
				v.rangeNote()
				return nil
			}
			val := strings.ToLower(v.input.Value())
			if strings.TrimSpace(val) == "" {
				val = ""
			}
			if v.inputKind == "filter" {
				v.filter = val
			} else {
				v.search = val
				s.findNext(-1)
			}
			v.inputKind = ""
		default:
			var c tea.Cmd
			v.input, c = v.input.Update(msg)
			return c
		}
		return nil
	}
	if v.stats {
		if k := msg.String(); k == "s" || k == "esc" || k == "left" {
			v.stats = false
		}
		return nil
	}
	page := max(1, s.height-3)
	pause := func() {
		if v.follow {
			v.bottom, v.follow, v.newLines = v.end(), false, 0
		}
	}
	switch msg.String() {
	case "esc", "left":
		s.v = nil
		s.discover()
	case "up", "k":
		pause()
		v.bottom = v.step(v.bottom, -1)
	case "down", "j":
		pause()
		v.bottom = v.step(v.bottom, 1)
	case "pgup", "b":
		pause()
		v.bottom = v.step(v.bottom, -page)
	case "pgdown":
		pause()
		v.bottom = v.step(v.bottom, page)
	case "g", "home":
		pause()
		v.bottom = v.step(v.step(len(v.lines), -len(v.lines)), page-1)
	case "G", "end":
		v.follow, v.newLines = v.live(), 0
		v.bottom = v.end()
	case " ":
		if v.follow {
			pause()
		} else {
			v.follow, v.newLines = v.live(), 0
		}
	case "/":
		s.ask("search", v.search)
	case "t":
		s.ask("time", v.rng.Text)
		v.input.Placeholder = "1h, 30m, 2d, today, yesterday, 10:00..11:30, 2026-12-16 08:00..; empty: all"
	case "f":
		s.ask("filter", v.filter)
	case "n":
		s.findNext(-1)
	case "N":
		s.findNext(1)
	case "e":
		v.onlyProblems = !v.onlyProblems
	case "w":
		v.wrap = !v.wrap
	case "s":
		if v.src.Access {
			v.stats = true
		}
	case "[", "]":
		i := v.fileIdx + 1
		if msg.String() == "]" {
			i = v.fileIdx - 1
		}
		if i >= 0 && i < len(v.files) {
			v.fileIdx, v.gen, v.err, v.loaded, v.note = i, v.gen+1, nil, false, ""
			v.follow, v.pos, v.newLines = i == 0, logs.Pos{}, 0
			return s.read(true)
		}
	case "r":
		v.gen, v.err, v.loaded, v.pos, v.cursor = v.gen+1, nil, false, logs.Pos{}, ""
		return s.read(true)
	}
	return nil
}

// rangeNote says when a file's loaded lines don't reach back to the start
// of the time range, or have no times at all.
func (v *logView) rangeNote() {
	if v.rng.Empty() || len(v.lines) == 0 {
		return
	}
	first := time.Time{}
	for _, t := range v.times {
		if !t.IsZero() {
			first = t
			break
		}
	}
	switch {
	case first.IsZero():
		v.note = "this log has no times in its lines; the time range hides everything"
	case !v.rng.From.IsZero() && first.After(v.rng.From):
		v.note = "the loaded lines start at " + first.Local().Format("2006-01-02 15:04") + "; older ones are in the older files ([)"
	}
}

func (s *logsScreen) ask(kind, val string) {
	v := s.v
	v.input.Placeholder = ""
	v.inputKind = kind
	v.input.SetValue(val)
	v.input.CursorEnd()
	v.input.Prompt = kind + ": "
	v.input.Focus()
}

// findNext jumps to the next match of the search: dir -1 goes up (older
// lines, like n in less when reading from the end), 1 goes down.
func (s *logsScreen) findNext(dir int) {
	v := s.v
	if v.search == "" {
		return
	}
	start := v.last()
	for j := start + dir; j >= 0 && j < len(v.lines); j += dir {
		if v.visible(j) && strings.Contains(v.low[j], v.search) {
			v.follow, v.bottom, v.note = false, j, ""
			return
		}
	}
	v.note = "no more matches for “" + v.search + "”"
}

func (s *logsScreen) View(width, height int) string {
	s.height = height
	if s.v != nil {
		return s.viewLog(width, height)
	}
	var b strings.Builder
	b.WriteString(styleSection.Render("Logs") + "\n")
	if fl := s.filter.line(width, len(s.sources), len(s.allSources)); fl != "" {
		b.WriteString(fl + "\n")
		height--
	}
	rows := make([][]string, len(s.sources))
	for i, x := range s.sources {
		size := styleDim.Render("journal")
		if n := s.lg.Size(x.Path); n >= 0 {
			size = humanBytes(uint64(n))
		}
		rows[i] = []string{x.Group, x.Name, size, styleDim.Render(x.Where())}
	}
	cols := []column{{"Group", 9}, {"Log", 24}, {"Size", 9}, {"Where", 0}}
	if s.unitInput != nil {
		b.WriteString(s.unitInput.View() + styleDim.Render("  e.g. nginx, cron, php8.6-fpm") + "\n")
		height--
	}
	b.WriteString(table(cols, rows, s.cursor, &s.offset, width, height-1))
	return b.String()
}

func (s *logsScreen) viewLog(width, height int) string {
	v := s.v
	title := v.src.Name
	if v.src.Group != "" {
		title = v.src.Group + " · " + title
	}
	where := v.src.Where()
	if len(v.files) > 0 {
		where = v.files[v.fileIdx]
		if v.fileIdx > 0 {
			where += styleWarn.Render(fmt.Sprintf(" (older file %d of %d)", v.fileIdx, len(v.files)-1))
		}
	}
	var state string
	switch {
	case !v.live():
		state = styleDim.Render("not following")
	case v.follow:
		state = styleOK.Render("● following")
	case v.newLines > 0:
		state = styleWarn.Render(fmt.Sprintf("❚❚ paused · %d new", v.newLines))
	default:
		state = styleWarn.Render("❚❚ paused")
	}
	head := styleSection.Render(title) + "  " + styleDim.Render(filepath.ToSlash(where))
	var flags []string
	flags = append(flags, state)
	if v.filter != "" {
		flags = append(flags, "filter “"+v.filter+"”")
	}
	if v.onlyProblems {
		flags = append(flags, styleErr.Render("errors/warnings only"))
	}
	if v.search != "" {
		flags = append(flags, "search “"+v.search+"”")
	}
	if !v.rng.Empty() {
		flags = append(flags, styleWarn.Render("time “"+v.rng.Text+"”"))
	}
	if v.wrap {
		flags = append(flags, "wrap")
	}
	out := []string{head, strings.Join(flags, styleDim.Render(" · "))}
	room := max(1, height-3)
	var body []string
	switch {
	case !v.loaded:
		body = []string{styleDim.Render("Loading…")}
	case v.err != nil:
		body = strings.Split(styleErr.Render(wrap(v.err.Error(), width)), "\n")
	case v.stats:
		body = strings.Split(statsView(v.lines, width), "\n")
	default:
		body = v.render(width, room)
	}
	if len(body) > room {
		body = body[:room]
	}
	out = append(out, body...)
	for len(out) < height-1 {
		out = append(out, "")
	}
	switch {
	case v.inputKind != "":
		v.input.Width = max(10, width-len(v.input.Prompt)-2)
		out = append(out, v.input.View())
	case v.note != "":
		out = append(out, styleWarn.Render(v.note))
	default:
		out = append(out, styleDim.Render(fmt.Sprintf("%d lines", len(v.lines))))
	}
	return strings.Join(out, "\n")
}

// render draws the lines that end at the current one, bottom up.
func (v *logView) render(width, room int) []string {
	last := v.last()
	if last < 0 || !v.visible(last) {
		if len(v.lines) == 0 {
			return []string{styleDim.Render("(empty)")}
		}
		if last = v.step(last, -1); last < 0 || !v.visible(last) {
			return []string{styleDim.Render("(no line matches)")}
		}
	}
	var rows []string
	for j := last; j >= 0 && len(rows) < room; j-- {
		if !v.visible(j) {
			continue
		}
		segs := []string{v.lines[j]}
		if v.wrap && ansi.StringWidth(v.lines[j]) > width {
			segs = strings.Split(ansi.Hardwrap(v.lines[j], width, true), "\n")
		}
		for i := len(segs) - 1; i >= 0; i-- {
			rows = append(rows, v.style(segs[i], v.levels[j]))
		}
	}
	if len(rows) > room {
		rows = rows[:room]
	}
	for i, k := 0, len(rows)-1; i < k; i, k = i+1, k-1 {
		rows[i], rows[k] = rows[k], rows[i]
	}
	return rows
}

func (v *logView) style(seg string, lv logs.Level) string {
	base := lipgloss.NewStyle()
	switch lv {
	case logs.Bad:
		base = styleErr
	case logs.Warn:
		base = styleWarn
	case logs.Good:
		base = styleOK
	}
	low := strings.ToLower(seg)
	if v.search == "" || len(low) != len(seg) || !strings.Contains(low, v.search) {
		return base.Render(seg)
	}
	var b strings.Builder
	for {
		i := strings.Index(low, v.search)
		if i < 0 {
			b.WriteString(base.Render(seg))
			return b.String()
		}
		n := len(v.search)
		b.WriteString(base.Render(seg[:i]) + styleMatch.Render(seg[i:i+n]))
		seg, low = seg[i+n:], low[i+n:]
	}
}

// statsView summarizes the access log lines of the last hour.
func statsView(lines []string, width int) string {
	since := time.Now().Add(-time.Hour)
	keep := func(ts string) bool {
		t, err := time.Parse(logs.AccessTime, ts)
		return err == nil && t.After(since)
	}
	st := logs.AccessStats(lines, keep, 8)
	var b strings.Builder
	b.WriteString(styleBold.Render(fmt.Sprintf("Last hour: %d requests", st.Lines)) +
		styleDim.Render(fmt.Sprintf(" (of the %d lines loaded)", len(lines))) + "\n")
	list := func(title string, cs []logs.Count, color func(string) string) {
		b.WriteString("\n" + styleSection.Render(title) + "\n")
		if len(cs) == 0 {
			b.WriteString(styleDim.Render("  –") + "\n")
		}
		for _, c := range cs {
			k := c.Key
			if color != nil {
				k = color(k)
			}
			b.WriteString(fmt.Sprintf("  %6d  %s\n", c.N, ansi.Truncate(k, width-10, "…")))
		}
	}
	list("Status codes", st.Status, func(k string) string {
		switch k[0] {
		case '5':
			return styleErr.Render(k)
		case '4':
			return styleWarn.Render(k)
		}
		return k
	})
	list("Top IPs", st.IPs, nil)
	list("Top paths", st.Paths, nil)
	return b.String()
}
