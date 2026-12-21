package runcloud

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"tuimgmt/internal/mariadb"
	"tuimgmt/internal/sites"
	"tuimgmt/internal/sys"
)

// Copier does what can be done while RunCloud still serves the apps: it
// only adds (a site folder, a key file, a database user for localhost) and
// leaves RunCloud's files and users as they are.
type Copier struct {
	R   sys.Runner
	F   sys.Files
	Log func(string)
	// LocalUserMade is set when LocalDBUser made an account.
	LocalUserMade bool
}

func (c *Copier) log(format string, a ...any) {
	if c.Log != nil {
		c.Log(fmt.Sprintf(format, a...))
	}
}

// Copied are the site folders filled by the import: folder → app folder.
func (c *Copier) Copied() map[string]string { return LoadState(c.F).Copied }

// Copy syncs the app's files into the site's folder, replaces RunCloud's
// deploy key link with a copy, and gives the app's database user a
// localhost account. Running it again syncs what changed since.
func (c *Copier) Copy(ctx context.Context, a App, s sites.Site) error {
	if err := c.CopyFiles(ctx, a, s); err != nil {
		return err
	}
	if err := c.CopyDeployKey(ctx, a); err != nil {
		return err
	}
	return c.LocalDBUser(ctx, a)
}

// CopyFiles syncs the app's folder into s.Dir() (s.Public() when RunCloud
// served the app's folder itself), as the user: the folders are theirs.
func (c *Copier) CopyFiles(ctx context.Context, a App, s sites.Site) error {
	if a.User != s.User || a.Root == "" {
		return fmt.Errorf("%s: the site's user must be the app's (%s)", s.Domain, a.User)
	}
	copied := c.Copied()
	if c.F.Exists(s.Dir()) && copied[s.Dir()] != a.Root {
		return fmt.Errorf("%s exists and wasn't filled by the import; move it away first", s.Dir())
	}
	dst := s.Dir()
	if a.PublicPath == "" {
		dst = s.Public()
	}
	dirs := []string{"/home/" + s.User + "/htdocs", s.Dir(), dst}
	c.log("$ as %s: copy %s/ → %s/", s.User, a.Root, dst)
	// rsync keeps hard links and deletes what was removed since the last
	// copy; without it, cp copies everything again. RunCloud's ACLs stay behind.
	// --link-dest hard-links the files that are the same in both instead of
	// copying them: an app with gigabytes of uploads fits on a disk that
	// couldn't hold it twice, and the app's folder stays as it is for a
	// rollback. A file changed in place shows up in both, as with the copy
	// made again at the cutover.
	script := `install -d -m 750 -- "$3" "$4" "$2" && if command -v rsync >/dev/null; then rsync -aH --delete --link-dest="$1/" -- "$1/" "$2/"; else cp -a -- "$1/." "$2/"; fi`
	if res, err := sys.AsUser(ctx, c.R, s.User, "", script, a.Root, dst, dirs[0], dirs[1]); err != nil {
		return fmt.Errorf("copy %s: %w: %s", a.Root, err, strings.TrimSpace(res.Stderr))
	}
	// Laravel's cached config (artisan config:cache) holds the app's
	// absolute paths: in the new folder they point into the old one, which
	// the pool's open_basedir refuses (500). Without the cache file Laravel
	// reads its config again; the app's next deploy caches it anew.
	stale := `for f in "$2"/bootstrap/cache/*.php; do [ -f "$f" ] && grep -qF -- "$1/" "$f" && rm -f -- "$f" && echo "$f"; done; true`
	res, err := sys.AsUser(ctx, c.R, s.User, "", stale, a.Root, dst)
	if err != nil {
		return fmt.Errorf("clear Laravel's cache in %s: %w: %s", dst, err, strings.TrimSpace(res.Stderr))
	}
	for _, l := range strings.Fields(res.Stdout) {
		c.log("removed %s (cached paths of the old folder)", l)
	}
	st := LoadState(c.F)
	st.Copied[s.Dir()] = a.Root
	return st.Save(c.F)
}

// CopyDeployKey turns ~/.ssh/id_* links into RunCloud's folder into files,
// so git keeps working once RunCloud is gone. root reads the key (in
// /opt/RunCloud, root's folder); the user writes it into their home.
func (c *Copier) CopyDeployKey(ctx context.Context, a App) error {
	if a.DeployKey == "" {
		return nil
	}
	home := "/home/" + a.User
	for _, k := range []string{"id_rsa", "id_ed25519", "id_ecdsa"} {
		if t, err := c.F.Readlink(home + "/.ssh/" + k); err != nil || t != a.DeployKey {
			continue
		}
		key, err := c.F.ReadFile(a.DeployKey)
		if err != nil {
			return fmt.Errorf("deploy key: %w", err)
		}
		c.log("$ as %s: ~/.ssh/%s: link to %s → copy", a.User, k, a.DeployKey)
		// Only replace the link if it still is one; mv -T over it is atomic.
		script := `cd ~/.ssh && [ -L "$1" ] && umask 077 && cat > "$1.tuimgmt" && mv -fT -- "$1.tuimgmt" "$1"`
		if res, err := sys.AsUser(ctx, c.R, a.User, string(key), script, k); err != nil {
			return fmt.Errorf("deploy key: %w: %s", err, strings.TrimSpace(res.Stderr))
		}
	}
	return nil
}

var sqlName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// dbFlavor is the server RunCloud installed: MariaDB as a rule, MySQL on
// some. MariaDB when neither is found (the commands then say so).
func dbFlavor(f sys.Files) *mariadb.Flavor {
	if fl := mariadb.Detect(f); fl != nil {
		return fl
	}
	return mariadb.MariaDB
}

// showUser are the statements whose output makes user@'%' again. MySQL's
// caching_sha2_password hashes hold bytes that don't survive a terminal or
// a text file: print_identified_with_as_hex (8.0.17 and later) prints them
// as 0x…, which CREATE USER … AS takes back.
func showUser(fl *mariadb.Flavor, user string) []string {
	at := " '" + user + "'@'%'"
	if fl == mariadb.MySQL {
		return []string{"SET SESSION print_identified_with_as_hex = ON; SHOW CREATE USER" + at, "SHOW GRANTS FOR" + at}
	}
	return []string{"SHOW CREATE USER" + at, "SHOW GRANTS FOR" + at}
}

// LocalDBUser gives the app's database user an account for localhost with
// the same password and grants as its account for '%' (RunCloud's), so the
// account for other hosts can go once the server only listens on 127.0.0.1.
func (c *Copier) LocalDBUser(ctx context.Context, a App) error {
	db, user, host := a.Database()
	if user == "" || (host != "localhost" && host != "127.0.0.1" && host != "") {
		return nil
	}
	if !sqlName.MatchString(user) || (db != "" && !sqlName.MatchString(db)) {
		return fmt.Errorf("database user %q: unusual name, set it up by hand", user)
	}
	fl := dbFlavor(c.F)
	hosts, err := c.R.Query(ctx, fl.Client, "--batch", "-N", "-e", "SELECT Host FROM mysql.user WHERE User = '"+user+"'")
	if err != nil {
		return fmt.Errorf("%s: %w", fl.Name, err)
	}
	hs := strings.Fields(hosts.Stdout)
	for _, h := range hs {
		if h == "localhost" {
			c.log("database user %s@localhost exists", user)
			return nil
		}
	}
	if !slices.Contains(hs, "%") {
		if len(hs) == 0 {
			return fmt.Errorf("database user %s (from .env) doesn't exist", user)
		}
		return fmt.Errorf("database user %s exists for %s only; set up %s@localhost by hand", user, strings.Join(hs, ", "), user)
	}
	// SHOW CREATE USER / SHOW GRANTS carry the password hash: it only goes
	// through stdin, never into argv or the log.
	var sql []string
	for _, q := range showUser(fl, user) {
		res, err := c.R.Query(ctx, fl.Client, "--batch", "-N", "--raw", "-e", q)
		if err != nil {
			return fmt.Errorf("%s: %w", fl.Name, err)
		}
		for _, l := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				sql = append(sql, localhost(l, user)+";")
			}
		}
	}
	if len(sql) == 0 || !strings.HasPrefix(sql[0], "CREATE USER ") {
		return fmt.Errorf("%s: SHOW CREATE USER for %s@'%%' gave no CREATE USER; set up %s@localhost by hand", fl.Name, user, user)
	}
	c.log("$ %s: %s@localhost with the password and grants of %s@'%%'", fl.Client, user, user)
	if _, err := c.R.ExecStdin(ctx, strings.Join(sql, "\n")+"\n", fl.Client, "--batch"); err != nil {
		return fmt.Errorf("%s: %s@localhost: %w", fl.Name, user, err)
	}
	c.LocalUserMade = true
	return nil
}

// localhost rewrites a statement for user@'%' to user@'localhost'.
func localhost(stmt, user string) string {
	for _, q := range []string{"`", "'"} {
		stmt = strings.ReplaceAll(stmt, q+user+q+"@"+q+"%"+q, "`"+user+"`@`localhost`")
	}
	return stmt
}
