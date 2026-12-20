package mariadb

// The query console: one statement (or, in write mode, a few) run with the
// mariadb client as root, its result as the client's --table output.
//
// Read-only mode is meant against mistakes, not against the admin: only
// SELECT/SHOW/DESCRIBE/EXPLAIN/WITH, one statement, no executable comments,
// no INTO OUTFILE, inside a READ ONLY transaction that is rolled back, with
// a 30 s time limit. The client always runs without its own commands
// (MariaDB's --sandbox, MySQL's --commands=OFF), so client commands like \!
// (system), tee and source are refused.

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/sys"
)

// MaxResultLines is how many lines of a result are kept.
const MaxResultLines = 5000

var (
	readKeywords = map[string]bool{"select": true, "show": true, "describe": true, "desc": true, "explain": true, "with": true}
	reFirstWord  = regexp.MustCompile(`^\(*\s*([A-Za-z]+)\b`)
	reFileWrite  = regexp.MustCompile(`(?i)\binto\s+(outfile|dumpfile)\b`)
	reSecretSQL  = regexp.MustCompile(`(?i)(IDENTIFIED\s+(?:BY|VIA\s+\S+\s+USING|WITH\s+\S+\s+BY)\s+(?:PASSWORD\s*\(\s*)?)'(?:[^'\\]|\\.)*'|(PASSWORD\s*\(\s*|SET\s+PASSWORD\b[^=]*=\s*)'(?:[^'\\]|\\.)*'`)
)

// MaskSQL hides passwords in SQL for logs.
func MaskSQL(sql string) string {
	return reSecretSQL.ReplaceAllString(sql, "$1$2'***'")
}

// CheckReadOnly refuses what the read-only console doesn't run.
func CheckReadOnly(sql string) error {
	s := strings.TrimSpace(sql)
	s = strings.TrimSpace(strings.TrimRight(s, "; \t\n"))
	if s == "" {
		return errors.New("no statement")
	}
	if strings.Contains(s, ";") {
		return errors.New("read-only: one statement at a time (no ;)")
	}
	if strings.Contains(s, "/*!") || strings.Contains(s, "/*M!") {
		return errors.New("read-only: executable comments (/*! */) aren't allowed")
	}
	if strings.HasPrefix(s, `\`) {
		return errors.New("read-only: client commands aren't allowed")
	}
	m := reFirstWord.FindStringSubmatch(s)
	if m == nil || !readKeywords[strings.ToLower(m[1])] {
		return errors.New("read-only: only SELECT, SHOW, DESCRIBE, EXPLAIN and WITH; switch to write mode for changes")
	}
	if reFileWrite.MatchString(s) {
		return errors.New("read-only: INTO OUTFILE/DUMPFILE writes files")
	}
	return nil
}

// QueryResult is what the client printed, cut to MaxResultLines.
type QueryResult struct {
	Lines []string
	Cut   bool
}

// Console runs sql in db (empty: no database). write allows changes.
func (m *Manager) Console(ctx context.Context, db, sql string, write bool) (QueryResult, error) {
	if db != "" {
		if err := ValidName("database", db); err != nil {
			return QueryResult{}, err
		}
	}
	body := strings.TrimRight(strings.TrimSpace(sql), "; \t\n")
	if body == "" {
		return QueryResult{}, errors.New("no statement")
	}
	if strings.ContainsRune(body, 0) {
		return QueryResult{}, errors.New("NUL in the statement")
	}
	var in string
	if write {
		in = body + ";\n"
		m.log("$ " + m.Fl().Client + " " + db + " <<< " + MaskSQL(strings.ReplaceAll(body, "\n", " ")))
	} else {
		if err := CheckReadOnly(body); err != nil {
			return QueryResult{}, err
		}
		in = m.Fl().TimeLimit + ";\nSET SESSION TRANSACTION READ ONLY;\nSTART TRANSACTION READ ONLY;\n" + body + ";\nROLLBACK;\n"
	}
	args := append(slices.Clone(m.Fl().Safe), "--table", "--show-warnings")
	if db != "" {
		args = append(args, "--database="+db)
	}
	res, err := m.R.ExecStdin(ctx, in, m.Fl().Client, args...)
	out := strings.TrimRight(res.Stdout, "\n")
	if errText := strings.TrimSpace(res.Stderr); err != nil && errText != "" {
		var ee *sys.ExitError
		if errors.As(err, &ee) {
			// the client repeats the statement: mask passwords in it
			err = errors.New(MaskSQL(errText))
		}
	}
	var r QueryResult
	if out != "" {
		r.Lines = strings.Split(out, "\n")
	}
	if len(r.Lines) > MaxResultLines {
		r.Lines, r.Cut = r.Lines[:MaxResultLines], true
	}
	if err != nil {
		return r, err
	}
	if len(r.Lines) == 0 {
		r.Lines = []string{"(no rows)"}
		if write {
			r.Lines = []string{"OK"}
		}
	}
	return r, nil
}
