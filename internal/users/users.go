// Package users manages the Linux users of the server (UID ≥ 1000): create,
// delete, shell, groups, sudo, password, lock, and their SSH keys.
//
// authorized_keys is read and written as the user (runuser), never as root
// in a folder the user controls, so a symlink can't make root read or
// overwrite another file.
package users

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tuimgmt/internal/sys"
	"tuimgmt/internal/validate"
)

const (
	MinUID = 1000
	MaxUID = 60000
	// Nologin is the shell of users that may not log in (site users).
	Nologin = "/usr/sbin/nologin"
)

// User is a Linux user.
type User struct {
	Name     string
	UID, GID int
	Home     string
	Shell    string
	Groups   []string // supplementary groups
	Password string   // "set", "none", "?" (shadow unreadable)
	Locked   bool     // account expired: no login at all, keys neither
	Keys     int      // SSH keys; -1 when unknown
	KeysErr  string
}

// Sudo says whether the user is in the sudo group.
func (u User) Sudo() bool { return slices.Contains(u.Groups, "sudo") }

// CanLogin: the shell isn't nologin/false.
func (u User) CanLogin() bool {
	return u.Shell != "" && !strings.HasSuffix(u.Shell, "/nologin") && !strings.HasSuffix(u.Shell, "/false")
}

// Manager changes users.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Log func(string)
}

func (m *Manager) log(format string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(format, a...))
	}
}

func (m *Manager) exec(ctx context.Context, name string, args ...string) error {
	m.log("$ %s", sys.CommandLine(name, args...))
	_, err := m.R.Exec(ctx, name, args...)
	return err
}

// Current is the person running tuimgmt (the sudo user), whom tuimgmt
// never locks out.
func Current() string {
	if u := os.Getenv("SUDO_USER"); u != "" && u != "root" {
		return u
	}
	if u := os.Getenv("USER"); u != "root" {
		return u
	}
	return ""
}

func fields(data []byte, n int) [][]string {
	var out [][]string
	for _, l := range strings.Split(string(data), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Split(l, ":")
		if len(f) >= n {
			out = append(out, f)
		}
	}
	return out
}

// List reads /etc/passwd, /etc/group and /etc/shadow; with keys it also
// counts each user's SSH keys.
func (m *Manager) List(ctx context.Context, keys bool) ([]User, error) {
	pw, err := m.F.ReadFile("/etc/passwd")
	if err != nil {
		return nil, err
	}
	gr, _ := m.F.ReadFile("/etc/group")
	sh, shErr := m.F.ReadFile("/etc/shadow")
	groups := map[string][]string{}
	for _, g := range fields(gr, 4) {
		for _, mem := range strings.Split(g[3], ",") {
			if mem != "" {
				groups[mem] = append(groups[mem], g[0])
			}
		}
	}
	shadow := map[string][]string{}
	for _, s := range fields(sh, 9) {
		shadow[s[0]] = s
	}
	var out []User
	for _, p := range fields(pw, 7) {
		uid, _ := strconv.Atoi(p[2])
		if uid < MinUID || uid >= MaxUID {
			continue
		}
		gid, _ := strconv.Atoi(p[3])
		u := User{Name: p[0], UID: uid, GID: gid, Home: p[5], Shell: p[6], Groups: groups[p[0]], Password: "?", Keys: -1}
		if s, ok := shadow[p[0]]; ok && shErr == nil {
			u.Password = "set"
			if h := s[1]; h == "" || strings.HasPrefix(h, "!") || strings.HasPrefix(h, "*") {
				u.Password = "none"
			}
			// expire is in days since 1970; tuimgmt locks with 1.
			if e, err := strconv.Atoi(s[7]); err == nil && e >= 0 && e <= 1 {
				u.Locked = true
			}
		}
		if keys {
			ks, err := m.Keys(ctx, u)
			if err != nil {
				u.KeysErr = err.Error()
			} else {
				u.Keys = len(ks)
			}
		}
		out = append(out, u)
	}
	return out, nil
}

// Get returns one user (keys counted).
func (m *Manager) Get(ctx context.Context, name string) (User, error) {
	us, err := m.List(ctx, false)
	if err != nil {
		return User{}, err
	}
	for _, u := range us {
		if u.Name == name {
			ks, err := m.Keys(ctx, u)
			if err == nil {
				u.Keys = len(ks)
			}
			return u, nil
		}
	}
	return User{}, fmt.Errorf("no user %s (with UID %d–%d)", name, MinUID, MaxUID-1)
}

// Shells are the login shells offered: those of /etc/shells that exist,
// and nologin.
func (m *Manager) Shells() []string {
	out := []string{"/bin/bash"}
	if data, err := m.F.ReadFile("/etc/shells"); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "/bin/") && !slices.Contains(out, l) && !strings.HasSuffix(l, "rbash") {
				out = append(out, l)
			}
		}
	}
	return append(out, Nologin)
}

func (m *Manager) checkShell(shell string) error {
	if !slices.Contains(m.Shells(), shell) {
		return fmt.Errorf("shell %q isn't in /etc/shells", shell)
	}
	return nil
}

// CreateOptions are the choices for a new user.
type CreateOptions struct {
	Shell    string
	Sudo     bool
	Key      string // an SSH public key; empty for none
	Password string // empty for none
}

// Create makes a user with a home of its own (mode 750).
func (m *Manager) Create(ctx context.Context, name string, o CreateOptions) error {
	if err := validate.User(name); err != nil {
		return err
	}
	if o.Shell == "" {
		o.Shell = "/bin/bash"
	}
	if err := m.checkShell(o.Shell); err != nil {
		return err
	}
	var key Key
	if o.Key != "" {
		var err error
		if key, err = ParseKey(o.Key); err != nil {
			return err
		}
	}
	if _, err := m.R.Query(ctx, "getent", "passwd", name); err == nil {
		return fmt.Errorf("user %s exists already", name)
	}
	args := []string{"--create-home", "--home-dir", "/home/" + name, "--shell", o.Shell}
	if _, err := m.R.Query(ctx, "getent", "group", name); err == nil {
		args = append(args, "--gid", name) // left over from an earlier user
	} else {
		args = append(args, "--user-group")
	}
	if o.Sudo {
		args = append(args, "--groups", "sudo")
	}
	if err := m.exec(ctx, "useradd", append(args, name)...); err != nil {
		return err
	}
	if err := m.exec(ctx, "chmod", "750", "/home/"+name); err != nil {
		return err
	}
	if o.Password != "" {
		if err := m.SetPassword(ctx, name, o.Password); err != nil {
			return err
		}
	}
	if o.Key != "" {
		return m.writeKeys(ctx, User{Name: name, Home: "/home/" + name}, []string{key.Line()})
	}
	return nil
}

// guard refuses changes that would lock out the person running tuimgmt.
func guard(u User, what string) error {
	if u.UID < MinUID || u.UID >= MaxUID {
		return fmt.Errorf("%s isn't a regular user", u.Name)
	}
	if c := Current(); c != "" && c == u.Name {
		return fmt.Errorf("refusing to %s %s: that's you (logged in as %s)", what, u.Name, c)
	}
	return nil
}

// DeleteOptions: keep or remove the home.
type DeleteOptions struct {
	Home bool
	// Sites the user owns; deleting is refused while there are any.
	Sites []string
}

// Delete removes a user.
func (m *Manager) Delete(ctx context.Context, u User, o DeleteOptions) error {
	if err := guard(u, "delete"); err != nil {
		return err
	}
	if len(o.Sites) > 0 {
		return fmt.Errorf("%s owns sites (%s): delete them first, with their user", u.Name, strings.Join(o.Sites, ", "))
	}
	if err := m.SFTPOff(ctx, u.Name); err != nil {
		return err
	}
	// userdel keeps the group while www-data is in it.
	_, _ = m.R.Exec(ctx, "gpasswd", "--delete", "www-data", u.Name)
	args := []string{u.Name}
	if o.Home {
		args = []string{"--remove", u.Name}
	}
	if err := m.exec(ctx, "userdel", args...); err != nil {
		return err
	}
	if _, err := m.R.Query(ctx, "getent", "group", u.Name); err == nil {
		return m.exec(ctx, "groupdel", u.Name)
	}
	return nil
}

// SetShell changes the login shell.
func (m *Manager) SetShell(ctx context.Context, u User, shell string) error {
	if err := m.checkShell(shell); err != nil {
		return err
	}
	if shell == Nologin {
		if err := guard(u, "take the shell of"); err != nil {
			return err
		}
	}
	return m.exec(ctx, "usermod", "--shell", shell, u.Name)
}

var groupRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// SetGroups replaces the supplementary groups.
func (m *Manager) SetGroups(ctx context.Context, u User, groups []string) error {
	for _, g := range groups {
		if !groupRe.MatchString(g) {
			return fmt.Errorf("group %q: not a valid name", g)
		}
		if _, err := m.R.Query(ctx, "getent", "group", g); err != nil {
			return fmt.Errorf("there is no group %s", g)
		}
	}
	if u.Sudo() && !slices.Contains(groups, "sudo") {
		if err := guard(u, "take sudo from"); err != nil {
			return err
		}
	}
	return m.exec(ctx, "usermod", "--groups", strings.Join(groups, ","), u.Name)
}

// SetSudo adds the user to the sudo group or takes them out.
func (m *Manager) SetSudo(ctx context.Context, u User, on bool) error {
	if on {
		return m.exec(ctx, "gpasswd", "--add", u.Name, "sudo")
	}
	if err := guard(u, "take sudo from"); err != nil {
		return err
	}
	return m.exec(ctx, "gpasswd", "--delete", u.Name, "sudo")
}

// SetPassword sets the password (over stdin, never in the process list).
func (m *Manager) SetPassword(ctx context.Context, name, pw string) error {
	if len(pw) < 8 {
		return errors.New("password: at least 8 characters")
	}
	if strings.ContainsAny(pw, ":\n") {
		return errors.New("password: no : or line breaks")
	}
	m.log("$ chpasswd <<< '%s:***'", name)
	_, err := m.R.ExecStdin(ctx, name+":"+pw+"\n", "chpasswd")
	return err
}

// Lock stops every login (password and SSH keys): the account expires.
func (m *Manager) Lock(ctx context.Context, u User) error {
	if err := guard(u, "lock"); err != nil {
		return err
	}
	return m.exec(ctx, "usermod", "--lock", "--expiredate", "1", u.Name)
}

// Unlock undoes Lock.
func (m *Manager) Unlock(ctx context.Context, u User) error {
	return m.exec(ctx, "usermod", "--unlock", "--expiredate", "", u.Name)
}

// Password generates a password of 20 letters and digits.
func Password() string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 20)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			panic(err)
		}
		b[i] = chars[n.Int64()]
	}
	return string(b)
}

// Key is one line of authorized_keys.
type Key struct {
	Options string
	Type    string
	Data    string // base64
	Comment string
	Bits    int
}

var keyTypes = map[string]bool{
	"ssh-ed25519": true, "ssh-rsa": true, "ecdsa-sha2-nistp256": true, "ecdsa-sha2-nistp384": true,
	"ecdsa-sha2-nistp521": true, "sk-ssh-ed25519@openssh.com": true, "sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// ParseKey reads a public key line ([options] type base64 [comment]) and
// checks that the data really is a key of that type.
func ParseKey(line string) (Key, error) {
	line = strings.TrimSpace(line)
	if strings.ContainsAny(line, "\n\r") {
		return Key{}, errors.New("one key per line")
	}
	var k Key
	rest := line
	if f, _, _ := strings.Cut(rest, " "); !keyTypes[f] {
		// Options: up to the first space outside quotes.
		inQ := false
		i := 0
		for ; i < len(rest); i++ {
			if rest[i] == '"' && (i == 0 || rest[i-1] != '\\') {
				inQ = !inQ
			}
			if (rest[i] == ' ' || rest[i] == '\t') && !inQ {
				break
			}
		}
		k.Options, rest = rest[:i], strings.TrimSpace(rest[i:])
	}
	parts := strings.Fields(rest)
	if len(parts) < 2 || !keyTypes[parts[0]] {
		return Key{}, errors.New("not an SSH public key (ssh-ed25519 AAAA… comment)")
	}
	k.Type, k.Data = parts[0], parts[1]
	k.Comment = strings.Join(parts[2:], " ")
	blob, err := base64.StdEncoding.DecodeString(k.Data)
	if err != nil {
		return Key{}, errors.New("the key data isn't valid base64 (copied in full?)")
	}
	str := func() ([]byte, bool) {
		if len(blob) < 4 {
			return nil, false
		}
		n := binary.BigEndian.Uint32(blob)
		if uint64(len(blob)-4) < uint64(n) {
			return nil, false
		}
		s := blob[4 : 4+n]
		blob = blob[4+n:]
		return s, true
	}
	t, ok := str()
	if !ok || string(t) != k.Type {
		return Key{}, fmt.Errorf("the key data isn't a %s key", k.Type)
	}
	switch k.Type {
	case "ssh-rsa":
		_, ok1 := str()
		n, ok2 := str()
		if !ok1 || !ok2 {
			return Key{}, errors.New("broken RSA key")
		}
		if len(n) > 0 && n[0] == 0 {
			n = n[1:]
		}
		k.Bits = len(n) * 8
		if k.Bits < 2048 {
			return Key{}, fmt.Errorf("RSA key of %d bits: at least 2048", k.Bits)
		}
	case "ssh-ed25519", "sk-ssh-ed25519@openssh.com":
		k.Bits = 256
		if p, ok := str(); !ok || len(p) != 32 {
			return Key{}, errors.New("broken ed25519 key")
		}
	default:
		k.Bits, _ = strconv.Atoi(strings.TrimPrefix(strings.TrimSuffix(k.Type, "@openssh.com"), "ecdsa-sha2-nistp"))
		if c, ok := str(); !ok || len(c) == 0 {
			return Key{}, errors.New("broken ECDSA key")
		}
	}
	return k, nil
}

// Fingerprint is the SHA256 fingerprint as ssh-keygen -l shows it.
func (k Key) Fingerprint() string {
	blob, _ := base64.StdEncoding.DecodeString(k.Data)
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// Line is the key as a line of authorized_keys.
func (k Key) Line() string {
	s := k.Type + " " + k.Data
	if k.Options != "" {
		s = k.Options + " " + s
	}
	if k.Comment != "" {
		s += " " + k.Comment
	}
	return s
}

// ShortType is ED25519, RSA, ECDSA, …
func (k Key) ShortType() string {
	switch {
	case strings.HasPrefix(k.Type, "sk-ssh-ed25519"):
		return "ED25519-SK"
	case strings.HasPrefix(k.Type, "sk-ecdsa"):
		return "ECDSA-SK"
	case k.Type == "ssh-ed25519":
		return "ED25519"
	case k.Type == "ssh-rsa":
		return "RSA"
	}
	return "ECDSA"
}

func keysPath(u User) string { return strings.TrimRight(u.Home, "/") + "/.ssh/authorized_keys" }

func (m *Manager) readKeys(ctx context.Context, u User) ([]string, error) {
	if u.Home == "" || !strings.HasPrefix(u.Home, "/") {
		return nil, fmt.Errorf("%s has no home", u.Name)
	}
	res, err := m.R.Query(ctx, "runuser", "-u", u.Name, "--", "sh", "-c", `[ -e "$1" ] || exit 0; exec cat -- "$1"`, "sh", keysPath(u))
	if err != nil {
		return nil, err
	}
	s := strings.TrimRight(res.Stdout, "\n")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}

// Keys lists the SSH keys in the user's authorized_keys.
func (m *Manager) Keys(ctx context.Context, u User) ([]Key, error) {
	lines, err := m.readKeys(ctx, u)
	if err != nil {
		return nil, err
	}
	var out []Key
	for _, l := range lines {
		if k, err := ParseKey(l); err == nil {
			out = append(out, k)
		}
	}
	return out, nil
}

// writeKeys replaces authorized_keys, as the user: ~/.ssh 700, the file 600.
func (m *Manager) writeKeys(ctx context.Context, u User, lines []string) error {
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	script := `set -e; umask 077; d="$1/.ssh"; mkdir -p -- "$d"; chmod 700 -- "$d"; ` +
		`t=$(mktemp "$d/.authorized_keys.XXXXXX"); cat > "$t"; chmod 600 -- "$t"; mv -f -- "$t" "$d/authorized_keys"`
	m.log("$ write %s (%d lines, as %s)", keysPath(u), len(lines), u.Name)
	_, err := m.R.ExecStdin(ctx, content, "runuser", "-u", u.Name, "--", "sh", "-c", script, "sh", strings.TrimRight(u.Home, "/"))
	return err
}

// AddKey appends a key unless it is there already.
func (m *Manager) AddKey(ctx context.Context, u User, line string) (Key, error) {
	k, err := ParseKey(line)
	if err != nil {
		return k, err
	}
	lines, err := m.readKeys(ctx, u)
	if err != nil {
		return k, err
	}
	for _, l := range lines {
		if x, err := ParseKey(l); err == nil && x.Fingerprint() == k.Fingerprint() {
			return k, fmt.Errorf("%s has this key already", u.Name)
		}
	}
	return k, m.writeKeys(ctx, u, append(lines, k.Line()))
}

// RemoveKey removes the key with this fingerprint. The last key of the
// person running tuimgmt is never removed.
func (m *Manager) RemoveKey(ctx context.Context, u User, fingerprint string) error {
	lines, err := m.readKeys(ctx, u)
	if err != nil {
		return err
	}
	var keep []string
	found, left := false, 0
	for _, l := range lines {
		k, err := ParseKey(l)
		switch {
		case err != nil:
			keep = append(keep, l) // comments, unknown lines stay
		case k.Fingerprint() == fingerprint:
			found = true
		default:
			keep = append(keep, l)
			left++
		}
	}
	if !found {
		return fmt.Errorf("%s has no key %s", u.Name, fingerprint)
	}
	if left == 0 {
		if err := guard(u, "remove the last SSH key of"); err != nil {
			return err
		}
	}
	return m.writeKeys(ctx, u, keep)
}
