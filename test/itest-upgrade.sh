#!/bin/sh
# Integration test: a server an older tuimgmt set up (built from git, $OLD)
# with two sites that share a program name and grants that match too much.
# `tuimgmt repair` puts it right; then the rules that came with it are tried.
# In the container test/itest.sh left running, set up with PHP:
#   make build-all && test/itest.sh 13 --php && test/itest-upgrade.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
OLD=${OLD:-de5079b} # the parent of "Review fixes … tuimgmt repair" (93f2462)
B=$(mktemp -d); trap 'rm -rf "$B"' EXIT
mkdir "$B/src"; git archive "$OLD" | tar -x -C "$B/src"
(cd "$B/src" && CGO_ENABLED=0 go build -o "$B/old" ./cmd/tuimgmt)
CGO_ENABLED=0 go build -ldflags "-X main.version=v1" -o "$B/app" ./test/testapp
docker cp "$B/old" "$NAME":/root/tuimgmt-old
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
docker cp "$B/app" "$NAME":/root/app
x() { docker exec "$NAME" "$@"; }
prof='echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec "$@"'
t() { docker exec "$NAME" sh -c "$prof" sh tuimgmt "$@"; }
old() { docker exec "$NAME" sh -c "$prof" sh /root/tuimgmt-old "$@"; }
as() { u=$1; shift; x runuser -u "$u" -- sh -c "$*"; }
get() { x curl -s -H "Host: $1" "http://127.0.0.1$2"; }
fail() { echo "FAIL: $*"; exit 1; }
ALL="up-a.test up.a.test up-p.test up.p.test upx.test"
clean() {
	for d in $ALL; do t site rm --files --user --db "$d" >/dev/null 2>&1 || true; done
	for d in up_x upyx; do t db drop $d >/dev/null 2>&1 || true; t db user-rm $d >/dev/null 2>&1 || true; done
}
clean

echo "=== made by the old version"
old site add --domain up-a.test --user upa --skip-dns-check --db >/dev/null
old app deploy up-a-test /root/app >/dev/null
old site add --domain up.a.test --user upb --skip-dns-check >/dev/null
old site add --domain up-p.test --user upc --type php >/dev/null
old site add --domain up.p.test --user upd --type php >/dev/null
old db create up_x >/dev/null; old db create upyx >/dev/null
old db user-add up_x >/dev/null; old db grant up_x up_x >/dev/null
x mariadb -N -e "select Db from mysql.db where User='up_x'" | grep -qx 'up_x' || fail "the old version should write an open pattern"

echo "=== repair"
t repair --dry-run
t site list | grep -q up.a.test || fail "site list"
t repair
t repair | grep -qx '0 changes' || fail "the second repair changed something"
x nginx -t
x sh -c 'grep -L ":/var/lib/php/sessions/$" $(grep -l /up /etc/php/*/fpm/pool.d/*.conf)' | grep . && fail "a pool without the session folder"
x sh -c 'grep -l "tuimgmt-app" /etc/supervisor/conf.d/up-a-test*.conf | wc -l' | grep -qx 2 || fail "the two apps still share a program"
t app deploy up-a-test /root/app >/dev/null 2>&1 || true
t app deploy up-a-test-2 /root/app >/dev/null 2>&1 || true
sleep 2
for d in up-a.test up.a.test; do get $d / | grep -q 'testapp v1' || fail "$d: $(get $d /)"; done
for d in up-p up.p; do
	u=upc; [ $d = up.p ] && u=upd
	as $u "echo '<?php echo \"I am \".get_current_user().\" \".posix_geteuid();' > /home/$u/htdocs/$d.test/public/who.php"
	get $d.test /who.php | grep -q "I am $u $(x id -u $u)" || fail "$d.test: $(get $d.test /who.php)"
done
x mariadb -N -r -e "select Db from mysql.db where User='up_x'" | grep -qxF 'up\_x' || fail "grant not narrowed"

echo "=== deleting one of a pair leaves the other"
t site rm up.a.test >/dev/null; t site rm up.p.test >/dev/null
sleep 1
get up-a.test / | grep -q 'testapp v1' || get up-a.test / | grep -q testapp || fail "up-a.test died with up.a.test"
get up-p.test /who.php | grep -q "I am upc" || fail "up-p.test died with up.p.test"

echo "=== a grant is for one database"
PW=Abc123xyzQQ; x mariadb -e "ALTER USER up_x@localhost IDENTIFIED BY '$PW'"
m() { x mariadb -u up_x -p$PW "$@"; }
m up_x -e 'create table t (i int)' || fail "no access to its own database"
m upyx -e 'show tables' 2>/dev/null && fail "up_x reads upyx"
m -e 'create database upzx' 2>/dev/null && fail "up_x creates databases"
t db grant up_x up_x --read >/dev/null 2>&1 || t db grant up_x up_x >/dev/null
t db revoke up_x up_x >/dev/null
m up_x -e 'show tables' 2>/dev/null && fail "revoke didn't work"

echo "=== a symlinked htdocs or site folder serves nothing of others"
as upa "mkdir /home/upa/evil && ln -s /home/upc/htdocs/up-p.test /home/upa/evil/up-a.test"
t site edit up-a.test --static-path /static/ >/dev/null
as upa "echo ok > /home/upa/htdocs/up-a.test/public/ok.txt; mkdir -p /home/upa/htdocs/up-a.test/public/.git /home/upa/htdocs/up-a.test/public/.well-known; echo GITSECRET > /home/upa/htdocs/up-a.test/public/.git/config; echo wk > /home/upa/htdocs/up-a.test/public/.well-known/x"
sleep 1
get up-a.test /static/ok.txt | grep -qx ok || fail "static path"
get up-a.test /static/.well-known/x | grep -qx wk || fail ".well-known below the static path"
get up-a.test /static/.git/config | grep -q GITSECRET && fail "dotfiles below the static path are public"
as upa "mv htdocs htdocs.real 2>/dev/null || { cd /home/upa && mv htdocs htdocs.real; }; cd /home/upa; ln -s evil htdocs"
get up-a.test /static/who.php | grep -q 'get_current_user' && fail "the other site's PHP source is served"
as upa "cd /home/upa; rm htdocs; mv htdocs.real htdocs"
get up-a.test /static/ok.txt | grep -qx ok || fail "static path afterwards"

PRG=up-a-test-2 # the repair gave it that name
echo "=== deploy through a symlinked app folder"
x sh -c 'echo x > /home/upc/htdocs/up-p.test/up.new; mkdir -p /home/upc/htdocs/up-p.test/app; chown upc: /home/upc/htdocs/up-p.test/app'
BIN=$(x sh -c "sed -n 's/^command=//p' /etc/supervisor/conf.d/$PRG.conf | head -1 | tr -d '\"' | cut -d' ' -f1")
x sh -c "cp /root/app /home/upc/htdocs/up-p.test/app/$(basename "$BIN").new; chown root: /home/upc/htdocs/up-p.test/app/$(basename "$BIN").new"
as upa "cd /home/upa/htdocs/up-a.test; mv app app.real; ln -s /home/upc/htdocs/up-p.test/app app"
t app deploy "$PRG" 2>&1 | tail -1 || true
[ "$(x stat -c %U "/home/upc/htdocs/up-p.test/app/$(basename "$BIN").new")" = root ] || fail "root gave away a file in the other site's folder"
as upa "cd /home/upa/htdocs/up-a.test; rm app; mv app.real app"

echo "=== .env values reach the app as they are"
cat > "$B/env" <<'EOE'
E_HASH="a #b ;c"
E_QUOTE='x"y'
E_BACK='c:\d\n'
E_PCT='50%(x)s'
E_LAST=end
EOE
docker cp "$B/env" "$NAME":/root/env
x sh -c 'cat /root/env >> /home/upa/htdocs/up-a.test/.env'
t app restart "$PRG" >/dev/null
sleep 1
pid=$(x supervisorctl pid "$PRG")
x sh -c "tr '\\0' '\\n' < /proc/$pid/environ" > "$B/got"
for want in 'E_HASH=a #b ;c' 'E_QUOTE=x"y' 'E_BACK=c:\d\n' 'E_PCT=50%(x)s' 'E_LAST=end'; do
	grep -qxF "$want" "$B/got" || fail "environment lacks $want: $(grep ^E_ "$B/got")"
done

echo "=== fail2ban watches the new sites' logs"
x fail2ban-client status nginx-http-auth | grep -q up-a.test || fail "$(x fail2ban-client status nginx-http-auth)"

echo "=== one port, one site"
P=$(t site list | awk '/up-a.test/ {for(i=1;i<=NF;i++) if ($i ~ /^8[0-9][0-9][0-9]$/) print $i}' | head -1)
[ -n "$P" ] || P=$(x sh -c "sed -n 's/.*PORT=\"\([0-9]*\)\".*/\1/p' /etc/supervisor/conf.d/$PRG.conf")
t app stop "$PRG" >/dev/null
t site add --domain upx.test --port "$P" --skip-dns-check 2>&1 | grep -q 'used by the site up-a.test' || fail "port $P given twice"
t app start "$PRG" >/dev/null

echo "=== site nginx --dry-run writes nothing"
echo 'client_body_timeout 9s;' | docker exec -i "$NAME" tuimgmt site nginx up-a.test --set - --dry-run
x grep -rqs client_body_timeout /etc/nginx/tuimgmt/custom && fail "written in a dry run"

echo "=== commands wait for each other"
x sh -c 'flock /run/tuimgmt-change.lock sleep 4 & sleep 0.5; s=$(date +%s); tuimgmt site disable up-p.test 2>&1; e=$(date +%s); [ $((e-s)) -ge 2 ]' | grep -q 'waiting for another change' || fail "didn't wait"
t site enable up-p.test >/dev/null

echo "=== a site made again on its old folder gets the new password"
t site rm --db upx.test >/dev/null 2>&1 || true
t site add --domain upx.test --db --skip-dns-check >/dev/null
E=/home/upx/htdocs/upx.test/.env
as upx "echo KEEP=1 >> $E"
t site rm --db upx.test >/dev/null
t site add --domain upx.test --db --skip-dns-check >/dev/null
x grep -qx KEEP=1 $E || fail ".env was replaced"
[ "$(x grep -c '^DATABASE_URL=' $E)" = 1 ] || fail "$(x cat $E)"
url=$(x sed -n 's/^DATABASE_URL=//p' $E | tr -d "\"'"); cred=${url#*://}; pw=${cred#*:}; pw=${pw%%@*}
x mariadb -u "${cred%%:*}" -p"$pw" -e 'select 1' >/dev/null || fail "the password in .env doesn't work"
[ "$(x stat -c '%U %a' $E)" = "upx 600" ] || fail "mode of .env: $(x stat -c '%U %a' $E)"

echo "=== backups: only complete ones count"
x rm -rf /var/backups/tuimgmt/sites/upx.test
t backup run upx.test --keep 1 >/dev/null
good=$(x ls /var/backups/tuimgmt/sites/upx.test)
as upx "head -c 300M /dev/urandom > /home/upx/htdocs/upx.test/big"
x sh -c 'tuimgmt backup run upx.test --keep 1 >/dev/null 2>&1 & p=$!; sleep 2; kill -INT $p; wait $p' && fail "interrupted backup exits 0"
[ "$(x ls /var/backups/tuimgmt/sites/upx.test)" = "$good" ] || fail "left: $(x ls /var/backups/tuimgmt/sites/upx.test)"
as upx "rm /home/upx/htdocs/upx.test/big"
x usermod -l upgone upx
t backup run upx.test --keep 1 >/dev/null 2>&1 && fail "backup without the user exits 0"
x usermod -l upx upgone
[ "$(x ls /var/backups/tuimgmt/sites/upx.test)" = "$good" ] || fail "the good backup is gone"

echo "=== the setup finds nothing to change"
t setup --yes > "$B/setup"; grep -q -- '-> changed' "$B/setup" && { cat "$B/setup"; fail "setup changed something"; }
clean
echo "PASS upgrade debian $V"
