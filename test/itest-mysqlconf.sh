#!/bin/sh
# Integration test: MySQL whose my.cnf leads to MariaDB's file (from the
# package mariadb-common, as on servers from RunCloud) gets its own back:
#   make build-all && test/itest.sh 24.04 --mysql && test/itest-mysqlconf.sh 24.04
set -eu
V=${1:-24.04}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
conf() { x readlink /etc/alternatives/my.cnf; }
collation() { x mysql -N -e 'SELECT @@collation_server'; }

echo "=== MariaDB's file takes my.cnf over"
# What the package mariadb-common does. Made by hand: Ubuntu 26.04's MySQL
# conflicts with it (Oracle's, which RunCloud installs, doesn't).
x sh -c 'mkdir -p /etc/mysql/mariadb.conf.d
  printf "[client-server]\nsocket = /run/mysqld/mysqld.sock\n!includedir /etc/mysql/conf.d/\n!includedir /etc/mysql/mariadb.conf.d/\n" > /etc/mysql/mariadb.cnf
  update-alternatives --install /etc/mysql/my.cnf my.cnf /etc/mysql/mariadb.cnf 500'
x update-alternatives --auto my.cnf
[ "$(conf)" = /etc/mysql/mariadb.cnf ] || fail "my.cnf: $(conf)"
x systemctl restart mysql
[ "$(collation)" != utf8mb4_unicode_ci ] || fail "tuimgmt's settings should be out of use"
echo "=== the setup gives MySQL its own file back"
t setup --yes --mysql >/dev/null || fail "setup"
[ "$(conf)" = /etc/mysql/mysql.cnf ] || fail "my.cnf: $(conf)"
[ "$(collation)" = utf8mb4_unicode_ci ] || fail "tuimgmt's settings aren't read"

echo "=== the package is gone, its my.cnf stays: MySQL doesn't start"
x update-alternatives --auto my.cnf
# Removed next to Oracle's mysql-common, the package leaves the alternative:
# its postrm looks for configure-symlinks, which only Ubuntu's has.
x rmdir /etc/mysql/mariadb.conf.d
[ "$(conf)" = /etc/mysql/mariadb.cnf ] || fail "my.cnf: $(conf)"
if x systemctl restart mysql 2>/dev/null; then fail "MySQL should not start"; fi
echo "=== the setup repairs it"
t setup --yes --mysql >/dev/null || fail "setup of the broken server"
[ "$(conf)" = /etc/mysql/mysql.cnf ] || fail "my.cnf: $(conf)"
[ "$(collation)" = utf8mb4_unicode_ci ] || fail "MySQL after the repair"
x systemctl restart mysql
x sh -c 'ss -ltn | grep -E ":3306|:33060"' | grep -v 127.0.0.1 && fail "MySQL listens beyond localhost"
t setup --yes --mysql | grep -- '-> changed' && fail "another run changed something"
echo "PASS mysqlconf $V"
