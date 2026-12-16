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

echo "=== remove users, then off"
t site auth pw.test rm anna >/dev/null
want 401 -u 'anna:new one' || fail "removed user still let in"
t site auth pw.test rm ben >/dev/null
want 200 || fail "last user removed, still protected"
x test -e /etc/nginx/tuimgmt/auth/pw.test.htpasswd && fail "htpasswd left after the last user"
echo pw | t site auth pw.test add c --password - >/dev/null
t site auth pw.test off >/dev/null
want 200 || fail "off"

echo "=== delete removes the file"
echo pw | t site auth pw.test add c --password - >/dev/null
t site rm --files --user pw.test >/dev/null
x test -e /etc/nginx/tuimgmt/auth/pw.test.htpasswd && fail "htpasswd left after site rm"
echo "auth: all ok"
