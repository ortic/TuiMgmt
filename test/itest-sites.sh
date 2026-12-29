#!/bin/sh
# Integration test of sites and apps, in the container test/itest.sh left
# running (the server is set up there):
#   make build-all && test/itest.sh 13 && test/itest-sites.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
B=$(mktemp -d)
for v in v1 v2; do CGO_ENABLED=0 go build -ldflags "-X main.version=$v" -o "$B/$v" ./test/testapp; done
CGO_ENABLED=0 go build -ldflags "-X main.broken=yes" -o "$B/broken" ./test/testapp
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
# Not /tmp: Debian 13 mounts a tmpfs there, docker cp would write below it.
for f in v1 v2 broken; do docker cp "$B/$f" "$NAME:/root/$f"; done
rm -rf "$B"

x() { docker exec "$NAME" "$@"; }
# See itest.sh: run under Docker's AppArmor profile.
t() { x sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
# nginx reloads in the background: retry briefly until it answers.
get() { for _ in 1 2 3 4 5 6; do r=$(x curl -s -H "Host: $1" "http://127.0.0.1$2" || true); [ -n "$r" ] && break; sleep 0.5; done; echo "$r"; }
fail() { echo "FAIL: $*"; exit 1; }

echo "=== proxy site with app"
t site add --domain shop.test --aliases www.shop.test --health /health --static-path /static/
t site list
x sh -c 'echo GREETING=hello >> /home/shop/htdocs/shop.test/.env'
t app list
code=$(x curl -s -o /dev/null -w '%{http_code}' -H 'Host: shop.test' http://127.0.0.1/)
[ "$code" = 502 ] || fail "no app yet: want 502, got $code"

echo "=== deploy v1, v2"
t app deploy shop-test /root/v1
get shop.test / | grep -q 'testapp v1 greeting=hello host=shop.test proto=http' || fail "v1: $(get shop.test /)"
t app deploy shop-test /root/v2
get www.shop.test / | grep -q 'testapp v2' || fail "v2: $(get www.shop.test /)"

echo "=== deploy a broken build: must roll back"
if t app deploy shop-test /root/broken; then fail "broken deploy succeeded"; fi
get shop.test / | grep -q 'testapp v2' || fail "after rollback: $(get shop.test /)"
x ls -la /home/shop/htdocs/shop.test/app

echo "=== deploy from stdin, manual rollback and forward again"
tin() { f=$1; shift; x sh -c 'f=$1; shift; echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@" < "$f"' sh "$f" "$@"; }
tin /dev/null app deploy shop-test - 2>/dev/null && fail "empty stdin deployed"
tin /root/v1 app deploy shop-test -
get shop.test / | grep -q 'testapp v1' || fail "stdin deploy: $(get shop.test /)"
t app rollback shop-test
get shop.test / | grep -q 'testapp v2' || fail "rollback: $(get shop.test /)"
t app rollback shop-test
get shop.test / | grep -q 'testapp v1' || fail "forward again: $(get shop.test /)"
x sh -c 'ls /home/shop/htdocs/shop.test/app/*.swap' 2>/dev/null && fail "swap file left"

echo "=== static files of the proxy site"
x sh -c 'echo css > /home/shop/htdocs/shop.test/public/a.css && chown shop:shop /home/shop/htdocs/shop.test/public/a.css'
[ "$(get shop.test /static/a.css)" = css ] || fail "static: $(get shop.test /static/a.css)"
code=$(x curl -s -o /dev/null -w '%{http_code}' -H 'Host: shop.test' http://127.0.0.1/.env)
[ "$code" = 404 ] || fail ".env must be denied, got $code"

echo "=== static site, same user"
t site add --domain docs.test --user shop --type static
get docs.test / | grep -q '<h1>docs.test</h1>' || fail "static site: $(get docs.test /)"
t site disable docs.test
sleep 2
code=$(x curl -s -o /dev/null -w '%{http_code}' -H 'Host: docs.test' http://127.0.0.1/ || true)
[ "$code" = 000 ] || fail "disabled site should hit the catch-all, got $code"
if t site rm --user shop.test; then fail "user still has docs.test, rm --user must fail"; fi

if x sh -c 'ls /etc/php/*/fpm/pool.d' >/dev/null 2>&1; then
  echo "=== PHP site (setup ran with --php)"
  t site add --domain php.test --type php
  get php.test / | grep -q 'Hello from php.test' || fail "php: $(get php.test /)"
  x test -S /run/php/php-test.sock || fail "no pool socket"
  # Concrete CMS checks the session folder itself; a second visit brings the session back.
  x runuser -u php -- sh -c 'cat > /home/php/htdocs/php.test/public/s.php <<"E"
<?php error_reporting(E_ALL); ini_set("display_errors", "1");
$d = ini_get("session.save_path"); if (!is_dir($d)) echo "no session folder ";
ini_set("session.save_path", $d); session_name("ITEST"); session_start();
$_SESSION["n"] = ($_SESSION["n"] ?? 0) + 1; echo "visit ", $_SESSION["n"], @scandir($d) ? " LISTED" : "";
E'
  for i in 1 2 3; do r=$(x curl -s -c /tmp/jar -b /tmp/jar -H 'Host: php.test' http://127.0.0.1/s.php); [ "$r" = "visit $i" ] || fail "session: $r"; done
  t site rm --user php.test
fi

echo "=== remove everything"
t site rm --files docs.test
t site rm --user shop.test
x id shop 2>/dev/null && fail "user shop still exists"
x test ! -e /etc/supervisor/conf.d/shop-test.conf || fail "supervisor conf left"
x nginx -t
t site list
echo "PASS sites debian $V"
