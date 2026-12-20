package mariadb

import (
	"slices"

	"tuimgmt/internal/sys"
)

// Flavor is the database server: MariaDB or MySQL (Ubuntu's mysql-server).
// A server has one of them; they conflict as packages and share port 3306.
// The SQL tuimgmt runs is the same for both; the programs, the service,
// the configuration folder and a few client options differ.
type Flavor struct {
	Name       string   // shown: MariaDB, MySQL
	Key        string   // in commands: mariadb, mysql
	Server     string   // the server program; there when it is installed
	Client     string   // the command-line client
	Dump       string   // the dump program
	Service    string   // the systemd unit, without .service
	ConfPath   string   // tuimgmt's server settings
	Packages   []string // installed with it
	Safe       []string // client options that turn off its own commands (shell, files, source)
	TimeLimit  string   // limits the read-only console's statements to 30 s
	QueryUsers string   // the accounts that aren't the server's own
	UbuntuOnly bool     // Debian has no packages of it
}

// QueryUsersMySQL is QueryUsers for MySQL, which has no is_role column; its
// own accounts are called mysql.*.
const QueryUsersMySQL = "SELECT User, Host FROM mysql.user WHERE User NOT LIKE 'mysql.%' AND User NOT IN " +
	"('', 'root', 'debian-sys-maint') ORDER BY User, Host"

var (
	MariaDB = &Flavor{
		Name: "MariaDB", Key: "mariadb", Server: Binary, Client: "mariadb", Dump: "mariadb-dump", Service: "mariadb",
		ConfPath: "/etc/mysql/mariadb.conf.d/99-tuimgmt.cnf", Packages: []string{"mariadb-server", "mariadb-client"},
		Safe: []string{"--sandbox"}, TimeLimit: "SET SESSION max_statement_time=30", QueryUsers: QueryUsers,
	}
	// MySQL's client takes --commands=OFF since 8.0.43/8.4.6 (both Ubuntu
	// LTS releases have newer ones); only delimiter, use and charset stay.
	MySQL = &Flavor{
		Name: "MySQL", Key: "mysql", Server: "/usr/sbin/mysqld", Client: "mysql", Dump: "mysqldump", Service: "mysql",
		ConfPath: "/etc/mysql/mysql.conf.d/99-tuimgmt.cnf", Packages: []string{"mysql-server", "mysql-client"},
		Safe: []string{"--commands=OFF"}, TimeLimit: "SET SESSION max_execution_time=30000", QueryUsers: QueryUsersMySQL,
		UbuntuOnly: true,
	}
	Flavors = []*Flavor{MariaDB, MySQL}
)

// FlavorByKey finds mariadb or mysql.
func FlavorByKey(k string) *Flavor {
	i := slices.IndexFunc(Flavors, func(f *Flavor) bool { return f.Key == k })
	if i < 0 {
		return nil
	}
	return Flavors[i]
}

// Detect tells which server is installed, nil for none. MariaDB first: its
// packages may add a mysqld link.
func Detect(f sys.Files) *Flavor {
	if f == nil {
		return nil
	}
	for _, fl := range Flavors {
		if f.Exists(fl.Server) {
			return fl
		}
	}
	return nil
}

// Conf is the content of ConfPath: localhost only, utf8mb4.
func (fl *Flavor) Conf(header string) string {
	s := header + "\n[mysqld]\nbind-address         = 127.0.0.1\n"
	if fl == MySQL {
		s += "mysqlx-bind-address  = 127.0.0.1\n"
	}
	return s + "character-set-server = utf8mb4\ncollation-server     = utf8mb4_unicode_ci\n"
}
