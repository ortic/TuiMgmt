package mariadb

import (
	"context"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestDetect(t *testing.T) {
	root := t.TempDir()
	f := sys.NewRealFiles(root, "")
	if Detect(f) != nil || NewIfInstalled(&sys.FakeRunner{}, f) != nil {
		t.Fatal("nothing is installed")
	}
	f.WriteFile(MySQL.Server, nil, 0o755)
	if Detect(f) != MySQL || NewManager(nil, f).Fl() != MySQL {
		t.Fatal("mysqld alone is MySQL")
	}
	f.WriteFile(MariaDB.Server, nil, 0o755) // MariaDB with a mysqld link
	if Detect(f) != MariaDB {
		t.Fatal("mariadbd is MariaDB")
	}
	if FlavorByKey("mysql") != MySQL || FlavorByKey("pg") != nil {
		t.Fatal("FlavorByKey")
	}
	if c := MySQL.Conf("# h\n"); !strings.Contains(c, "mysqlx-bind-address  = 127.0.0.1") || strings.Contains(MariaDB.Conf(""), "mysqlx") {
		t.Fatal(c)
	}
}

func TestMySQLManager(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	root := t.TempDir()
	files := sys.NewRealFiles(root, "")
	files.WriteFile(MySQL.Server, nil, 0o755)
	files.WriteFile("/dumps/shop-1.sql.gz", nil, 0o600)
	f.On(sys.CommandLine("mysql", "--batch", "--skip-column-names", "-e", QueryUsersMySQL), sys.Result{Stdout: "shop\tlocalhost\n"})
	m := NewManager(f, files)
	m.DumpDir = "/dumps"
	ctx := context.Background()
	if us, err := m.Users(ctx); err != nil || len(us) != 1 {
		t.Fatal(us, err)
	}
	if err := m.CreateUser(ctx, User{"shop", "localhost"}, "password1"); err != nil {
		t.Fatal(err)
	}
	m.Dump(ctx, "shop")
	if err := m.Import(ctx, "shop", "/dumps/shop-1.sql.gz"); err != nil {
		t.Fatal(err)
	}
	m.Console(ctx, "shop", "select 1", false)
	calls := strings.Join(f.Calls(), "\n")
	for _, want := range []string{"mysql --batch", "mysqldump --single-transaction", "| mysql --commands=OFF \"$2\"", "mysql --commands=OFF --table --show-warnings --database=shop"} {
		if !strings.Contains(calls, want) {
			t.Errorf("lacks %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "mariadb") || strings.Contains(calls, "--sandbox") {
		t.Errorf("MariaDB's programs or options on MySQL:\n%s", calls)
	}
	if in := f.Stdins(); !strings.HasPrefix(in[len(in)-1], "SET SESSION max_execution_time=30000;\n") {
		t.Errorf("time limit: %q", in[len(in)-1])
	}
	if strings.Contains(strings.Join(f.Calls(), ""), "password1") {
		t.Fatal("password on the command line")
	}
}

func TestMaskSQLMySQL(t *testing.T) {
	for _, sql := range []string{
		"CREATE USER 'a'@'%' IDENTIFIED WITH caching_sha2_password BY 'secret'",
		"ALTER USER a IDENTIFIED WITH mysql_native_password BY 'secret'",
		"SET PASSWORD FOR 'a'@'localhost' = 'secret'",
		"set password = 'secret'",
	} {
		if got := MaskSQL(sql); strings.Contains(got, "secret") || !strings.Contains(got, "'***'") {
			t.Errorf("%s → %s", sql, got)
		}
	}
}
