// Package mariadb manages databases, users and grants on MariaDB or MySQL
// (see Flavor). It runs the client as root over the unix socket (no stored
// root password); SQL that carries a password goes in through stdin.
package mariadb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/sys"
)

// DB is a database with its size.
type DB struct {
	Name   string
	Size   int64
	Tables int
}

// User is an account.
type User struct{ Name, Host string }

func (u User) String() string { return u.Name + "@" + u.Host }

// Grant is the access of an account to one database.
type Grant struct {
	User, Host, DB string
	Access         string // all, read
	Raw            string // DB as MariaDB stores it: a pattern, _ escaped as \_
}

// Queries the screens read with (exported for tests).
const (
	QueryDatabases = "SELECT s.schema_name, COALESCE(SUM(t.data_length + t.index_length), 0), COUNT(t.table_name) " +
		"FROM information_schema.schemata s LEFT JOIN information_schema.tables t ON t.table_schema = s.schema_name " +
		"WHERE s.schema_name NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') " +
		"GROUP BY s.schema_name ORDER BY s.schema_name"
	QueryUsers = "SELECT User, Host FROM mysql.user WHERE is_role = 'N' AND User NOT IN " +
		"('', 'root', 'mysql', 'mariadb.sys', 'debian-sys-maint', 'healthcheck', 'PUBLIC') ORDER BY User, Host"
	QueryGrants = "SELECT User, Host, Db, IF(Insert_priv = 'Y', 'all', 'read') FROM mysql.db WHERE Select_priv = 'Y' ORDER BY Db, User"
)

var (
	nameRe   = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	hostRe   = regexp.MustCompile(`^[A-Za-z0-9.%_:-]{1,60}$`)
	secretRe = regexp.MustCompile(`IDENTIFIED BY '(?:[^'\\]|\\.)*'`)
	system   = []string{"mysql", "information_schema", "performance_schema", "sys", "root", "mariadb.sys", "debian-sys-maint",
		"mysql.sys", "mysql.session", "mysql.infoschema"}
)

// ValidName checks a database or user name.
func ValidName(kind, s string) error {
	if !nameRe.MatchString(s) {
		return fmt.Errorf("%s name: letters, digits and _, at most 64", kind)
	}
	if slices.Contains(system, s) {
		return fmt.Errorf("%q is a system name", s)
	}
	return nil
}

// ValidHost checks the host part of an account: localhost, %, an IP, 10.0.0.%.
func ValidHost(s string) error {
	if !hostRe.MatchString(s) {
		return errors.New("host: e.g. localhost, % or 10.0.0.%")
	}
	return nil
}

func str(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// pattern is a database name for GRANT and REVOKE, where an unescaped _
// stands for any character: my_shop would also give access to my1shop.
func pattern(db string) string { return strings.ReplaceAll(db, "_", `\_`) }

func account(u User) string { return str(u.Name) + "@" + str(u.Host) }

func (u User) validate() error {
	if err := ValidName("user", u.Name); err != nil {
		return err
	}
	return ValidHost(u.Host)
}

// Password makes a random password of 24 letters and digits.
func Password() string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 24)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			panic(err)
		}
		b[i] = chars[n.Int64()]
	}
	return string(b)
}

// NameFromDomain suggests a database name: shop.example.com → shop_example_com.
func NameFromDomain(d string) string {
	var b strings.Builder
	for _, r := range strings.TrimPrefix(strings.ToLower(d), "www.") {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	n := b.String()
	if n == "" || n[0] >= '0' && n[0] <= '9' {
		n = "db_" + n
	}
	if len(n) > 32 {
		n = n[:32]
	}
	return strings.TrimRight(n, "_")
}

// DatabaseURL is the URL apps get in .env.
func DatabaseURL(user, password, db string) string {
	return (&url.URL{Scheme: "mysql", User: url.UserPassword(user, password), Host: "localhost:3306", Path: "/" + db}).String()
}

// Manager runs the SQL.
type Manager struct {
	R       sys.Runner
	F       sys.Files
	Log     func(string)
	DumpDir string
	Flavor  *Flavor // nil: MariaDB
}

// NewManager keeps dumps in /var/backups/tuimgmt/db.
func NewManager(r sys.Runner, f sys.Files) *Manager {
	m := &Manager{R: r, F: f, DumpDir: "/var/backups/tuimgmt/db"}
	m.Flavor = Detect(f)
	return m
}

// Fl is the server's flavor (MariaDB when none is installed).
func (m *Manager) Fl() *Flavor {
	if m.Flavor == nil {
		return MariaDB
	}
	return m.Flavor
}

// Binary is MariaDB's server program; it is there when MariaDB is installed.
const Binary = "/usr/sbin/mariadbd"

// Installed tells whether MariaDB or MySQL is installed.
func (m *Manager) Installed() bool { return Detect(m.F) != nil }

// NewIfInstalled is NewManager when MariaDB is installed, nil otherwise
// (MariaDB is optional; a nil manager means "no MariaDB" everywhere).
func NewIfInstalled(r sys.Runner, f sys.Files) *Manager {
	if m := NewManager(r, f); m.Installed() {
		return m
	}
	return nil
}

func (m *Manager) log(s string) {
	if m.Log != nil {
		m.Log(s)
	}
}

func (m *Manager) query(ctx context.Context, sql string) ([][]string, error) {
	res, err := m.R.Query(ctx, m.Fl().Client, "--batch", "--skip-column-names", "-e", sql)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for line := range strings.SplitSeq(strings.TrimRight(res.Stdout, "\n"), "\n") {
		if line != "" {
			rows = append(rows, strings.Split(line, "\t"))
		}
	}
	return rows, nil
}

// exec runs statements; passwords are masked in the log.
func (m *Manager) exec(ctx context.Context, stmts ...string) error {
	sql := strings.Join(stmts, ";\n") + ";\n"
	m.log("$ " + m.Fl().Client + " <<< " + secretRe.ReplaceAllString(strings.ReplaceAll(strings.TrimSpace(sql), "\n", " "), "IDENTIFIED BY '***'"))
	_, err := m.R.ExecStdin(ctx, sql, m.Fl().Client, "--batch")
	return err
}

func (m *Manager) run(ctx context.Context, name string, args ...string) error {
	m.log("$ " + sys.CommandLine(name, args...))
	_, err := m.R.Exec(ctx, name, args...)
	return err
}

// Databases lists the databases that aren't MariaDB's own.
func (m *Manager) Databases(ctx context.Context) ([]DB, error) {
	rows, err := m.query(ctx, QueryDatabases)
	var out []DB
	for _, r := range rows {
		if len(r) < 3 {
			continue
		}
		size, _ := strconv.ParseInt(r[1], 10, 64)
		n, _ := strconv.Atoi(r[2])
		out = append(out, DB{Name: r[0], Size: size, Tables: n})
	}
	return out, err
}

// Users lists the accounts that aren't MariaDB's own.
func (m *Manager) Users(ctx context.Context) ([]User, error) {
	rows, err := m.query(ctx, m.Fl().QueryUsers)
	var out []User
	for _, r := range rows {
		if len(r) >= 2 {
			out = append(out, User{Name: r[0], Host: r[1]})
		}
	}
	return out, err
}

// Grants lists the database-level grants.
func (m *Manager) Grants(ctx context.Context) ([]Grant, error) {
	rows, err := m.query(ctx, QueryGrants)
	var out []Grant
	for _, r := range rows {
		if len(r) >= 4 {
			raw := strings.ReplaceAll(r[2], `\\`, `\`) // --batch doubles backslashes
			out = append(out, Grant{User: r[0], Host: r[1], DB: strings.ReplaceAll(raw, `\_`, "_"), Access: r[3], Raw: raw})
		}
	}
	return out, err
}

// CreateDB makes a utf8mb4 database.
func (m *Manager) CreateDB(ctx context.Context, name string) error {
	if err := ValidName("database", name); err != nil {
		return err
	}
	return m.exec(ctx, "CREATE DATABASE `"+name+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci")
}

// DropDB deletes a database with all its tables.
func (m *Manager) DropDB(ctx context.Context, name string) error {
	if err := ValidName("database", name); err != nil {
		return err
	}
	return m.exec(ctx, "DROP DATABASE IF EXISTS `"+name+"`")
}

// CreateUser makes an account with a password.
func (m *Manager) CreateUser(ctx context.Context, u User, password string) error {
	if err := u.validate(); err != nil {
		return err
	}
	if len(password) < 8 {
		return errors.New("password: at least 8 characters")
	}
	return m.exec(ctx, "CREATE USER "+account(u)+" IDENTIFIED BY "+str(password))
}

// SetPassword gives an account a new password.
func (m *Manager) SetPassword(ctx context.Context, u User, password string) error {
	if err := u.validate(); err != nil {
		return err
	}
	if len(password) < 8 {
		return errors.New("password: at least 8 characters")
	}
	return m.exec(ctx, "ALTER USER "+account(u)+" IDENTIFIED BY "+str(password))
}

// DropUser deletes an account.
func (m *Manager) DropUser(ctx context.Context, u User) error {
	if err := u.validate(); err != nil {
		return err
	}
	return m.exec(ctx, "DROP USER IF EXISTS "+account(u))
}

// Grant gives u all rights or read-only access on db (replacing what it had).
func (m *Manager) Grant(ctx context.Context, u User, db, access string) error {
	if err := u.validate(); err != nil {
		return err
	}
	if err := ValidName("database", db); err != nil {
		return err
	}
	privs := map[string]string{"all": "ALL PRIVILEGES", "read": "SELECT, SHOW VIEW"}[access]
	if privs == "" {
		return errors.New("access: all or read")
	}
	gs, err := m.Grants(ctx)
	if err != nil {
		return err
	}
	stmts := append(revokes(gs, u, db), "GRANT "+privs+" ON `"+pattern(db)+"`.* TO "+account(u))
	return m.exec(ctx, stmts...)
}

// revokes takes away what u has on db, however the grant was written
// (older versions of tuimgmt didn't escape the _).
func revokes(gs []Grant, u User, db string) []string {
	var out []string
	for _, g := range gs {
		if g.User == u.Name && g.Host == u.Host && g.DB == db && !strings.Contains(g.Raw, "`") {
			out = append(out, "REVOKE ALL PRIVILEGES ON `"+g.Raw+"`.* FROM "+account(u))
		}
	}
	return out
}

// FixGrants narrows grants whose unescaped _ also matches other databases
// to the database they are named after. The privileges stay as they are. It
// returns what it changed.
func (m *Manager) FixGrants(ctx context.Context) ([]Grant, error) {
	dbs, err := m.Databases(ctx)
	if err != nil {
		return nil, err
	}
	gs, err := m.Grants(ctx)
	if err != nil {
		return nil, err
	}
	var fixed []Grant
	var stmts []string
	for _, g := range gs {
		if !strings.Contains(g.Raw, "_") || g.Raw != g.DB || !nameRe.MatchString(g.DB) ||
			!slices.ContainsFunc(dbs, func(d DB) bool { return d.Name == g.DB }) {
			continue
		}
		where := " WHERE Db = " + str(g.Raw) + " AND User = " + str(g.User) + " AND Host = " + str(g.Host)
		if slices.ContainsFunc(gs, func(x Grant) bool { return x.User == g.User && x.Host == g.Host && x.Raw == pattern(g.DB) }) {
			stmts = append(stmts, "DELETE FROM mysql.db"+where) // the right one is there too
		} else {
			stmts = append(stmts, "UPDATE mysql.db SET Db = "+str(pattern(g.DB))+where)
		}
		fixed = append(fixed, g)
	}
	if len(stmts) == 0 {
		return nil, nil
	}
	return fixed, m.exec(ctx, append(stmts, "FLUSH PRIVILEGES")...)
}

// Revoke takes all rights on db away from u.
func (m *Manager) Revoke(ctx context.Context, u User, db string) error {
	if err := u.validate(); err != nil {
		return err
	}
	if err := ValidName("database", db); err != nil {
		return err
	}
	gs, err := m.Grants(ctx)
	if err != nil {
		return err
	}
	stmts := revokes(gs, u, db)
	if len(stmts) == 0 {
		return fmt.Errorf("%s has no access to %s", u, db)
	}
	return m.exec(ctx, stmts...)
}

// SetupForSite makes a database and a user of the same name with all
// rights on it, and returns the user's password.
func (m *Manager) SetupForSite(ctx context.Context, name string) (string, error) {
	dbs, err := m.Databases(ctx)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(dbs, func(d DB) bool { return d.Name == name }) {
		return "", fmt.Errorf("a database %s exists already", name)
	}
	pw := Password()
	u := User{Name: name, Host: "localhost"}
	if err := m.CreateDB(ctx, name); err != nil {
		return "", err
	}
	if err := m.CreateUser(ctx, u, pw); err != nil {
		return "", errors.Join(err, m.DropDB(ctx, name)) // empty, made just now
	}
	return pw, m.Grant(ctx, u, name, "all")
}

// Dump writes db to DumpDir/<db>-<time>.sql.gz and returns the file.
func (m *Manager) Dump(ctx context.Context, db string) (string, error) {
	if err := ValidName("database", db); err != nil {
		return "", err
	}
	if err := m.run(ctx, "install", "-d", "-m", "700", m.DumpDir); err != nil {
		return "", err
	}
	file := path.Join(m.DumpDir, db+"-"+time.Now().Format("20060102-150405")+".sql")
	if err := m.run(ctx, m.Fl().Dump, "--single-transaction", "--routines", "--triggers", "--events",
		"--result-file="+file, "--", db); err != nil {
		return "", err
	}
	if err := m.run(ctx, "gzip", "-f", file); err != nil {
		return "", err
	}
	m.log("dump written to " + file + ".gz")
	return file + ".gz", nil
}

// Dumps lists the dumps of db, oldest first.
func (m *Manager) Dumps(db string) []string {
	names, _ := m.F.ReadDir(m.DumpDir)
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, db+"-") && (strings.HasSuffix(n, ".sql.gz") || strings.HasSuffix(n, ".sql")) {
			out = append(out, path.Join(m.DumpDir, n))
		}
	}
	return out
}

// Import runs a .sql or .sql.gz file in db.
func (m *Manager) Import(ctx context.Context, db, file string) error {
	return m.importDump(ctx, db, file, "")
}

// ImportOwned is Import for a dump of another database (a site's backup
// restored into another site): the definers of its views, triggers,
// routines and events become db's own user (db@localhost, made with the
// site), and its ALTER DATABASE lines go to db. Without that they would
// run with the other database user's rights.
func (m *Manager) ImportOwned(ctx context.Context, db, file string) error {
	if err := ValidName("database", db); err != nil {
		return err
	}
	return m.importDump(ctx, db, file, OwnedFilter(db))
}

// OwnedFilter is the sed -E script of ImportOwned. It only touches lines
// that start a statement with a definer; rows are left alone (they start
// with INSERT INTO or, one per line in newer dumps, with a parenthesis;
// line breaks in values are escaped).
func OwnedFilter(db string) string {
	id := "`([^`]|``)*`"
	return "/^(\\/\\*!|CREATE |ALTER DATABASE )/{s/DEFINER=" + id + "@" + id + "/DEFINER=`" + db + "`@`localhost`/g;s/^ALTER DATABASE " + id + "/ALTER DATABASE `" + db + "`/}"
}

func (m *Manager) importDump(ctx context.Context, db, file, filter string) error {
	if err := ValidName("database", db); err != nil {
		return err
	}
	if !path.IsAbs(file) || strings.ContainsAny(file, "\n\x00") {
		return errors.New("file: an absolute path on this server")
	}
	if !m.F.Exists(file) {
		return fmt.Errorf("%s doesn't exist", file)
	}
	// the client without its own commands: a dump can't run a shell or write files
	client := strings.Join(append([]string{m.Fl().Client}, m.Fl().Safe...), " ")
	if filter != "" {
		switch {
		case strings.HasSuffix(file, ".sql.gz"):
			return m.run(ctx, "bash", "-c", `set -o pipefail; gunzip -c -- "$1" | sed -E -- "$3" | `+client+` "$2"`, "import", file, db, filter)
		case strings.HasSuffix(file, ".sql"):
			return m.run(ctx, "bash", "-c", `set -o pipefail; sed -E -- "$3" < "$1" | `+client+` "$2"`, "import", file, db, filter)
		}
		return errors.New("file: .sql or .sql.gz")
	}
	switch {
	case strings.HasSuffix(file, ".sql.gz"):
		return m.run(ctx, "bash", "-c", `set -o pipefail; gunzip -c -- "$1" | `+client+` "$2"`, "import", file, db)
	case strings.HasSuffix(file, ".sql"):
		return m.run(ctx, "bash", "-c", client+` "$2" < "$1"`, "import", file, db)
	}
	return errors.New("file: .sql or .sql.gz")
}
