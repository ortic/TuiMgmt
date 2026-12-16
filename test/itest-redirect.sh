#!/bin/sh
# Integration test: redirect sites (no user, no folder):
#   make build-all && test/itest.sh 13 && test/itest-redirect.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec -i "$NAME" sh -c \
  'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
loc() { x curl -s -o /dev/null -w '%{http_code} %{redirect_url}' -H "Host: $1" "http://127.0.0.1$2" || true; }
want() { for i in 1 2 3 4 5; do r=$(loc "$1" "$2"); [ "$r" = "$3" ] && return 0; sleep 1; done; echo "got: $r, want: $3"; return 1; }
t site rm old.test >/dev/null 2>&1 || true

echo "=== a redirect keeps the path"
t site add --domain old.test --aliases www.old.test --type redirect --target HTTPS://New.Example.com/
want old.test '/a/b?c=1' '301 https://new.example.com/a/b?c=1' || fail "redirect with path"
want www.old.test / '301 https://new.example.com/' || fail "alias"
x id old 2>/dev/null && fail "a user was made"
x test -e /home/old && fail "a home was made"
x sh -c 'mkdir -p /var/www/acme/.well-known/acme-challenge; echo tok > /var/www/acme/.well-known/acme-challenge/r'
r=$(x curl -s -H 'Host: old.test' http://127.0.0.1/.well-known/acme-challenge/r || true)
[ "$r" = tok ] || fail "acme challenge redirected: $r"
t site list | grep -q '^old.test *redirect' || fail "site list"

echo "=== refused"
t site add --domain bad.test --type redirect --target 'https://x.test/;return 200 hi' 2>/dev/null && fail "accepted an injected target"
t site add --domain bad.test --type redirect --target https://bad.test/x 2>/dev/null && fail "accepted a loop"
t site add --domain bad.test --type redirect --target https://x.test --db 2>/dev/null && fail "accepted a database"
x test -e /etc/nginx/sites-available/bad.test.conf && fail "conf of a refused site"
t backup run old.test 2>/dev/null && fail "backup of a redirect"
t task add old.test x --schedule hourly --command true 2>/dev/null && fail "task on a redirect"
t site attach old.test redis 2>/dev/null && fail "attach to a redirect"

echo "=== change: drop the path, temporary, new target"
t site edit old.test --drop-path yes --temporary yes >/dev/null
want old.test /a/b '302 https://new.example.com/' || fail "drop path + 302"
t site edit old.test --target https://other.example.com/blog --drop-path no --temporary no >/dev/null
want old.test /a '301 https://other.example.com/blog/a' || fail "new target"
t site edit old.test --port 9000 2>/dev/null && fail "accepted a port for a redirect"
t site edit old.test --target 'javascript:alert(1)' 2>/dev/null && fail "accepted a javascript: target"
want old.test /a '301 https://other.example.com/blog/a' || fail "target changed by a refused edit"

echo "=== password and allowed addresses"
t site edit old.test --allow 203.0.113.7 >/dev/null
want old.test /a '403 ' || fail "address that isn't allowed"
echo pw | t site auth old.test add anna --password - >/dev/null
want old.test /a '401 ' || fail "no password asked"
r=$(x curl -s -o /dev/null -w '%{http_code} %{redirect_url}' -u anna:pw -H 'Host: old.test' 'http://127.0.0.1/a%20b?c=1')
[ "$r" = '301 https://other.example.com/blog/a%20b?c=1' ] || fail "with the password: $r"
t site auth old.test off >/dev/null
t site edit old.test --allow none >/dev/null
want old.test /a '301 https://other.example.com/blog/a' || fail "open again"

echo "=== off and on, delete"
t site disable old.test >/dev/null
for i in 1 2 3 4 5; do r=$(loc old.test /); case "$r" in 301*) sleep 1;; *) break;; esac; done
case "$r" in 301*) fail "disabled site still redirects";; esac
t site enable old.test >/dev/null
want old.test / '301 https://other.example.com/blog/' || fail "enable"
t site rm --files --user old.test >/dev/null
x test -e /etc/nginx/sites-available/old.test.conf && fail "conf left"
echo "redirect: all ok"
