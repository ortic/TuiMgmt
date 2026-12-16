#!/bin/sh
# Integration test: password protection (HTTP basic auth) of a site:
#   make build-all && test/itest.sh 13 && test/itest-auth.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec -i "$NAME" sh -c \
  'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
code() { x curl -s -o /dev/null -w '%{http_code}' -H 'Host: pw.test' "$@" http://127.0.0.1/ || true; }
want() { w=$1; shift; for i in 1 2 3 4 5; do r=$(code "$@"); [ "$r" = "$w" ] && return 0; sleep 1; done; echo "got $r, want $w"; return 1; }
t site rm --files --user pw.test >/dev/null 2>&1 || true

echo "=== protect a static site"
t site add --domain pw.test --type static >/dev/null
x sh -c 'echo hi > /home/pw/htdocs/pw.test/public/index.html; chown pw:pw /home/pw/htdocs/pw.test/public/index.html'
want 200 || fail "site not served"
echo 'correct horse' | t site auth pw.test add anna --password - >/dev/null
want 401 || fail "no password asked"
want 401 -u 'anna:wrong' || fail "wrong password let in"
want 200 -u 'anna:correct horse' || fail "right password refused"
[ "$(x stat -c '%U:%G %a' /etc/nginx/tuimgmt/auth/pw.test.htpasswd)" = "root:www-data 640" ] || fail "htpasswd owner/mode"
x grep -q '^anna:\$6\$' /etc/nginx/tuimgmt/auth/pw.test.htpasswd || fail "hash format"

echo "=== certificate checks get through"
x sh -c 'mkdir -p /var/www/acme/.well-known/acme-challenge; echo tok > /var/www/acme/.well-known/acme-challenge/pw'
r=$(x curl -s -H 'Host: pw.test' http://127.0.0.1/.well-known/acme-challenge/pw || true)
[ "$r" = tok ] || fail "acme challenge behind the password: $r"

echo "=== generated password, a second user, a new password"
out=$(t site auth pw.test add ben) || fail "add ben"
pw=$(echo "$out" | sed -n 's/^password of ben: //p')
[ -n "$pw" ] || fail "no generated password in: $out"
want 200 -u "ben:$pw" || fail "generated password refused"
echo 'new one' | t site auth pw.test add anna --password - >/dev/null
want 401 -u 'anna:correct horse' || fail "old password still works"
want 200 -u 'anna:new one' || fail "new password refused"
[ "$(t site auth pw.test list | tr '\n' ' ')" = "anna ben " ] || fail "list"
t site auth pw.test add 'bad:name' --password x 2>/dev/null && fail "accepted a name with :"

echo "=== changing the site keeps the protection"
t site edit pw.test --aliases www.pw.test >/dev/null
want 401 || fail "protection lost after edit"

echo "=== allowed addresses skip the password, others still need it"
t site edit pw.test --allow 127.0.0.1,10.0.0.0/8 >/dev/null
want 200 || fail "allowed address asked for a password"
x grep -q 'satisfy any;' /etc/nginx/sites-available/pw.test.conf || fail "satisfy any"
t site edit pw.test --allow '1.2.3.4;deny all' 2>/dev/null && fail "accepted an injected directive"
t site edit pw.test --allow 203.0.113.7 >/dev/null
want 401 || fail "other address without password"
want 200 -u 'anna:new one' || fail "other address with password"
x sh -c 'echo SECRET > /home/pw/htdocs/pw.test/public/.env; chown pw:pw /home/pw/htdocs/pw.test/public/.env'
x curl -s -u 'anna:new one' -H 'Host: pw.test' http://127.0.0.1/.env | grep -q SECRET && fail "dotfile served to a password user"
t site auth pw.test off --dry-run >/dev/null
want 401 || fail "--dry-run turned the protection off"
t site edit pw.test --allow none >/dev/null
x grep -q 'satisfy any' /etc/nginx/sites-available/pw.test.conf && fail "allow list not removed"

echo "=== remove users, then off"
t site auth pw.test rm anna >/dev/null
want 401 -u 'anna:new one' || fail "removed user still let in"
t site auth pw.test rm ben >/dev/null 2>&1 && fail "the last user was removed"
want 401 || fail "open after removing the last user"
echo pw | t site auth pw.test add c --password - >/dev/null
t site auth pw.test off >/dev/null
want 200 || fail "off"
x test -e /etc/nginx/tuimgmt/auth/pw.test.htpasswd && fail "htpasswd left after off"

echo "=== allow list alone: others get 403, certificate checks still pass"
t site edit pw.test --allow 203.0.113.0/24 >/dev/null
want 403 || fail "not allowed address let in"
r=$(x curl -s -H 'Host: pw.test' http://127.0.0.1/.well-known/acme-challenge/pw || true)
[ "$r" = tok ] || fail "acme challenge behind the allow list: $r"
t site edit pw.test --allow "" >/dev/null 2>&1 && fail "an empty --allow was accepted"
want 403 || fail "open after an empty --allow"
t site edit pw.test --allow none >/dev/null
want 200 || fail "allow list off"

echo "=== the app doesn't get the password, but other tokens"
t site rm --files --user pwp.test >/dev/null 2>&1 || true
t site add --domain pwp.test --type php >/dev/null
x sh -c 'echo "<?php echo json_encode([\$_SERVER[\"HTTP_AUTHORIZATION\"] ?? \"\", \$_SERVER[\"PHP_AUTH_PW\"] ?? \"\"]);" > /home/pwp/htdocs/pwp.test/public/h.php; chown pwp: /home/pwp/htdocs/pwp.test/public/h.php'
echo geheim | t site auth pwp.test add anna --password - >/dev/null
h() { x curl -s -H 'Host: pwp.test' "$@" http://127.0.0.1/h.php; }
sleep 1
[ "$(h -u anna:geheim)" = '["",""]' ] || fail "PHP got: $(h -u anna:geheim)"
t site edit pwp.test --allow 127.0.0.1 >/dev/null; sleep 1
[ "$(h -H 'Authorization: Bearer abc')" = '["Bearer abc",""]' ] || fail "bearer token: $(h -H 'Authorization: Bearer abc')"
t site rm --files --user pwp.test >/dev/null

echo "=== delete removes the file"
echo pw | t site auth pw.test add c --password - >/dev/null
t site rm --files --user pw.test >/dev/null
x test -e /etc/nginx/tuimgmt/auth/pw.test.htpasswd && fail "htpasswd left after site rm"
echo "auth: all ok"
