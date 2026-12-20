package runcloud

import (
	"context"
	"strings"
	"testing"

	"tuimgmt/internal/bootstrap"
	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sys"
)

// mysqlFiles is a server with MySQL instead of MariaDB.
func mysqlFiles(t *testing.T) sys.Files {
	t.Helper()
	f := sys.NewRealFiles(t.TempDir(), t.TempDir())
	if _, err := f.WriteFile(mariadb.MySQL.Server, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// On MySQL the account is copied with the mysql client; the hash is asked
// for as hex (caching_sha2_password hashes hold unprintable bytes) and only
// goes through stdin.
func TestLocalDBUserMySQL(t *testing.T) {
	const hash = "0x24412430303524AB01FF"
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	r.On(sys.CommandLine("mysql", "--batch", "-N", "-e", "SELECT Host FROM mysql.user WHERE User = 'shop'"), sys.Result{Stdout: "%\n"})
	r.On(sys.CommandLine("mysql", "--batch", "-N", "--raw", "-e", "SET SESSION print_identified_with_as_hex = ON; SHOW CREATE USER 'shop'@'%'"),
		sys.Result{Stdout: "CREATE USER `shop`@`%` IDENTIFIED WITH 'caching_sha2_password' AS " + hash + " REQUIRE NONE PASSWORD EXPIRE DEFAULT ACCOUNT UNLOCK\n"})
	r.On(sys.CommandLine("mysql", "--batch", "-N", "--raw", "-e", "SHOW GRANTS FOR 'shop'@'%'"),
		sys.Result{Stdout: "GRANT USAGE ON *.* TO `shop`@`%`\nGRANT ALL PRIVILEGES ON `shop`.* TO `shop`@`%`\n"})
	c := &Copier{R: r, F: mysqlFiles(t)}
	a := App{Env: map[string]string{"DB_USERNAME": "shop", "DB_DATABASE": "shop", "DB_HOST": "localhost"}}
	if err := c.LocalDBUser(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.Calls(), "\n")
	if strings.Contains(calls, "mariadb") || strings.Contains(calls, hash) {
		t.Errorf("mariadb called or the hash in argv:\n%s", calls)
	}
	want := "CREATE USER `shop`@`localhost` IDENTIFIED WITH 'caching_sha2_password' AS " + hash + " REQUIRE NONE PASSWORD EXPIRE DEFAULT ACCOUNT UNLOCK;\n" +
		"GRANT USAGE ON *.* TO `shop`@`localhost`;\n" +
		"GRANT ALL PRIVILEGES ON `shop`.* TO `shop`@`localhost`;\n"
	if in := r.Stdins(); len(in) != 1 || in[0] != want {
		t.Errorf("SQL:\n%q\nwant\n%q", in, want)
	}
	if !c.LocalUserMade {
		t.Error("LocalUserMade not set")
	}
}

// Without a CREATE USER line nothing is run (grants alone would fail or,
// on old servers, make an account without a password).
func TestLocalDBUserNoCreate(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{})
	r.On(sys.CommandLine("mysql", "--batch", "-N", "-e", "SELECT Host FROM mysql.user WHERE User = 'shop'"), sys.Result{Stdout: "%\n"})
	c := &Copier{R: r, F: mysqlFiles(t)}
	a := App{Env: map[string]string{"DB_USERNAME": "shop", "DB_HOST": "localhost"}}
	if err := c.LocalDBUser(context.Background(), a); err == nil || len(r.Stdins()) != 0 {
		t.Errorf("err %v, stdins %q", err, r.Stdins())
	}
}

// A server with MySQL is set up with MySQL, whatever the options said; one
// with MariaDB never gets the MySQL option.
func TestOptionsKeepFlavor(t *testing.T) {
	im := &Importer{F: mysqlFiles(t), Options: bootstrap.Options{MariaDB: true}}
	if o := im.options(true); !o.MariaDB || !o.MySQL || o.DBFlavor() != mariadb.MySQL || !o.Staged {
		t.Errorf("MySQL server: %+v", o)
	}
	f := sys.NewRealFiles(t.TempDir(), t.TempDir())
	if _, err := f.WriteFile(mariadb.MariaDB.Server, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	im = &Importer{F: f, Options: bootstrap.Options{MariaDB: true, MySQL: true}}
	if o := im.options(false); o.MySQL || o.DBFlavor() != mariadb.MariaDB {
		t.Errorf("MariaDB server: %+v", o)
	}
	if dbFlavor(nil) != mariadb.MariaDB || dbFlavor(im.F) != mariadb.MariaDB || dbFlavor(mysqlFiles(t)) != mariadb.MySQL {
		t.Error("dbFlavor")
	}
	if !strings.Contains(strings.Join(asideFiles, " "), "/etc/mysql/mysql.conf.d/99-server.cnf") {
		t.Errorf("asideFiles: %v", asideFiles)
	}
}
