#!/bin/sh
# Integration test of restic snapshots of the sites (incremental), in the container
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
x runuser -u rst -- sh -c "head -c 40000000 /dev/urandom > $S/public/big.bin"
t backup run --all | grep -q 'restic snapshots made' || fail "run --all made no snapshot"

echo "=== --no-local: only restic snapshots, no archives"
before=$(x sh -c 'find /var/backups/tuimgmt/sites -mindepth 2 -maxdepth 2 | wc -l')
out=$(t backup run --all --no-local) || fail "run --all --no-local: $out"
echo "$out" | grep -q 'restic snapshots made' || fail "--no-local made no snapshot: $out"
[ "$(x sh -c 'find /var/backups/tuimgmt/sites -mindepth 2 -maxdepth 2 | wc -l')" = "$before" ] || fail "--no-local wrote an archive"
t backup schedule on --no-local | grep -q 'restic snapshots only' || fail "schedule --no-local"
x grep -q '"backup_no_local": *true' /etc/tuimgmt/state.json || fail "no_local not in state.json"
out=$(t backup run --all) || fail "run --all (no_local from state): $out"
[ "$(x sh -c 'find /var/backups/tuimgmt/sites -mindepth 2 -maxdepth 2 | wc -l')" = "$before" ] || fail "state's no_local ignored"
t backup schedule on --local >/dev/null || fail "schedule --local"
x grep -q backup_no_local /etc/tuimgmt/state.json && fail "--local left no_local"
t backup schedule off >/dev/null
t backup restic list rst.test
RSTAMP=$(t backup restic list rst.test | awk '$1=="rst.test"{print $2; exit}')
[ -n "$RSTAMP" ] || fail "no backup of rst.test in the repository"
t backup restic list rst.test | grep -q "^rst.test  *$RSTAMP  *files+database" || fail "files+database expected"

# the tar stream changes at its start; restic stores the chunk around that again (up to 8 MB)
echo "=== incremental: a small change adds little"
size() { x du -sb /srv/restic | awk '{print $1}'; }
S1=$(size)
x runuser -u rst -- sh -c "echo v1b > $S/public/other.txt"
sleep 1
t backup restic sync | grep -q 'restic snapshots made' || fail "sync"
S2=$(size)
echo "repository grew by $((S2 - S1)) bytes (site holds 40 MB)"
[ $((S2 - S1)) -lt 10000000 ] || fail "second snapshot not incremental: grew by $((S2 - S1))"
[ "$(t backup restic list rst.test | grep -c '^rst.test ')" = 2 ] || fail "two backups expected"

echo "=== a source that fails leaves no snapshot"
x chmod 000 $S
sleep 1
t backup restic sync >/dev/null 2>&1 && fail "sync with an unreadable site succeeded"
x chmod 750 $S
[ "$(t backup restic list rst.test | grep -c '^rst.test ')" = 2 ] || fail "failed snapshot was kept"

echo "=== fetch from the repository and restore"
x rm -rf "$B"
x runuser -u rst -- sh -c "echo v2 > $S/public/page.txt"
q "delete from t" --write >/dev/null
t backup restic fetch rst.test "$RSTAMP"
x sh -c "[ \$(stat -c %a $B/$RSTAMP) = 700 ] && [ \$(stat -c %a $B/$RSTAMP/files.tar.gz) = 600 ] && [ -s $B/$RSTAMP/db.sql.gz ]" || fail "modes after fetch"
x sh -c "ls -d $B/*.partial 2>/dev/null" && fail "partial folder left"
t backup restore rst.test "$RSTAMP" --files --db --replace >/dev/null
[ "$(x cat $S/public/page.txt)" = v1 ] || fail "file not restored"
x test -e $S/public/other.txt && fail "file of the later snapshot restored"
x cmp -s $S/public/big.bin "$(x sh -c "ls -d $S.before-restore-* | head -n1")/public/big.bin" || fail "big file differs"
q "select v from t where id=1" | grep -q one || fail "row not restored"
t backup restic fetch '../../etc' "$RSTAMP" 2>/dev/null && fail "path in domain accepted"
t backup restic fetch rst.test 20200101-000000 2>/dev/null && fail "missing backup fetched"

echo "=== snapshots of the tar.gz files (older versions) still fetch"
t backup run rst.test >/dev/null
x sh -c 'set -a; . /etc/tuimgmt/restic.env; set +a; restic backup --quiet --tag tuimgmt --host tuimgmt /var/backups/tuimgmt/sites'
OLD=$(t backup restic snapshots | awk '/older version/{print $1}' | tail -n1)
[ -n "$OLD" ] || fail "old snapshot not listed"
STAMP=$(t backup list rst.test | awk '$1=="rst.test" && $2!="'"$RSTAMP"'"{print $2; exit}')
t backup restic ls "$OLD" | grep -qx "rst.test $STAMP" || fail "backup not in the old snapshot"
x rm -rf "$B/$STAMP"
t backup restic fetch "$OLD" rst.test "$STAMP" >/dev/null
x test -s "$B/$STAMP/files.tar.gz" || fail "old fetch"
x test -e /var/backups/tuimgmt/.restic-fetch && fail "temporary folder left"
t backup restic fetch '--x' rst.test "$STAMP" 2>/dev/null && fail "option as snapshot accepted"
x sh -c "rm -rf $S.before-restore-*"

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
x journalctl -u tuimgmt-backup --no-pager | grep -q 'restic snapshots made' || fail "scheduled run made no snapshot"
[ "$(t backup restic list rst.test | grep -c '^rst.test ')" = 1 ] || fail "sftp snapshot"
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
