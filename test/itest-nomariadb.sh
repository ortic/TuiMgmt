#!/bin/sh
# Integration test of a server without MariaDB, then installing it later:
#   make build-all && test/itest-nomariadb.sh 13
# Starts its own container with test/itest.sh (--no-mariadb --postgres).
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
test/itest.sh "$V" --no-mariadb --postgres
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }

echo "=== without MariaDB"
x grep -q '"no_mariadb": true' /etc/tuimgmt/state.json || fail "state lacks no_mariadb"
t db list > /tmp/nomdb.log 2>&1 && fail "db list worked without MariaDB"
grep -q "settings mariadb on" /tmp/nomdb.log || fail "db list: no hint"
t site add --domain my.test --db --no-app > /tmp/nomdb.log 2>&1 && fail "site with a MariaDB database"
grep -q "no MariaDB here" /tmp/nomdb.log || { cat /tmp/nomdb.log; fail "site add --db: no hint"; }
t site rm --files --user my.test >/dev/null 2>&1 || true
t site add --domain shop.test --pg --no-app >/dev/null || fail "site with PostgreSQL"
x grep -q '^DATABASE_URL=postgres://' /home/shop/htdocs/shop.test/.env || fail "PostgreSQL DATABASE_URL"
t backup run shop.test >/dev/null || fail "backup without MariaDB"
echo "=== setup again without flags keeps MariaDB out"
t setup --yes --postgres > /tmp/nomdb2.log 2>&1 || { tail -20 /tmp/nomdb2.log; fail "setup again"; }
grep -- '-> changed' /tmp/nomdb2.log && fail "setup again changed something"
x test -e /usr/sbin/mariadbd && fail "setup again installed MariaDB"

echo "=== install MariaDB later"
t settings mariadb on > /tmp/nomdb3.log 2>&1 || { tail -20 /tmp/nomdb3.log; fail "settings mariadb on"; }
x test -e /usr/sbin/mariadbd || fail "no /usr/sbin/mariadbd after installing"
x systemctl is-active mariadb >/dev/null || fail "mariadb not running"
x grep -q no_mariadb /etc/tuimgmt/state.json && fail "no_mariadb still in state"
t settings list | grep -q '^mariadb ' || fail "settings list: no mariadb"
t db list >/dev/null || fail "db list after installing"
t site add --domain my.test --db --no-app >/dev/null || fail "site with MariaDB after installing"
t setup --yes --postgres > /tmp/nomdb4.log 2>&1 || fail "setup after installing"
grep -- '-> changed' /tmp/nomdb4.log && fail "setup after installing changed something"
x systemctl is-active mariadb >/dev/null || fail "mariadb after setup"
for d in shop.test my.test; do t site rm --files --user --db "$d" >/dev/null; done
echo "PASS no-MariaDB $V"
