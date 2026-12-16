#!/bin/sh
# Integration test of MariaDB, in the container test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-db.sh 13
set -eu
V=${1:-13}
NAME=tuimgmt-itest-$V
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
as() { x mariadb -u "$1" -p"$2" -h localhost --batch --skip-column-names "$3" -e "$4"; }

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
file=$(t db dump shop | tail -1)
x test -f "$file" || fail "no dump $file"
as shop "$pw" shop "DROP TABLE t"
t db import shop "$file"
[ "$(as shop "$pw" shop 'SELECT COUNT(*) FROM t')" = 2 ] || fail "import"

echo "=== site with database"
t site add --domain dbapp.test --db
url=$(x sed -n 's/^DATABASE_URL=//p' /home/dbapp/htdocs/dbapp.test/.env)
echo "$url" | grep -q '^mysql://dbapp_test:.*@localhost:3306/dbapp_test$' || fail "DATABASE_URL: $url"
spw=$(echo "$url" | sed 's|mysql://dbapp_test:\(.*\)@localhost.*|\1|')
as dbapp_test "$spw" dbapp_test "SELECT 1" >/dev/null || fail "site db user"
t site rm --user --db dbapp.test
t db list | grep -q dbapp_test && fail "site db left"
t db users | grep -q dbapp_test && fail "site db user left"

echo "=== clean up"
t db user-rm report
t db user-rm shop
t db drop shop
[ -z "$(t db list | tail -n +2)" ] || fail "databases left"
echo "PASS db debian $V"
