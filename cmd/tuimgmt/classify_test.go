package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// dispatch reads this package's source: the commands of run()'s table and,
// per command, the names its function switches on (switch args[0] / pos[0]).
func dispatch(t *testing.T) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
				funcs[fd.Name.Name] = fd
			}
		}
	}
	// the map[string]func([]string) error{…} literal in run()
	handlers := map[string]string{}
	ast.Inspect(funcs["run"], func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if mt, ok := cl.Type.(*ast.MapType); !ok || mt.Value == nil {
			return true
		} else if _, ok := mt.Value.(*ast.FuncType); !ok {
			return true
		}
		for _, e := range cl.Elts {
			kv := e.(*ast.KeyValueExpr)
			name, _ := strconv.Unquote(kv.Key.(*ast.BasicLit).Value)
			handlers[name] = kv.Value.(*ast.Ident).Name
		}
		return false
	})
	if len(handlers) < 10 {
		t.Fatalf("run()'s command table not found (%d commands): adapt this test", len(handlers))
	}
	out := map[string][]string{}
	for cmd, fn := range handlers {
		seen := map[string]bool{}
		// args[0] (pos[0] in import, whose args[0] is "runcloud")
		first := func(e ast.Expr) bool {
			ix, ok := e.(*ast.IndexExpr)
			if !ok {
				return false
			}
			id, ok := ix.X.(*ast.Ident)
			lit, ok2 := ix.Index.(*ast.BasicLit)
			return ok && ok2 && lit.Value == "0" && (id.Name == "args" && cmd != "import" || id.Name == "pos" && cmd == "import")
		}
		str := func(e ast.Expr) {
			if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				seen[s] = true
			}
		}
		ast.Inspect(funcs[fn], func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SwitchStmt:
				if n.Tag != nil && first(n.Tag) {
					for _, c := range n.Body.List {
						for _, e := range c.(*ast.CaseClause).List {
							str(e)
						}
					}
				}
			case *ast.IndexExpr: // map[string]func…{"stage": …}[pos[0]]
				if cl, ok := n.X.(*ast.CompositeLit); ok && first(n.Index) {
					for _, e := range cl.Elts {
						str(e.(*ast.KeyValueExpr).Key)
					}
				}
			case *ast.BinaryExpr: // if args[0] == "list"
				if (n.Op == token.EQL || n.Op == token.NEQ) && first(n.X) {
					str(n.Y)
				}
			}
			return true
		})
		subs := []string{}
		for s := range seen {
			subs = append(subs, s)
		}
		sort.Strings(subs)
		out[cmd] = subs
	}
	return out
}

// locks says for every subcommand whether it takes the change lock (called
// with one more argument). A new subcommand must be added here AND, when it
// only reads, to reads in lock.go: otherwise it either blocks behind a long
// change for nothing, or (a new top-level command) changes the server
// without the lock.
var locks = map[string]bool{
	"site list": false, "site add": true, "site attach": true, "site edit": true, "site limits": true, "site php": true,
	"site rm": true, "site enable": true, "site disable": true, "site https": true, "site nohttps": true,
	"site nginx": false, "site auth": false, // only with --set / add, rm, off: below
	"app list": false, "app deploy": false, "app start": true, "app stop": true, "app restart": true,
	"app rollback": true, "app queue": true, "app edit": true,
	"cert list": false, "cert renew": true, "cert test": true, "cert rm": true,
	"fw list": false, "fw allow": true, "fw deny": true, "fw reject": true, "fw limit": true, "fw rm": true, "fw enable": true, "fw disable": true,
	"ban list": false, "ban attacks": false, "ban ban": true, "ban unban": true, "ban settings": true,
	"user list": false, "user keys": false, "user add": true, "user rm": true, "user key-add": true, "user key-rm": true,
	"user lock": true, "user unlock": true, "user passwd": true, "user shell": true, "user sudo": true, "user groups": true,
	"sftp list": false, "sftp mount": false, "sftp on": true, "sftp off": true,
	"php list": false, "php install": true, "php remove": true,
	"settings list": false, "settings email": true, "settings ports": true, "settings auto-updates": true, "settings upgrade": true,
	"settings mariadb": true, "settings mysql": true, "settings postgres": true, "settings redis": true, "settings docker": true,
	"storage list": false, "storage move": true, "storage clean": true,
	"task list": false, "task log": false, "task run": false, "task add": true, "task rm": true, "task enable": true, "task disable": true, "task adopt": true,
	"alerts status": false, "alerts check": false, "alerts test": false, "alerts set": true, "alerts off": true, "audit show": false,
	"backup list": false, "backup run": false, "backup remote": false, "backup restic": false, "backup restore": true, "backup schedule": true,
	"import runcloud plan": false, "import runcloud check": false, "import runcloud stage": false, "import runcloud cutover": false,
	"import runcloud skip": true, "import runcloud unskip": true, "import runcloud copy": true, "import runcloud rollback": true, "import runcloud cleanup": true,
}

// unlocked commands never take the change lock in main (see changes' comment).
var unlocked = []string{"setup", "db", "update", "status"}

func TestEverySubcommandIsClassified(t *testing.T) {
	d := dispatch(t)
	found := map[string]bool{}
	for cmd, subs := range d {
		if slices.Contains(unlocked, cmd) {
			for _, s := range append(subs, "") {
				if changes(cmd, []string{s, "x"}) {
					t.Errorf("%s %s takes the change lock, but %s is listed as unlocked", cmd, s, cmd)
				}
			}
			continue
		}
		if cmd == "repair" {
			if !changes(cmd, nil) {
				t.Error("repair must take the change lock")
			}
			continue
		}
		if _, ok := reads[cmd]; !ok && cmd != "import" && cmd != "backup" {
			t.Errorf("new command %q: changes() never locks for it. Add it to reads in lock.go (with its reading subcommands) and to this test", cmd)
			continue
		}
		if len(subs) == 0 {
			t.Errorf("%s: no subcommands found in its function: adapt dispatch() in this test", cmd)
		}
		for _, s := range subs {
			line := cmd + " " + s
			args := []string{s, "x"}
			if cmd == "import" {
				line = "import runcloud " + s
				args = []string{"runcloud", s, "x"}
			}
			found[line] = true
			want, ok := locks[line]
			if !ok {
				t.Errorf("new subcommand %q: say in this test's locks whether it changes the server, and add it to reads in lock.go when it doesn't", line)
				continue
			}
			if got := changes(cmd, args); got != want {
				t.Errorf("%s: takes the change lock = %v, want %v", line, got, want)
			}
		}
	}
	for line := range locks {
		if !found[line] {
			t.Errorf("%q is in this test but no longer a subcommand", line)
		}
	}
	// reads has no stale names either
	for cmd, subs := range reads {
		for _, s := range subs {
			if !slices.Contains(d[cmd], s) {
				t.Errorf("reads[%q] names %q, which %s doesn't know", cmd, s, cmd)
			}
		}
	}
	// the ones that depend on more arguments
	for line, want := range map[string]bool{
		"site nginx a.ch --set -": true, "site nginx a.ch --dry-run --set -": false,
		"site auth a.ch add u": true, "site auth a.ch rm u": true, "site auth a.ch off": true, "site auth a.ch list": false,
		"import runcloud": false, "import runcloud copy --dry-run": false, "import runcloud copy app": true,
		"site add --help": false, "user add x -h": false, "php install --dry-run=true": false,
	} {
		f := strings.Fields(line)
		if got := changes(f[0], f[1:]); got != want {
			t.Errorf("%s: takes the change lock = %v, want %v", line, got, want)
		}
	}
}
