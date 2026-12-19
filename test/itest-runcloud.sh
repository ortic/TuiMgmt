#!/bin/sh
# Integration test of `tuimgmt import runcloud`, in the container
# test/itest.sh left running (it needs MariaDB):
#   make build-all && test/itest.sh 26.04 && test/itest-runcloud.sh 26.04
# It lays out RunCloud's files from internal/runcloud/testdata/server (taken
# from a real RunCloud server) plus an app, a deploy key and a database user
# for '%', then checks the plan and the copy, and that RunCloud's files stay.
set -eu
V=${1:-26.04}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
db() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec mariadb --batch -N "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
U=demo_app
W=/home/$U/webapps/demo-app
D=/home/$U/htdocs/card.example.com

echo "=== a RunCloud server"
x sh -c "rm -rf /etc/nginx-rc /etc/php82rc /etc/apache2-rc /opt/RunCloud /etc/tuimgmt/runcloud-import.json; userdel -r $U 2>/dev/null; true"
docker cp internal/runcloud/testdata/server/etc/. "$NAME":/etc/
x useradd -m -s /bin/bash $U
x sh -c "install -d -m 755 /home/$U/webapps /home/$U/logs/nginx && install -d -o $U -g $U $W $W/public $W/storage/logs /home/$U/.ssh
  cd $W && echo '<?php echo \"demo\";' > public/index.php && echo big > public/test.pdf && ln public/test.pdf public/same.pdf
  printf 'APP_ENV=production\nDB_CONNECTION=mysql\nDB_HOST=localhost\nDB_DATABASE=$U\nDB_USERNAME=$U\nDB_PASSWORD=pw-x\n' > .env
  echo old > storage/logs/laravel.log && chown -R $U:$U $W
  install -d -m 755 /opt/RunCloud/.ssh && echo KEY > /opt/RunCloud/.ssh/${U}_rsa && chown $U:$U /opt/RunCloud/.ssh/${U}_rsa && chmod 700 /opt/RunCloud/.ssh/${U}_rsa
  ln -sfn /opt/RunCloud/.ssh/${U}_rsa /home/$U/.ssh/id_rsa && chown -h $U:$U /home/$U/.ssh/id_rsa"
docker cp internal/runcloud/testdata/server/home/$U/webapps/demo-app/public/.htaccess "$NAME":$W/public/.htaccess
x chown $U:$U $W/public/.htaccess
db -e "DROP USER IF EXISTS '$U'@'%'; DROP USER IF EXISTS '$U'@'localhost'; CREATE DATABASE IF NOT EXISTS $U;
  CREATE USER '$U'@'%' IDENTIFIED BY 'pw-x'; GRANT ALL ON $U.* TO '$U'@'%'"
before=$(x sh -c "find /etc/nginx-rc /etc/php82rc /etc/apache2-rc /opt/RunCloud $W -printf '%p %U %m %l\n' | sort | md5sum")

echo "=== plan"
t import runcloud > /tmp/rc-plan.log 2>&1 || { cat /tmp/rc-plan.log; fail "plan"; }
cat /tmp/rc-plan.log
grep -q "to   $D  (php site, PHP 8\.[3-9]" /tmp/rc-plan.log || fail "plan: target"
grep -q "PHP 8.2 → 8\." /tmp/rc-plan.log || fail "plan: PHP version"
grep -q "upload 256 MB, memory 256 MB" /tmp/rc-plan.log || fail "plan: limits"
grep -q "deploy key" /tmp/rc-plan.log || fail "plan: deploy key"
grep -q "trailing slash redirect" /tmp/rc-plan.log || fail "plan: .htaccess"
grep -q "runcloud.link" /tmp/rc-plan.log || fail "plan: preview name"
x test -e $D && fail "plan changed something"

echo "=== copy --dry-run"
t import runcloud copy --dry-run > /tmp/rc-dry.log 2>&1 || { cat /tmp/rc-dry.log; fail "dry run"; }
x test -e $D && fail "dry run copied"

echo "=== copy"
t import runcloud copy > /tmp/rc-copy.log 2>&1 || { cat /tmp/rc-copy.log; fail "copy"; }
cat /tmp/rc-copy.log
[ "$(x stat -c %U:%G $D $D/public/index.php $D/.env | sort -u)" = "$U:$U" ] || fail "owners"
[ "$(x stat -c %a /home/$U/htdocs)" = 750 ] || fail "htdocs mode"
x cmp -s $W/.env $D/.env || fail ".env differs"
[ "$(x stat -c %h $D/public/same.pdf)" = 2 ] || fail "hard link not kept"
x test -L /home/$U/.ssh/id_rsa && fail "id_rsa still a link"
[ "$(x cat /home/$U/.ssh/id_rsa)" = KEY ] || fail "id_rsa content"
[ "$(x stat -c %U:%a /home/$U/.ssh/id_rsa)" = "$U:600" ] || fail "id_rsa owner/mode"
[ "$(db -e "SELECT COUNT(*) FROM mysql.user WHERE User='$U' AND Host='localhost'")" = 1 ] || fail "no $U@localhost"
db -e "SHOW GRANTS FOR '$U'@'localhost'" | grep -q "ALL PRIVILEGES ON \`$U\`" || fail "grants of $U@localhost"
db -e "DROP USER '$U'@'%'"
x mariadb -u $U -ppw-x -h localhost -N -e "SELECT 1" $U >/dev/null || fail "login as $U@localhost with the old password"
x grep -q "import runcloud copy demo-app" /var/log/tuimgmt.log || fail "audit log"
x grep -q "pw-x" /var/log/tuimgmt.log && fail "password in the audit log"

echo "=== copy again syncs"
x sh -c "echo new > $W/storage/logs/laravel.log && rm $W/public/test.pdf"
t import runcloud copy demo-app > /tmp/rc-copy2.log 2>&1 || { cat /tmp/rc-copy2.log; fail "copy again"; }
grep -q "exists" /tmp/rc-copy2.log || fail "second copy: DB user not reported as existing"
[ "$(x cat $D/storage/logs/laravel.log)" = new ] || fail "change not synced"
x test -e $D/public/test.pdf && fail "deleted file not synced"

echo "=== a folder the import didn't fill is refused"
x sh -c "rm -rf $D && install -d -o $U -g $U $D && echo mine > $D/keep && chown $U:$U $D/keep"
x sh -c "printf '{}' > /etc/tuimgmt/runcloud-import.json"
t import runcloud copy > /tmp/rc-copy3.log 2>&1 && fail "copied into a foreign folder"
grep -q "wasn't filled by the import" /tmp/rc-copy3.log || { cat /tmp/rc-copy3.log; fail "no reason given"; }
[ "$(x cat $D/keep)" = mine ] || fail "foreign folder touched"

echo "=== RunCloud's files unchanged (but the app's own deleted test.pdf)"
x sh -c "echo big > $W/public/test.pdf && ln -f $W/public/test.pdf $W/public/same.pdf && echo old > $W/storage/logs/laravel.log && chown $U:$U $W/public/*.pdf $W/storage/logs/laravel.log"
after=$(x sh -c "find /etc/nginx-rc /etc/php82rc /etc/apache2-rc /opt/RunCloud $W -printf '%p %U %m %l\n' | sort | md5sum")
[ "$before" = "$after" ] || fail "RunCloud's files changed"
echo "OK: import runcloud"
