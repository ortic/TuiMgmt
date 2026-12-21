#!/bin/sh
# Integration test of site backups, in the container test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-backup.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
q() { t db query bak_test "$@" 2>&1; }
S=/home/bak/htdocs/bak.test

t site rm --files --user --db bak.test >/dev/null 2>&1 || true
x rm -rf /var/backups/tuimgmt/sites/bak.test
t site add --domain bak.test --user bak --db --no-app --static-path /files/ >/dev/null
x runuser -u bak -- sh -c "echo v1 > $S/public/page.txt; ln -s /etc/shadow $S/public/secret"
q "create table t (id int primary key, v varchar(10))" --write >/dev/null
q "insert into t values (1, 'one')" --write >/dev/null

echo "=== run"
t backup run bak.test
B=$(t backup list bak.test | awk '$1=="bak.test"{print $2; exit}')
[ -n "$B" ] || fail "no backup listed"
t backup list bak.test | grep -q 'files+database' || fail "not both parts"
D=/var/backups/tuimgmt/sites/bak.test/$B
x sh -c "[ \$(stat -c %a /var/backups/tuimgmt/sites) = 700 ] && [ \$(stat -c %a $D/files.tar.gz) = 600 ]" || fail "modes"
x sh -c "tar -tvzf $D/files.tar.gz | grep -q 'public/secret -> /etc/shadow'" || fail "symlink not stored as a link"
x sh -c "zcat $D/db.sql.gz | grep -q \"(1,'one')\"" || fail "row not in the dump"

echo "=== restore files and database"
x runuser -u bak -- sh -c "echo v2 > $S/public/page.txt"
q "delete from t" --write >/dev/null
t backup restore bak.test "$B" --files --db --replace
[ "$(x cat $S/public/page.txt)" = v1 ] || fail "file not restored"
x sh -c "ls -d /home/bak/htdocs/bak.test.before-restore-*" >/dev/null || fail "previous files not kept"
x sh -c "[ \$(stat -c %U $S/public/page.txt) = bak ] && [ \$(stat -c %a $S) = 750 ]" || fail "owner or mode of the restored folder"
q "select v from t where id=1" | grep -q one || fail "row not restored"
x sh -c "curl -s -H 'Host: bak.test' http://127.0.0.1/files/page.txt" | grep -q v1 || fail "site doesn't serve the restored file"

echo "=== keep"
for i in 1 2; do sleep 1; t backup run bak.test --keep 2 >/dev/null; done
[ "$(t backup list bak.test | grep -c '^bak.test ')" = 2 ] || fail "not pruned to 2"

echo "=== schedule"
t backup schedule on --keep 3
x systemctl is-enabled --quiet tuimgmt-backup.timer || fail "timer not enabled"
x systemctl start tuimgmt-backup.service || fail "scheduled run failed"
t backup list | grep -q 'last scheduled backup .*: ok' || fail "last run not ok"
[ "$(t backup list bak.test | grep -c '^bak.test ')" = 3 ] || fail "keep 3"
t backup schedule off
x test -e /etc/systemd/system/tuimgmt-backup.timer && fail "timer left"

echo "=== copy to another host (here: user bkp on this container over SSH)"
t user rm bkp >/dev/null 2>&1 || true
t user add bkp --no-password >/dev/null
t backup remote set bkp@127.0.0.1:/home/bkp/copies 2>&1 | grep -q 'authorized_keys' || fail "set without the key should explain"
t user key-add bkp "$(t backup remote key)" >/dev/null
t backup remote set bkp@127.0.0.1:/home/bkp/copies
t backup remote sync
n=$(ls_remote() { x sh -c 'ls /home/bkp/copies/bak.test | wc -l'; }; ls_remote)
[ "$n" = "$(t backup list bak.test | grep -c '^bak.test ')" ] || fail "copy has $n backups"
x sh -c '[ $(stat -c %U /home/bkp/copies/bak.test) = bkp ]' || fail "copy owner"
t backup run bak.test --keep 1 >/dev/null
t backup remote sync >/dev/null
[ "$(x sh -c 'ls /home/bkp/copies/bak.test | wc -l')" = 1 ] || fail "pruned backups not removed from the copy"
t backup remote set 'bkp@-oProxyCommand=touch$IFS/tmp/pwn:/x' 2>/dev/null && fail "option injection accepted"
x test -e /tmp/pwn && fail "ProxyCommand ran"
t backup schedule on --keep 2 >/dev/null
x systemctl start tuimgmt-backup.service || fail "scheduled run with copy failed"
x journalctl -u tuimgmt-backup --no-pager | grep -q 'copied to bkp@127.0.0.1' || fail "scheduled run didn't copy"
t backup schedule off >/dev/null
t backup remote off
t backup list | grep -q 'copied to' && fail "remote still set"
t user rm bkp >/dev/null

echo "=== restore into another site (the backup's own site deleted)"
ST=/home/bakst/htdocs/bakst.test
t site rm --files --user --db bakst.test >/dev/null 2>&1 || true
t site add --domain bakst.test --user bakst --db --no-app --static-path /files/ >/dev/null
q "create table t2 (v text)" --write >/dev/null
q "create definer=\`bak_test\`@\`localhost\` trigger t_bi before insert on t for each row set new.v = upper(new.v)" --write >/dev/null
q "insert into t2 values ('DEFINER=\`bak_test\`@\`localhost\`')" --write >/dev/null
sleep 1
t backup run bak.test >/dev/null
B=$(t backup list bak.test | awk '$1=="bak.test"{print $2; exit}')
STENV=$(x cat $ST/.env)
t site rm --files --user --db bak.test >/dev/null
x sh -c 'rm -rf /home/bak' 2>/dev/null || true
t backup restore bak.test "$B" --to nosuch.test --db 2>/dev/null && fail "restore into a missing site"
t backup restore bak.test "$B" --to bakst.test --files --db --replace >/dev/null
[ "$(x cat $ST/public/page.txt)" = v1 ] || fail "file not restored into the other site"
x sh -c "[ \$(stat -c %U $ST/public/page.txt) = bakst ] && [ \$(stat -c %a $ST) = 750 ]" || fail "owner or mode in the other site"
[ "$(x cat $ST/.env)" = "$STENV" ] || fail "the other site's .env was replaced"
x grep -q bak_test $ST/.env.from-bak.test || fail "the backup's .env not kept aside"
qs() { t db query bakst_test "$@" 2>&1; }
qs "select v from t where id=1" | grep -q one || fail "row not restored into the other site"
qs "select v from t2" | grep -qF 'DEFINER=`bak_test`@' || fail "a row's text was changed"
qs "select definer from information_schema.triggers where trigger_schema='bakst_test'" | grep -q 'bakst_test@localhost' || fail "definer not rewritten"
qs "insert into t values (2, 'two')" --write >/dev/null || fail "trigger doesn't run"
qs "select v from t where id=2" | grep -q TWO || fail "trigger didn't fire"
x sh -c "curl -s -H 'Host: bakst.test' http://127.0.0.1/files/page.txt" | grep -q v1 || fail "other site doesn't serve the restored file"
t site rm --files --user --db bakst.test >/dev/null
x sh -c 'rm -rf /home/bakst' 2>/dev/null || true

x test -d /var/backups/tuimgmt/sites/bak.test || fail "backups must outlive the site"
x rm -rf /var/backups/tuimgmt/sites/bak.test
echo "PASS backup debian $V"
