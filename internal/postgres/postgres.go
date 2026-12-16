// Package postgres manages the optional PostgreSQL server: installing it
// from Debian's packages and a database with a role of its own per site.
// SQL runs as the postgres user through psql; SQL with a password goes on
// stdin, never on a command line. Each site database is closed to the other
// roles (REVOKE CONNECT FROM PUBLIC).
package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

// Marker exists once the postgresql package is installed.
const Marker = "/usr/lib/postgresql"

var reName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidName checks a database or role name (they go into SQL quoted, but
// only plain names are made).
func ValidName(s string) error {
	if !reName.MatchString(s) || s == "postgres" || strings.HasPrefix(s, "pg_") {
		return fmt.Errorf("name %q: lower-case letters, digits and _ (not postgres or pg_…)", s)
	}
	return nil
}

// DB is a database.
type DB struct {
	Name, Owner string
	Size        int64
}

// Manager runs psql.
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

// Installed tells whether PostgreSQL is installed.
func (m *Manager) Installed() bool { return m.F.Exists(Marker) }

// psql is the command line for psql as the postgres user (cwd /, which
// it can read).
func psql(args ...string) []string {
	return append([]string{"-u", "postgres", "--", "env", "-C", "/", "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "postgres"}, args...)
}

// exec runs SQL statements, given on stdin.
func (m *Manager) exec(ctx context.Context, logged, sql string) error {
	m.log("$ psql: %s", logged)
	_, err := m.R.ExecStdin(ctx, sql, "runuser", psql()...)
	return err
}

// query runs a read-only SQL statement (no secrets) and returns its rows.
func (m *Manager) query(ctx context.Context, sql string) ([][]string, error) {
	res, err := m.R.Query(ctx, "runuser", psql("-At", "-F", "\t", "-c", sql)...)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for l := range strings.SplitSeq(strings.TrimRight(res.Stdout, "\n"), "\n") {
		if l != "" {
			rows = append(rows, strings.Split(l, "\t"))
		}
	}
	return rows, nil
}

func ident(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func lit(s string) string   { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Install installs PostgreSQL and starts it. It listens on localhost only
// (Debian's default), and apps log in with a password over TCP.
func (m *Manager) Install(ctx context.Context) error {
	m.log("$ apt-get install -y postgresql")
	if _, err := m.R.Exec(ctx, "apt-get", "install", "-y", "-q", "postgresql"); err != nil {
		return err
	}
	m.log("$ systemctl enable --now postgresql")
	_, err := m.R.Exec(ctx, "systemctl", "enable", "--now", "postgresql")
	return err
}

// Version is the server's version, e.g. 17.6.
func (m *Manager) Version(ctx context.Context) string {
	rows, err := m.query(ctx, "SHOW server_version")
	if err != nil || len(rows) == 0 {
		return ""
	}
	return strings.Fields(rows[0][0])[0]
}

// Databases lists the databases but the system ones.
func (m *Manager) Databases(ctx context.Context) ([]DB, error) {
	rows, err := m.query(ctx, "SELECT datname, pg_get_userbyid(datdba), pg_database_size(oid) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres' ORDER BY 1")
	if err != nil {
		return nil, err
	}
	var out []DB
	for _, r := range rows {
		if len(r) < 3 {
			continue
		}
		n, _ := strconv.ParseInt(r[2], 10, 64)
		out = append(out, DB{Name: r[0], Owner: r[1], Size: n})
	}
	return out, nil
}

// SetupForSite makes a role and a database of the same name owned by it,
// that no other role may connect to, and returns the role's password.
func (m *Manager) SetupForSite(ctx context.Context, name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	rows, err := m.query(ctx, "SELECT 1 FROM pg_roles WHERE rolname = "+lit(name)+" UNION ALL SELECT 1 FROM pg_database WHERE datname = "+lit(name))
	if err != nil {
		return "", err
	}
	if len(rows) > 0 {
		return "", fmt.Errorf("a PostgreSQL role or database %s exists already", name)
	}
	pw := mariadb.Password()
	n := ident(name)
	sql := "CREATE ROLE " + n + " LOGIN PASSWORD " + lit(pw) + ";\n" +
		"CREATE DATABASE " + n + " OWNER " + n + ";\n" +
		"REVOKE ALL ON DATABASE " + n + " FROM PUBLIC;\n"
	return pw, m.exec(ctx, "CREATE ROLE "+name+" LOGIN PASSWORD '…'; CREATE DATABASE "+name+" OWNER "+name+"; REVOKE ALL ON DATABASE "+name+" FROM PUBLIC", sql)
}

// DropForSite drops the database (closing its connections) and its role.
func (m *Manager) DropForSite(ctx context.Context, name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	n := ident(name)
	sql := "DROP DATABASE IF EXISTS " + n + " WITH (FORCE);\nDROP ROLE IF EXISTS " + n + ";\n"
	return m.exec(ctx, strings.ReplaceAll(strings.TrimSpace(sql), "\n", " "), sql)
}

// DatabaseURL is the URL apps get in .env.
func DatabaseURL(user, password, db string) string {
	return (&url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: "127.0.0.1:5432", Path: "/" + db}).String()
}

// DumpScript writes a gzipped dump of database $1 to $2 (bash; for backups).
// Without owners and grants: a restore makes everything as the site's role.
const DumpScript = `set -o pipefail; umask 077; runuser -u postgres -- env -C / pg_dump --no-owner --no-privileges --clean --if-exists -- "$1" | gzip > "$2"`

// Restore loads a dump made with DumpScript (.sql.gz or .sql) into db, as
// db's own role, so its tables keep belonging to it.
func (m *Manager) Restore(ctx context.Context, db, file string) error {
	if err := ValidName(db); err != nil {
		return err
	}
	if !path.IsAbs(file) || strings.ContainsAny(file, "\n\x00") {
		return errors.New("file: an absolute path on this server")
	}
	if !m.F.Exists(file) {
		return fmt.Errorf("%s doesn't exist", file)
	}
	cat := "cat"
	switch {
	case strings.HasSuffix(file, ".sql.gz"):
		cat = "gunzip -c"
	case !strings.HasSuffix(file, ".sql"):
		return errors.New("file: .sql or .sql.gz")
	}
	// Not as postgres with SET ROLE: the dump's own functions (a CHECK
	// constraint, say) run while its rows are loaded, and RESET ROLE would
	// make them superuser. This login can only become the site's role.
	tmp, pw := "tuimgmt_restore_"+strconv.FormatInt(time.Now().UnixNano(), 36), mariadb.Password()
	if err := m.exec(ctx, "CREATE ROLE "+tmp+" LOGIN PASSWORD '…' IN ROLE "+db,
		"CREATE ROLE "+ident(tmp)+" LOGIN NOSUPERUSER PASSWORD "+lit(pw)+" VALID UNTIL "+lit(time.Now().Add(24*time.Hour).UTC().Format("2006-01-02 15:04:05+00"))+" IN ROLE "+ident(db)+";\n"); err != nil {
		return err
	}
	m.log("$ psql %s < %s (as role %s)", db, file, db)
	_, err := m.R.ExecStdin(ctx, pw+"\n", "bash", "-c", `set -o pipefail; IFS= read -r PGPASSWORD; export PGPASSWORD; { printf 'SET ROLE "%s";\n' "$2"; `+cat+` -- "$1"; } | runuser -u nobody -- env -C / psql -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$3" -d "$2" >/dev/null`,
		"restore", file, db, tmp)
	drop := "REASSIGN OWNED BY " + ident(tmp) + " TO " + ident(db) + "; DROP OWNED BY " + ident(tmp) + "; DROP ROLE " + ident(tmp) + ";"
	return errors.Join(err, m.exec(context.WithoutCancel(ctx), drop, "\\connect "+ident(db)+"\n"+drop+"\n"))
}
