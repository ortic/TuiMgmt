#!/bin/sh
# Integration test: what a site user can try with symlinks in their own
# folders, a hostile SQL file, a sudo user as a site user. Runs in the
# container test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-security.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
CGO_ENABLED=0 go build -o bin/testapp ./test/testapp
docker cp bin/testapp "$NAME":/root/testapp
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
as() { u=$1; shift; x runuser -u "$u" -- sh -c "$*"; }
# Leftovers of an earlier run.
for d in atk.test vic.test s1.test s2.test new.test boss.test; do t site rm --files --user "$d" >/dev/null 2>&1 || true; done
t user rm boss >/dev/null 2>&1 || true
for u in atk vic s1 s2; do x sh -c "gpasswd -d www-data $u; userdel -r $u; groupdel $u" >/dev/null 2>&1 || true; done
t db drop sec >/dev/null 2>&1 || true
x rm -rf /root/victim /etc/cron.d/pwn /root/pwned-by-sql
shadow=$(x stat -c '%U %a' /etc/shadow)
etc=$(x stat -c '%U %a' /etc)

t site add --domain atk.test --skip-dns-check >/dev/null
t site add --domain vic.test --skip-dns-check >/dev/null
A=/home/atk/htdocs/atk.test
x sh -c 'echo "VICTIM_SECRET=s3cret" >> /home/vic/htdocs/vic.test/.env'

echo "=== deploy: app/atk.new -> /etc/shadow"
as atk "ln -s /etc/shadow $A/app/atk.new"
t app deploy atk-test 2>&1 | tail -2 || true
[ "$(x stat -c '%U %a' /etc/shadow)" = "$shadow" ] || fail "/etc/shadow changed owner or mode"
as atk "rm -f $A/app/atk.new"

echo "=== deploy: app/atk.prev -> /etc/cron.d/pwn"
t app deploy atk-test /root/testapp >/dev/null 2>&1 || true
as atk "ln -sf /etc/cron.d/pwn $A/app/atk.prev"
t app deploy atk-test /root/testapp 2>&1 | tail -1 || true
x test -e /etc/cron.d/pwn && fail "root wrote through the .prev symlink"
as atk "rm -f $A/app/atk.prev"

echo "=== .env -> the other site's .env"
as atk "rm -f $A/.env; ln -s /home/vic/htdocs/vic.test/.env $A/.env"
t app deploy atk-test /root/testapp 2>&1 | tail -1 || true
x grep -rq s3cret /etc/supervisor/conf.d/atk-test.conf && fail "the other site's secret is in atk's environment"
as atk "rm -f $A/.env; touch $A/.env"

echo "=== new site for an existing user: htdocs/new.test -> /etc"
as atk "ln -s /etc /home/atk/htdocs/new.test"
t site add --domain new.test --user atk --type static --skip-dns-check 2>&1 | tail -1 || true
[ "$(x stat -c '%U %a' /etc)" = "$etc" ] || fail "/etc changed owner or mode"
x test -e /etc/index.html && fail "starter file written into /etc"
t site list | grep -q new.test && t site rm new.test >/dev/null 2>&1 || true
as atk "rm -f /home/atk/htdocs/new.test"

echo "=== nginx: a symlink to another site's file"
t site add --domain s1.test --type static --skip-dns-check >/dev/null
t site add --domain s2.test --type static --skip-dns-check >/dev/null
x sh -c 'echo "PRIVATE of s2" > /home/s2/htdocs/s2.test/public/private.html; chown s2:s2 /home/s2/htdocs/s2.test/public/private.html; chmod 640 /home/s2/htdocs/s2.test/public/private.html'
as s1 "ln -s /home/s2/htdocs/s2.test/public/private.html /home/s1/htdocs/s1.test/public/steal.html"
sleep 1
x curl -s -H 'Host: s1.test' http://127.0.0.1/steal.html | grep -q PRIVATE && fail "nginx served another site's file"
x curl -s -H 'Host: s2.test' http://127.0.0.1/private.html | grep -q PRIVATE || fail "s2 can't serve its own file"

echo "=== site rm --files with a symlinked htdocs"
x sh -c 'mkdir -p /root/victim/s1.test && touch /root/victim/s1.test/keep'
as s1 "mv /home/s1/htdocs /home/s1/htdocs.real && ln -s /root/victim /home/s1/htdocs"
t site rm --files s1.test 2>&1 | tail -1 || true
x test -e /root/victim/s1.test/keep || fail "root deleted through the symlink"
as s1 "rm /home/s1/htdocs && mv /home/s1/htdocs.real /home/s1/htdocs"

echo "=== hostile SQL import"
t db create sec >/dev/null
x sh -c 'printf "CREATE TABLE t (i INT);\n\\\\! touch /root/pwned-by-sql\nsystem touch /root/pwned-by-sql\n" > /root/evil.sql'
t db import sec /root/evil.sql 2>&1 | tail -1 || true
x test -e /root/pwned-by-sql && fail "the SQL file ran a shell command"
t db drop sec

echo "=== admins don't become site users"
t user add boss --sudo --no-password >/dev/null
t site add --domain boss.test --user boss --no-app --skip-dns-check 2>&1 | grep -q "admin" || fail "a sudo user became a site user"
t user rm boss

echo "=== clean up"
for d in atk.test vic.test s2.test; do t site rm --user "$d" >/dev/null; done
x sh -c "gpasswd -d www-data s1; userdel -r s1" >/dev/null 2>&1 || true
x id s1 >/dev/null 2>&1 && fail "s1 left"
echo "PASS security debian $V"
