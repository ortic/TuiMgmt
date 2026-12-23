// Package fleet is what tuimgmt-fleet knows about several servers: the list
// in ~/.config/tuimgmt/fleet.toml and how to ask each one over SSH. It runs
// on your computer (Linux, macOS), so it must not import the packages that
// manage a server.
package fleet

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// Server is one entry of the list.
type Server struct {
	Name  string `toml:"name"`  // "" is SSH
	SSH   string `toml:"ssh"`   // alias from ~/.ssh/config or [user@]host
	Group string `toml:"group"` // heading in the list, optional
}

const newFile = `# The servers of tuimgmt-fleet. Add one with "a" in tuimgmt-fleet or here:
#   [[server]]
#   name  = "web1"
#   ssh   = "web1"        # alias from ~/.ssh/config, or user@host
#   group = "production"  # optional
# Address, port, user and key belong into ~/.ssh/config.
`

// Path is the list's file: $XDG_CONFIG_HOME or ~/.config, on macOS too.
func Path() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "tuimgmt", "fleet.toml"), nil
}

var sshRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@:/%+\[\]-]*$`)

// Validate checks an entry. The SSH target goes onto ssh's command line, so
// it can't look like an option.
func (s Server) Validate() error {
	if s.SSH == "" {
		return errors.New("ssh: an alias from ~/.ssh/config, or user@host")
	}
	if !sshRE.MatchString(s.SSH) || strings.Contains(s.SSH, "@-") {
		return fmt.Errorf("ssh: %q isn't an alias or user@host", s.SSH)
	}
	for k, v := range map[string]string{"name": s.Name, "group": s.Group} {
		if len(v) > 64 || strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return fmt.Errorf("%s: up to 64 printable characters", k)
		}
	}
	return nil
}

// Parse reads the list and fills in missing names.
func Parse(text string) ([]Server, error) {
	var f struct {
		Server []Server `toml:"server"`
	}
	md, err := toml.Decode(text, &f)
	if err != nil {
		return nil, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return nil, fmt.Errorf("unknown setting %q", u[0].String())
	}
	for i := range f.Server {
		s := &f.Server[i]
		if s.Name == "" {
			s.Name = s.SSH
		}
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("server %d: %w", i+1, err)
		}
		if slices.ContainsFunc(f.Server[:i], func(o Server) bool { return o.Name == s.Name }) {
			return nil, fmt.Errorf("two servers are called %q", s.Name)
		}
	}
	return f.Server, nil
}

func read(path string) (string, []Server, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newFile, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	ss, err := Parse(string(b))
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	return string(b), ss, nil
}

// Load reads the list; a missing file is an empty one.
func Load(path string) ([]Server, error) {
	_, ss, err := read(path)
	return ss, err
}

// Add puts a server at the end of the file. The rest of the file, comments
// included, stays as it is.
func Add(path string, s Server) error {
	if s.Name == "" {
		s.Name = s.SSH
	}
	if err := s.Validate(); err != nil {
		return err
	}
	text, ss, err := read(path)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(ss, func(o Server) bool { return o.Name == s.Name }) {
		return fmt.Errorf("there is already a server called %q", s.Name)
	}
	text = strings.TrimRight(text, "\n") + "\n\n[[server]]\n" +
		"name  = " + strconv.Quote(s.Name) + "\nssh   = " + strconv.Quote(s.SSH) + "\n"
	if s.Group != "" {
		text += "group = " + strconv.Quote(s.Group) + "\n"
	}
	return write(path, text, append(slices.Clone(ss), s))
}

var headRE = regexp.MustCompile(`^\s*\[\[\s*server\s*\]\]`)

// Remove takes a server off the list; nothing happens on the server.
func Remove(path, name string) error {
	text, ss, err := read(path)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ss, func(s Server) bool { return s.Name == name })
	if i < 0 {
		return fmt.Errorf("no server called %q", name)
	}
	lines := strings.SplitAfter(text, "\n")
	var heads []int
	for n, l := range lines {
		if headRE.MatchString(l) {
			heads = append(heads, n)
		}
	}
	if len(heads) != len(ss) {
		return fmt.Errorf("can't find the entry of %q: remove it from %s by hand", name, path)
	}
	from, to := heads[i], len(lines)
	if i+1 < len(heads) {
		to = heads[i+1]
	}
	// comments and blank lines right above the next entry are the next one's
	for to > from+1 && (strings.TrimSpace(lines[to-1]) == "" || strings.HasPrefix(strings.TrimSpace(lines[to-1]), "#")) {
		to--
	}
	lines = slices.Delete(lines, from, to)
	return write(path, strings.Join(lines, ""), slices.Delete(slices.Clone(ss), i, i+1))
}

// write saves text after checking that it says what it should. It replaces
// the file at once, and a symlink's target rather than the symlink (the
// file may live in a dotfiles repository).
func write(path, text string, want []Server) error {
	if got, err := Parse(text); err != nil || !slices.Equal(got, want) {
		return fmt.Errorf("can't change %s safely: edit it by hand", path)
	}
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	t, err := os.CreateTemp(filepath.Dir(path), ".fleet-*")
	if err != nil {
		return err
	}
	defer os.Remove(t.Name())
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	_, err = t.WriteString(text)
	if err = errors.Join(err, t.Chmod(mode), t.Sync(), t.Close()); err != nil {
		return err
	}
	return os.Rename(t.Name(), path)
}
