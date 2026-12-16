// Package sys is the layer between tuimgmt and the operating system: it runs
// commands, reads system information and checks the environment.
package sys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Result is what a command printed and how it ended.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner runs commands. Arguments are always passed as a list and never
// through a shell, so names typed by the user can't inject anything.
//
// Query is for commands that only read; Exec is for commands that change the
// system. A dry-run Runner executes queries but only records changes.
type Runner interface {
	Query(ctx context.Context, name string, args ...string) (Result, error)
	Exec(ctx context.Context, name string, args ...string) (Result, error)
	// Stream is Exec for long commands (apt): every line of stdout and
	// stderr goes to out as soon as it is printed.
	Stream(ctx context.Context, out func(line string), name string, args ...string) (Result, error)
	// ExecStdin is Exec with stdin; for secrets that must not show up in
	// the process list (SQL with passwords).
	ExecStdin(ctx context.Context, stdin string, name string, args ...string) (Result, error)
}

// ExitError is returned when a command ran but ended with a non-zero exit code.
type ExitError struct {
	Cmd    string
	Result Result
}

func (e *ExitError) Error() string {
	msg := strings.TrimSpace(e.Result.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(e.Result.Stdout)
	}
	if msg == "" {
		return fmt.Sprintf("%s: exit code %d", e.Cmd, e.Result.ExitCode)
	}
	return fmt.Sprintf("%s: exit code %d: %s", e.Cmd, e.Result.ExitCode, msg)
}

// CommandLine formats a command for display and logs (not for a shell).
func CommandLine(name string, args ...string) string {
	parts := make([]string, 0, len(args)+1)
	for _, a := range append([]string{name}, args...) {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$`*?[]{}~;&|<>()#!") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}

// ExecRunner runs commands for real.
type ExecRunner struct{}

func (ExecRunner) Query(ctx context.Context, name string, args ...string) (Result, error) {
	return run(ctx, name, args)
}

func (ExecRunner) Exec(ctx context.Context, name string, args ...string) (Result, error) {
	return run(ctx, name, args)
}

func (ExecRunner) Stream(ctx context.Context, out func(string), name string, args ...string) (Result, error) {
	cmd := command(ctx, name, args)
	lw := &lineWriter{out: out}
	cmd.Stdout = lw
	cmd.Stderr = lw
	err := cmd.Run()
	lw.flush()
	return result(Result{Stdout: lw.all.String()}, err, name, args)
}

func (ExecRunner) ExecStdin(ctx context.Context, stdin string, name string, args ...string) (Result, error) {
	cmd := command(ctx, name, args)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return result(Result{Stdout: stdout.String(), Stderr: stderr.String()}, err, name, args)
}

func command(ctx context.Context, name string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	// A process group of its own, so that cancelling also ends what the
	// command started (sh -c …). SIGTERM first: dpkg cleans up after itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second
	// Stable, parseable output regardless of the user's locale; never ask.
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER=",
		"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a")
	return cmd
}

func run(ctx context.Context, name string, args []string) (Result, error) {
	cmd := command(ctx, name, args)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return result(Result{Stdout: stdout.String(), Stderr: stderr.String()}, err, name, args)
}

func result(res Result, err error, name string, args []string) (Result, error) {
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, &ExitError{Cmd: CommandLine(name, args...), Result: res}
		}
		return res, err
	}
	return res, nil
}

// lineWriter cuts output into lines; \r counts as a line end too (apt progress).
type lineWriter struct {
	out func(string)
	all bytes.Buffer
	cur []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.all.Write(p)
	for _, c := range p {
		if c == '\n' || c == '\r' {
			w.flush()
			continue
		}
		w.cur = append(w.cur, c)
	}
	return len(p), nil
}

func (w *lineWriter) flush() {
	if len(w.cur) > 0 && w.out != nil {
		w.out(string(w.cur))
	}
	w.cur = w.cur[:0]
}

// DryRunner executes queries with Inner but only records changes.
type DryRunner struct {
	Inner Runner

	mu      sync.Mutex
	planned []string
}

func (d *DryRunner) Query(ctx context.Context, name string, args ...string) (Result, error) {
	return d.Inner.Query(ctx, name, args...)
}

func (d *DryRunner) Exec(_ context.Context, name string, args ...string) (Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.planned = append(d.planned, CommandLine(name, args...))
	return Result{}, nil
}

func (d *DryRunner) Stream(ctx context.Context, out func(string), name string, args ...string) (Result, error) {
	if out != nil {
		out("(dry run) " + CommandLine(name, args...))
	}
	return d.Exec(ctx, name, args...)
}

func (d *DryRunner) ExecStdin(ctx context.Context, _ string, name string, args ...string) (Result, error) {
	return d.Exec(ctx, name, append(args, "< (stdin)")...)
}

// Note records a change that isn't a command (a file write).
func (d *DryRunner) Note(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.planned = append(d.planned, s)
}

// Planned returns the changes that would have been made.
func (d *DryRunner) Planned() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.planned...)
}

// FakeRunner answers with prepared results; for tests.
type FakeRunner struct {
	mu        sync.Mutex
	responses map[string]Result
	fallback  *Result
	calls     []string
	stdins    []string
}

func (f *FakeRunner) ExecStdin(_ context.Context, stdin string, name string, args ...string) (Result, error) {
	f.mu.Lock()
	f.stdins = append(f.stdins, stdin)
	f.mu.Unlock()
	return f.answer(name, args)
}

// Stdins returns what ExecStdin got, in order.
func (f *FakeRunner) Stdins() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stdins...)
}

// On prepares the result for a command line as CommandLine formats it.
func (f *FakeRunner) On(cmdline string, res Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.responses == nil {
		f.responses = map[string]Result{}
	}
	f.responses[cmdline] = res
}

// Calls returns the command lines run so far.
func (f *FakeRunner) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *FakeRunner) Query(_ context.Context, name string, args ...string) (Result, error) {
	return f.answer(name, args)
}

func (f *FakeRunner) Exec(_ context.Context, name string, args ...string) (Result, error) {
	return f.answer(name, args)
}

func (f *FakeRunner) Stream(_ context.Context, out func(string), name string, args ...string) (Result, error) {
	res, err := f.answer(name, args)
	if out != nil {
		for l := range strings.SplitSeq(strings.TrimRight(res.Stdout, "\n"), "\n") {
			if l != "" {
				out(l)
			}
		}
	}
	return res, err
}

// Default answers commands that weren't prepared with On, instead of failing.
func (f *FakeRunner) Default(res Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fallback = &res
}

func (f *FakeRunner) answer(name string, args []string) (Result, error) {
	line := CommandLine(name, args...)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, line)
	res, ok := f.responses[line]
	if !ok && f.fallback != nil {
		res, ok = *f.fallback, true
	}
	if !ok {
		return Result{}, fmt.Errorf("fake runner: unexpected command %q", line)
	}
	if res.ExitCode != 0 {
		return res, &ExitError{Cmd: line, Result: res}
	}
	return res, nil
}
