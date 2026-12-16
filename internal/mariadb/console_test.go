package mariadb

import (
	"context"
	"strings"
	"testing"

	"tuimgmt/internal/sys"
)

func TestCheckReadOnly(t *testing.T) {
	for _, ok := range []string{"SELECT 1", "select * from t;", "  show tables", "DESCRIBE t", "explain select 1", "WITH x AS (SELECT 1) SELECT * FROM x", "(select 1) union (select 2)"} {
		if err := CheckReadOnly(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "DELETE FROM t", "drop table t", "select 1; drop table t", "/*!DROP TABLE t*/", "select 1 /*! , sleep(1) */",
		`\! id`, "select * from t into outfile '/tmp/x'", "SELECT 1 INTO  DUMPFILE '/x'", "update t set a=1", "set password = 'x'", "use mysql"} {
		if err := CheckReadOnly(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestMaskSQL(t *testing.T) {
	got := MaskSQL("ALTER USER 'a'@'%' IDENTIFIED BY 'se\\'cret'; SET PASSWORD FOR x = PASSWORD('pw2')")
	if strings.Contains(got, "cret") || strings.Contains(got, "pw2") || strings.Count(got, "'***'") != 2 {
		t.Errorf("%s", got)
	}
}

func TestConsole(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{Stdout: "+---+\n| 1 |\n+---+\n"})
	m := NewManager(r, nil)
	var logged []string
	m.Log = func(s string) { logged = append(logged, s) }
	ctx := context.Background()
	res, err := m.Console(ctx, "shop", "select 1;", false)
	if err != nil || len(res.Lines) != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	in := r.Stdins()[0]
	if !strings.Contains(in, "START TRANSACTION READ ONLY;\nselect 1;\nROLLBACK;") || !strings.Contains(in, "max_statement_time=30") {
		t.Errorf("stdin: %q", in)
	}
	if c := r.Calls()[0]; !strings.Contains(c, "mariadb --sandbox --table --show-warnings --database=shop") {
		t.Errorf("call: %s", c)
	}
	if _, err := m.Console(ctx, "shop", "drop table x", false); err == nil {
		t.Error("drop in read-only")
	}
	if _, err := m.Console(ctx, "a;b", "select 1", false); err == nil {
		t.Error("bad db name")
	}
	r.Default(sys.Result{})
	res, err = m.Console(ctx, "", "CREATE USER x IDENTIFIED BY 'topsecret'", true)
	if err != nil || res.Lines[0] != "OK" || strings.Contains(strings.Join(logged, " "), "topsecret") || len(logged) != 1 {
		t.Errorf("write: %+v %v %v", res, err, logged)
	}
}

func TestConsoleMasksErrors(t *testing.T) {
	r := &sys.FakeRunner{}
	r.Default(sys.Result{ExitCode: 1, Stderr: "--------------\nALTER USER 'a'@'%' IDENTIFIED BY 'geheim'\n--------------\nERROR 1396"})
	_, err := NewManager(r, nil).Console(context.Background(), "", "ALTER USER 'a'@'%' IDENTIFIED BY 'geheim'", true)
	if err == nil || strings.Contains(err.Error(), "geheim") || !strings.Contains(err.Error(), "ERROR 1396") {
		t.Errorf("%v", err)
	}
}
