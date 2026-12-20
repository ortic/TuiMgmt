#!/bin/sh
# Integration test of MariaDB or MySQL, in the container test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-db.sh 13
#   make build-all && test/itest.sh 26.04 --mysql && test/itest-db.sh 26.04
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
M=$(x sh -c 'command -v mariadb || command -v mysql'); echo "client: $M"
as() { x $M -u "$1" -p"$2" -h localhost --batch --skip-column-names "$3" -e "$4"; }

echo "=== database + users"
out=$(t db create shop --user)
echo "$out" | grep -v password
pw=$(echo "$out" | sed -n 's/^password of shop@localhost: //p')
[ -n "$pw" ] || fail "no password printed"
x ps aux | grep -q "$pw" && fail "password visible in ps"
x grep -q "$pw" /var/log/tuimgmt.log && fail "password in the audit log"
as shop "$pw" shop "CREATE TABLE t (id INT PRIMARY KEY, name VARCHAR(20)); INSERT INTO t VALUES (1, 'älpler')"
t db user-add report --db shop --read --password 'read-only-pw'
[ "$(as report read-only-pw shop 'SELECT name FROM t')" = "älpler" ] || fail "read user can't read"
if as report read-only-pw shop "INSERT INTO t VALUES (2, 'x')" 2>/dev/null; then fail "read user could write"; fi
t db grant report shop
as report read-only-pw shop "INSERT INTO t VALUES (2, 'x')" || fail "after grant all"
t db list | grep -q 'report@localhost:all' || fail "grant not listed"
t db revoke report shop
if as report read-only-pw shop "SELECT 1 FROM t" 2>/dev/null; then fail "revoked user could read"; fi
t db passwd report --password 'new-password-1'
as report new-password-1 "" "SELECT 1" >/dev/null || fail "new password"

echo "=== dump and import"
x $M shop -e "CREATE PROCEDURE p() SELECT 1"
file=$(t db dump shop | tail -1)
x test -f "$file" || fail "no dump $file"
as shop "$pw" shop "DROP TABLE t"
t db import shop "$file"
[ "$(as shop "$pw" shop 'SELECT COUNT(*) FROM t')" = 2 ] || fail "import"
x $M -N -e "SHOW PROCEDURE STATUS WHERE Db = 'shop'" | grep -q shop || fail "procedure not imported (DELIMITER)"
# a dump can't run client commands: shell, tee (writes files as root), source
x sh -c 'printf "%s\n" "\\! touch /tmp/pwned-sh" "tee /tmp/pwned-tee" "SELECT 1;" "notee" > /root/evil.sql'
t db import shop /root/evil.sql >/dev/null 2>&1 || true
x test -e /tmp/pwned-sh && fail "import ran a shell command"
x test -e /tmp/pwned-tee && fail "import wrote a file with tee"

echo "=== site with database"
t site add --domain dbapp.test --db
url=$(x sed -n 's/^DATABASE_URL=//p' /home/dbapp/htdocs/dbapp.test/.env)
echo "$url" | grep -q '^mysql://dbapp_test:.*@localhost:3306/dbapp_test$' || fail "DATABASE_URL: $url"
spw=$(echo "$url" | sed 's|mysql://dbapp_test:\(.*\)@localhost.*|\1|')
as dbapp_test "$spw" dbapp_test "SELECT 1" >/dev/null || fail "site db user"
t site rm --user --db dbapp.test
t db list | grep -q dbapp_test && fail "site db left"
t db users | grep -q dbapp_test && fail "site db user left"

echo "=== query console"
t db query shop "select name from t where id=1" | grep -q 'älpler' || fail "read query"
t db query shop "show tables" | grep -q '| t ' || fail "show tables"
t db query shop "delete from t" 2>/dev/null && fail "delete in read-only"
t db query shop "select 1; delete from t" 2>/dev/null && fail "two statements in read-only"
t db query shop "/*!DELETE FROM t*/" 2>/dev/null && fail "executable comment in read-only"
t db query shop "select * from t into outfile '/tmp/x'" 2>/dev/null && fail "outfile in read-only"
echo '\! touch /tmp/pwned' | t db query shop - --write 2>/dev/null || true
x test -e /tmp/pwned && fail "client shell command ran"
t db query shop "select sleep(1)" >/dev/null || fail "short query"
err=$(t db query shop "select count(*) from t" 2>&1) || fail "count: $err"
t db query shop "insert into t values (99, 'neu')" --write >/dev/null || fail "write query"
t db query shop "select name from t where id=99" | grep -q '| neu ' || fail "insert not done"
x grep -q "db query --write shop: insert into t" /var/log/tuimgmt.log || fail "write not audited"
t db query - "ALTER USER 'report'@'%' IDENTIFIED BY 'geheim-123'" --write >/dev/null 2>&1 || true
x grep -q "geheim-123" /var/log/tuimgmt.log && fail "password in the audit log"
t db query shop "select nosuchcolumn from t" 2>&1 | grep -q "Unknown column" || fail "error message"
echo "=== clean up"
t db user-rm report
t db user-rm shop
t db drop shop
[ -z "$(t db list | tail -n +2)" ] || fail "databases left"
echo "PASS db debian $V"
