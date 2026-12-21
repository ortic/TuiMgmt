package mariadb

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestNames(t *testing.T) {
	if n := NameFromDomain("www.Shop-1.example.com"); n != "shop_1_example_com" {
		t.Fatal(n)
	}
	if n := NameFromDomain("9.ch"); n != "db_9_ch" {
		t.Fatal(n)
	}
	for _, bad := range []string{"a-b", "a`b", "mysql", "", strings.Repeat("a", 65)} {
		if ValidName("database", bad) == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	if ValidHost("10.0.0.%") != nil || ValidHost("x'y") == nil {
		t.Fatal("host")
	}
	if p := Password(); len(p) != 24 || p == Password() {
		t.Fatal(p)
	}
	if u := DatabaseURL("shop", "pw", "shop"); u != "mysql://shop:pw@localhost:3306/shop" {
		t.Fatal(u)
	}
	if s := str(`a'b\c`); s != `'a\'b\\c'` {
		t.Fatal(s)
	}
}

func TestManager(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	q := func(sql, out string) {
		f.On(sys.CommandLine("mariadb", "--batch", "--skip-column-names", "-e", sql), sys.Result{Stdout: out})
	}
	q(QueryDatabases, "shop\t49152\t3\nblog\t0\t0\n")
	q(QueryUsers, "shop\tlocalhost\nreport\t%\n")
	q(QueryGrants, "shop\tlocalhost\tshop\tall\nreport\t%\tshop\\_x\tread\n")
	root := t.TempDir()
	var logs []string
	m := &Manager{R: f, F: sys.NewRealFiles(root, ""), DumpDir: "/dumps", Log: func(s string) { logs = append(logs, s) }}
	ctx := context.Background()

	dbs, _ := m.Databases(ctx)
	us, _ := m.Users(ctx)
	gs, _ := m.Grants(ctx)
	if len(dbs) != 2 || dbs[0].Size != 49152 || dbs[0].Tables != 3 || len(us) != 2 || us[1].Host != "%" || gs[1].DB != "shop_x" || gs[1].Access != "read" {
		t.Fatalf("%v %v %v", dbs, us, gs)
	}

	if _, err := m.SetupForSite(ctx, "shop"); err == nil {
		t.Fatal("existing db must fail")
	}
	pw, err := m.SetupForSite(ctx, "blog_ch")
	if err != nil {
		t.Fatal(err)
	}
	in := strings.Join(f.Stdins(), "")
	for _, want := range []string{"CREATE DATABASE `blog_ch` CHARACTER SET utf8mb4", "CREATE USER 'blog_ch'@'localhost' IDENTIFIED BY '" + pw + "'",
		"GRANT ALL PRIVILEGES ON `blog\\_ch`.* TO 'blog_ch'@'localhost'"} {
		if !strings.Contains(in, want) {
			t.Errorf("stdin lacks %q:\n%s", want, in)
		}
	}
	if strings.Contains(strings.Join(logs, "\n"), pw) || strings.Contains(strings.Join(f.Calls(), "\n"), pw) {
		t.Fatal("password leaked into the log or the command line")
	}

	// Changing access revokes first.
	if err := m.Grant(ctx, User{"shop", "localhost"}, "shop", "read"); err != nil {
		t.Fatal(err)
	}
	if last := f.Stdins()[len(f.Stdins())-1]; !strings.Contains(last, "REVOKE ALL PRIVILEGES ON `shop`.* FROM 'shop'@'localhost';\nGRANT SELECT, SHOW VIEW") {
		t.Fatal(last)
	}
	if err := m.CreateUser(ctx, User{"x", "localhost"}, "short"); err == nil {
		t.Fatal("short password")
	}

	file, err := m.Dump(ctx, "shop")
	if err != nil || !strings.HasPrefix(file, "/dumps/shop-") || !strings.HasSuffix(file, ".sql.gz") {
		t.Fatal(file, err)
	}
	os.MkdirAll(filepath.Join(root, "dumps"), 0o700)
	os.WriteFile(filepath.Join(root, "dumps/shop-1.sql.gz"), nil, 0o600)
	if d := m.Dumps("shop"); len(d) != 1 {
		t.Fatal(d)
	}
	if err := m.Import(ctx, "shop", "/dumps/shop-1.sql.gz"); err != nil {
		t.Fatal(err)
	}
	if err := m.Import(ctx, "shop", "/dumps/none.sql"); err == nil {
		t.Fatal("missing file")
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "mariadb-dump --single-transaction --routines --triggers --events --result-file=/dumps/shop-") ||
		!strings.Contains(calls, "gunzip -c") {
		t.Fatal(calls)
	}
}

func TestGrantPatterns(t *testing.T) {
	f := &sys.FakeRunner{}
	f.Default(sys.Result{})
	m := &Manager{R: f}
	gs := []Grant{{User: "a", Host: "localhost", DB: "my_shop", Raw: "my_shop"}, {User: "a", Host: "localhost", DB: "my_shop", Raw: `my\_shop`},
		{User: "b", Host: "localhost", DB: "my_shop", Raw: "my_shop"}}
	got := strings.Join(revokes(gs, User{Name: "a", Host: "localhost"}, "my_shop"), ";")
	if got != "REVOKE ALL PRIVILEGES ON `my_shop`.* FROM 'a'@'localhost';REVOKE ALL PRIVILEGES ON `my\\_shop`.* FROM 'a'@'localhost'" {
		t.Error(got)
	}
	if fixed, err := m.FixGrants(context.Background()); err != nil || fixed != nil || len(f.Stdins()) != 0 {
		t.Errorf("nothing to fix: %v %v", fixed, err)
	}
}

func TestOwnedFilter(t *testing.T) {
	if _, err := exec.LookPath("sed"); err != nil {
		t.Skip("no sed")
	}
	dump := "/*!50003 CREATE*/ /*!50017 DEFINER=`shop_ch`@`localhost`*/ /*!50003 TRIGGER t_bi BEFORE INSERT ON t FOR EACH ROW SET NEW.v = 'x' */;;\n" +
		"/*!50013 DEFINER=`we``ird`@`%` SQL SECURITY DEFINER */\n" +
		"CREATE DEFINER=`shop_ch`@`localhost` PROCEDURE `p`()\n" +
		"ALTER DATABASE `shop_ch` CHARACTER SET utf8mb4 COLLATE utf8mb4_uca1400_ai_ci ;\n" +
		"INSERT INTO `t` VALUES (1,'DEFINER=`shop_ch`@`localhost`');\n" +
		"INSERT INTO `t` VALUES\n(1,'DEFINER=`shop_ch`@`localhost`'),\n(2,'x');\n"
	cmd := exec.Command("sed", "-E", "--", OwnedFilter("stage_ch"))
	cmd.Stdin = strings.NewReader(dump)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := "/*!50003 CREATE*/ /*!50017 DEFINER=`stage_ch`@`localhost`*/ /*!50003 TRIGGER t_bi BEFORE INSERT ON t FOR EACH ROW SET NEW.v = 'x' */;;\n" +
		"/*!50013 DEFINER=`stage_ch`@`localhost` SQL SECURITY DEFINER */\n" +
		"CREATE DEFINER=`stage_ch`@`localhost` PROCEDURE `p`()\n" +
		"ALTER DATABASE `stage_ch` CHARACTER SET utf8mb4 COLLATE utf8mb4_uca1400_ai_ci ;\n" +
		"INSERT INTO `t` VALUES (1,'DEFINER=`shop_ch`@`localhost`');\n" +
		"INSERT INTO `t` VALUES\n(1,'DEFINER=`shop_ch`@`localhost`'),\n(2,'x');\n"
	if string(out) != want {
		t.Errorf("got\n%s", out)
	}
}
