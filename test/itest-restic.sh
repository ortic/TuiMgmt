#!/bin/sh
# Integration test of restic snapshots of the backups, in the container
# test/itest.sh left running (ITEST_NAME picks another container):
#   make build-all && test/itest.sh 13 && test/itest-restic.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
q() { t db query rst_test "$@" 2>&1; }
S=/home/rst/htdocs/rst.test
B=/var/backups/tuimgmt/sites/rst.test

cleanup() {
  t backup restic off >/dev/null 2>&1 || true
  t site rm --files --user --db rst.test >/dev/null 2>&1 || true
  t user rm rbk >/dev/null 2>&1 || true
  x rm -rf /srv/restic '/srv/restic;id' "$B" /etc/tuimgmt/restic.pass /root/.cache/restic /var/cache/restic
}
cleanup
t site add --domain rst.test --user rst --db --no-app --static-path /files/ >/dev/null
x runuser -u rst -- sh -c "echo v1 > $S/public/page.txt"
q "create table t (id int primary key, v varchar(10))" --write >/dev/null
q "insert into t values (1, 'one')" --write >/dev/null

echo "=== local repository"
t backup restic set '/srv/restic;id' 2>/dev/null && fail "bad repository accepted"
t backup restic set /var/backups/tuimgmt/sites/x 2>/dev/null && fail "repository inside the backups accepted"
t backup restic set /srv/restic
x sh -c 'command -v restic' >/dev/null || fail "restic not installed"
x sh -c '[ $(stat -c %a /etc/tuimgmt/restic.env) = 600 ] && [ $(stat -c %a /etc/tuimgmt/restic.pass) = 600 ]' || fail "modes of the secrets"
x test -f /srv/restic/config || fail "repository not made"
[ "$(t backup restic password | wc -c)" -gt 40 ] || fail "password"
x cat /etc/tuimgmt/state.json | grep -q '"backup_restic": "/srv/restic"' || fail "state"
t backup run --all | grep -q 'restic snapshot made' || fail "run --all made no snapshot"
[ "$(t backup restic snapshots | grep -c '^[0-9a-f]\{8\}  ')" = 1 ] || fail "one snapshot expected"
STAMP=$(t backup list rst.test | awk '$1=="rst.test"{print $2; exit}')
t backup restic ls latest | grep -qx "rst.test $STAMP" || fail "backup not in the snapshot"

echo "=== fetch from the snapshot and restore"
x rm -rf "$B"
x runuser -u rst -- sh -c "echo v2 > $S/public/page.txt"
q "delete from t" --write >/dev/null
t backup restic fetch latest rst.test "$STAMP"
x sh -c "[ \$(stat -c %a $B/$STAMP) = 700 ] && [ \$(stat -c %a $B/$STAMP/files.tar.gz) = 600 ]" || fail "modes after fetch"
x test -e /var/backups/tuimgmt/.restic-fetch && fail "temporary folder left"
t backup restore rst.test "$STAMP" --files --db --replace >/dev/null
[ "$(x cat $S/public/page.txt)" = v1 ] || fail "file not restored"
q "select v from t where id=1" | grep -q one || fail "row not restored"
t backup restic fetch latest '../../etc' "$STAMP" 2>/dev/null && fail "path in domain accepted"
t backup restic fetch '--x' rst.test "$STAMP" 2>/dev/null && fail "option as snapshot accepted"

echo "=== a repository with another password is refused, the setting stays"
x cp /etc/tuimgmt/restic.pass /root/pass.keep
x sh -c 'echo wrong > /etc/tuimgmt/restic.pass'
x cp /etc/tuimgmt/restic.env /root/env.keep
t backup restic set /srv/restic 2>/dev/null && fail "wrong password accepted"
x cmp -s /etc/tuimgmt/restic.env /root/env.keep || fail "setting changed after a failed set"
x sh -c 'mv /root/pass.keep /etc/tuimgmt/restic.pass; rm /root/env.keep'

echo "=== sftp (user rbk on this container), the scheduled run"
t user add rbk --no-password >/dev/null
t user key-add rbk "$(t backup remote key)" >/dev/null
x rm -f /etc/tuimgmt/restic.pass   # a new repository gets a new password
t backup restic set sftp:rbk@127.0.0.1:/home/rbk/repo
x test -f /home/rbk/repo/config || fail "sftp repository not made"
x sh -c '[ $(stat -c %U /home/rbk/repo/config) = rbk ]' || fail "owner on the target"
t backup schedule on >/dev/null
x systemctl start tuimgmt-backup.service || fail "scheduled run with restic failed"
x journalctl -u tuimgmt-backup --no-pager | grep -q 'restic snapshot made' || fail "scheduled run made no snapshot"
[ "$(t backup restic snapshots | grep -c '^[0-9a-f]\{8\}  ')" = 1 ] || fail "sftp snapshot"
x sh -c 'grep -rl "$(cat /etc/tuimgmt/restic.pass)" /var/log/tuimgmt.log /var/log/journal 2>/dev/null' && fail "password in a log"
t backup schedule off >/dev/null
t backup restic set 'sftp:rbk@-oProxyCommand=touch$IFS/tmp/pwn:/x' 2>/dev/null && fail "option injection accepted"
x test -e /tmp/pwn && fail "ProxyCommand ran"

echo "=== off"
t backup restic off
x test -e /etc/tuimgmt/restic.env && fail "settings left"
x test -e /etc/tuimgmt/restic.pass || fail "password must stay"
t backup run rst.test >/dev/null
t backup run --all | grep -q 'restic' && fail "snapshot while off"
cleanup
echo "PASS restic debian $V"
