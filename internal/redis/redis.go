// Package redis manages the optional Redis server: installing it from
// Debian's packages and an ACL user per site that may only use the keys
// (and channels) starting with "<name>:". The default user, which needs no
// password, is turned off; tuimgmt administers it as the user "tuimgmt",
// whose password is in a root-only file and reaches redis-cli through the
// environment, never the command line. tuimgmt writes the whole ACL file
// (password hashes only) and makes Redis load it.
//
// On a server moved from RunCloud the default user stays on ("shared")
// until every app has its own user; its line in the ACL file says so.
package redis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

const (
	Binary   = "/usr/bin/redis-server"
	Conf     = "/etc/redis/redis.conf"
	Include  = "/etc/redis/tuimgmt.conf"
	ACLFile  = "/etc/redis/users.acl"
	PassFile = "/etc/tuimgmt/redis.pass"
	Admin    = "tuimgmt"
	Service  = "redis-server"
)

var reName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidName checks a site user's name.
func ValidName(s string) error {
	if !reName.MatchString(s) || s == Admin || s == "default" {
		return fmt.Errorf("name %q: lower-case letters, digits and _", s)
	}
	return nil
}

// User is a site's ACL user.
type User struct {
	Name string
	Hash string // sha256 of the password, hex
}

// Prefix is what the user's keys and channels start with.
func (u User) Prefix() string { return u.Name + ":" }

// hidden are commands that list the names of all keys or channels, also
// other sites' (ACL key patterns don't filter them); -@dangerous covers
// KEYS, FLUSHDB, CONFIG, MONITOR, CLIENT, INFO and the like. Functions and
// cached scripts have no owner in Redis: a site could replace another's
// function, which then runs with the rights of whoever calls it.
const hidden = "-function -script|flush -script|kill -scan -randomkey -dbsize -pubsub|channels -pubsub|numsub -pubsub|shardchannels -pubsub|shardnumsub"

func (u User) line() string {
	p := u.Prefix()
	return fmt.Sprintf("user %s on #%s resetchannels ~%s* &%s* +@all -@dangerous %s", u.Name, u.Hash, p, p, hidden)
}

// Manager runs redis-cli.
type Manager struct {
	R   sys.Runner
	F   sys.Files
	Log func(string)
}

// NewManager uses the Debian paths.
func NewManager(r sys.Runner, f sys.Files) *Manager { return &Manager{R: r, F: f} }

func (m *Manager) log(f string, a ...any) {
	if m.Log != nil {
		m.Log(fmt.Sprintf(f, a...))
	}
}

// Installed tells whether Redis is installed.
func (m *Manager) Installed() bool { return m.F.Exists(Binary) }

func hash(pw string) string {
	h := sha256.Sum256([]byte(pw))
	return hex.EncodeToString(h[:])
}

// cliScript runs redis-cli as the admin user with the arguments after it.
const cliScript = `REDISCLI_AUTH=$(cat ` + PassFile + `) exec redis-cli --no-auth-warning --user ` + Admin + ` "$@"`

// cli runs a redis-cli command as the admin.
func (m *Manager) cli(ctx context.Context, query bool, args ...string) (string, error) {
	full := append([]string{"-c", cliScript, "redis-cli"}, args...)
	if query {
		res, err := m.R.Query(ctx, "sh", full...)
		return res.Stdout, err
	}
	m.log("$ redis-cli %s", strings.Join(args, " "))
	res, err := m.R.Exec(ctx, "sh", full...)
	return res.Stdout, err
}

// Users lists the site users in the ACL file.
func (m *Manager) Users() ([]User, error) {
	b, err := m.F.ReadFile(ACLFile)
	if err != nil {
		return nil, err
	}
	return parseACL(string(b)), nil
}

func parseACL(s string) []User {
	var out []User
	for l := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || f[0] != "user" || f[1] == Admin || f[1] == "default" || !strings.HasPrefix(f[3], "#") {
			continue
		}
		out = append(out, User{Name: f[1], Hash: strings.TrimPrefix(f[3], "#")})
	}
	return out
}

const defaultOff = "user default off"

// defaultLine is the ACL file's line of the default user: "off", or what
// lets apps in without a site's user (Shared).
func (m *Manager) defaultLine() string {
	b, _ := m.F.ReadFile(ACLFile)
	for l := range strings.SplitSeq(string(b), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "user default on ") {
			return l
		}
	}
	return defaultOff
}

// sharedLine lets the default user do what it may without an ACL file:
// everything, with redis.conf's requirepass if it has one (Redis ignores
// requirepass once there is an ACL file).
func (m *Manager) sharedLine() string {
	auth := "nopass"
	b, _ := m.F.ReadFile(Conf)
	for l := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 || !strings.EqualFold(f[0], "requirepass") {
			continue
		}
		pw := f[1]
		if len(pw) >= 2 && (pw[0] == '"' || pw[0] == '\'') && pw[len(pw)-1] == pw[0] {
			pw = pw[1 : len(pw)-1]
		}
		if auth = "nopass"; pw != "" {
			auth = "#" + hash(pw)
		}
	}
	return "user default on " + auth + " ~* &* +@all"
}

// Shared tells whether apps get in without a site's user.
func (m *Manager) Shared() bool { return m.defaultLine() != defaultOff }

// SetShared turns the access without a site's user on or off.
func (m *Manager) SetShared(ctx context.Context, on bool) error {
	users, err := m.Users()
	if err != nil {
		return fmt.Errorf("redis isn't set up by tuimgmt (%w)", err)
	}
	if on == m.Shared() {
		return nil
	}
	line := defaultOff
	if on {
		line = m.sharedLine()
	}
	if _, err := m.writeACL(ctx, line, users, true); err != nil || on {
		return err
	}
	// Turning a user off leaves its open connections as they are.
	_, err = m.cli(ctx, false, "CLIENT", "KILL", "USER", "default")
	return err
}

// RenderACL is the ACL file: the default user's line, the admin, the site users.
func RenderACL(defaultLine, adminHash string, users []User) string {
	var b strings.Builder
	b.WriteString(defaultLine + "\n")
	fmt.Fprintf(&b, "user %s on #%s ~* &* +@all\n", Admin, adminHash)
	slices.SortFunc(users, func(a, b User) int { return strings.Compare(a.Name, b.Name) })
	for _, u := range users {
		b.WriteString(u.line() + "\n")
	}
	return b.String()
}

// writeACL writes the file (root:redis, 640) and makes Redis load it.
func (m *Manager) writeACL(ctx context.Context, defaultLine string, users []User, load bool) (bool, error) {
	pw, err := m.F.ReadFile(PassFile)
	if err != nil {
		return false, err
	}
	changed, err := m.F.WriteFile(ACLFile, []byte(RenderACL(defaultLine, hash(strings.TrimSpace(string(pw))), users)), 0o640)
	if err != nil {
		return false, err
	}
	return changed, m.ownAndLoad(ctx, load)
}

// Refresh writes the ACL file again with the current rules (after an
// update of tuimgmt) and loads it if it changed.
func (m *Manager) Refresh(ctx context.Context) (bool, error) {
	users, err := m.Users()
	if err != nil {
		return false, err
	}
	pw, err := m.F.ReadFile(PassFile)
	if err != nil {
		return false, err
	}
	if old, _ := m.F.ReadFile(ACLFile); string(old) == RenderACL(m.defaultLine(), hash(strings.TrimSpace(string(pw))), users) {
		return false, nil
	}
	return m.writeACL(ctx, m.defaultLine(), users, true)
}

func (m *Manager) ownAndLoad(ctx context.Context, load bool) error {
	m.log("$ chown root:redis %s", ACLFile)
	if _, err := m.R.Exec(ctx, "chown", "root:redis", ACLFile); err != nil {
		return err
	}
	if !load {
		return nil
	}
	_, err := m.cli(ctx, false, "ACL", "LOAD")
	return err
}

// Install installs Redis, turns the passwordless default user off and
// restarts it with tuimgmt's ACL file. Site users already in it stay, and
// so does the default user if it is on (Shared). keepShared leaves it on in
// a Redis that apps use already and tuimgmt sets up for the first time.
func (m *Manager) Install(ctx context.Context, keepShared bool) error {
	def := m.defaultLine()
	if keepShared && m.Installed() && !m.F.Exists(ACLFile) {
		def = m.sharedLine()
	}
	if !m.Installed() {
		m.log("$ apt-get install -y redis-server")
		if _, err := m.R.Exec(ctx, "apt-get", "install", "-y", "-q", "redis-server"); err != nil {
			return err
		}
	}
	if !m.F.Exists(PassFile) {
		if _, err := m.F.WriteFile(PassFile, []byte(mariadb.Password()+"\n"), 0o600); err != nil {
			return err
		}
	}
	users, _ := m.Users()
	if _, err := m.writeACL(ctx, def, users, false); err != nil {
		return err
	}
	if _, err := m.F.WriteFile(Include, []byte("# written by tuimgmt\naclfile "+ACLFile+"\n"), 0o644); err != nil {
		return err
	}
	conf, err := m.F.ReadFile(Conf)
	if err != nil {
		return err
	}
	line := "include " + Include
	if !slices.Contains(strings.Split(string(conf), "\n"), line) {
		if _, err := m.F.WriteFile(Conf, append(conf, []byte("\n# tuimgmt: ACL users\n"+line+"\n")...), 0o640); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{"enable", Service}, {"restart", Service}} {
		m.log("$ systemctl %s", strings.Join(args, " "))
		if _, err := m.R.Exec(ctx, "systemctl", args...); err != nil {
			return err
		}
	}
	_, err = m.cli(ctx, false, "PING")
	return err
}

// Version is the server's version.
func (m *Manager) Version(ctx context.Context) string {
	out, err := m.cli(ctx, true, "INFO", "server")
	if err != nil {
		return ""
	}
	for l := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "redis_version:"); ok {
			return v
		}
	}
	return ""
}

// Memory is used_memory_human.
func (m *Manager) Memory(ctx context.Context) string {
	out, err := m.cli(ctx, true, "INFO", "memory")
	if err != nil {
		return ""
	}
	for l := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "used_memory_human:"); ok {
			return v
		}
	}
	return ""
}

// SetupForSite adds a user for a site and returns its password.
func (m *Manager) SetupForSite(ctx context.Context, name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	users, err := m.Users()
	if err != nil {
		return "", fmt.Errorf("redis isn't set up by tuimgmt (%w)", err)
	}
	if slices.ContainsFunc(users, func(u User) bool { return u.Name == name }) {
		return "", fmt.Errorf("a Redis user %s exists already", name)
	}
	pw := mariadb.Password()
	_, err = m.writeACL(ctx, m.defaultLine(), append(users, User{Name: name, Hash: hash(pw)}), true)
	return pw, err
}

// DropForSite removes the user and deletes its keys.
func (m *Manager) DropForSite(ctx context.Context, name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	users, err := m.Users()
	if err != nil {
		return err
	}
	users = slices.DeleteFunc(users, func(u User) bool { return u.Name == name })
	if _, err := m.writeACL(ctx, m.defaultLine(), users, true); err != nil {
		return err
	}
	m.log("$ redis-cli --scan --pattern '%s:*' | redis-cli unlink", name)
	_, err = m.R.Exec(ctx, "sh", "-c", `export REDISCLI_AUTH=$(cat `+PassFile+`); redis-cli --no-auth-warning --user `+Admin+` --scan --pattern "$1:*" | xargs -r -d '\n' -n 500 redis-cli --no-auth-warning --user `+Admin+` unlink >/dev/null`, "redis", name)
	return err
}

// URL is the REDIS_URL apps get in .env.
func URL(name, password string) string {
	return (&url.URL{Scheme: "redis", User: url.UserPassword(name, password), Host: "127.0.0.1:6379", Path: "/0"}).String()
}
