#!/bin/sh
# Integration test: changing a site after it was made (names, www redirect,
# app port, static path), with HTTPS from Pebble like itest-certs.sh:
#   make build-all && test/itest.sh 13 && test/itest-edit.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker network create tuimgmt-net >/dev/null 2>&1 || true
# a stopped one (left by an interrupted run) is started again
if ! docker start tuimgmt-pebble >/dev/null 2>&1; then
  docker run -d --name tuimgmt-pebble --network tuimgmt-net --network-alias pebble \
    -e PEBBLE_VA_ALWAYS_VALID=1 -e PEBBLE_WFE_NONCEREJECT=0 ghcr.io/letsencrypt/pebble:latest >/dev/null
  sleep 2
fi
docker network connect tuimgmt-net "$NAME" 2>/dev/null || true
CGO_ENABLED=0 go build -ldflags "-X main.version=v1" -o bin/testapp ./test/testapp
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
docker cp bin/testapp "$NAME":/root/testapp
x() { docker exec "$NAME" "$@"; }
t() { docker exec -e TUIMGMT_ACME_SERVER=https://pebble:14000/dir "$NAME" sh -c \
  'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
loc() { x curl -sk -o /dev/null -w '%{http_code} %{redirect_url}' "$@" || true; }
retry() { for i in 1 2 3 4 5; do r=$(loc "$@"); [ "$r" = "$WANT" ] && return 0; sleep 1; done; echo "got: $r, want: $WANT"; return 1; }
t site rm --files --user ed.test >/dev/null 2>&1 || true

echo "=== proxy site, then a www alias with redirect"
t site add --domain ed.test --skip-dns-check >/dev/null
t app deploy ed-test /root/testapp >/dev/null
t site edit ed.test --aliases www.ed.test --redirect-to www.ed.test
WANT="301 http://www.ed.test/x?y=1" retry -H 'Host: ed.test' 'http://127.0.0.1/x?y=1' || fail "http redirect to www"
WANT="200 " retry -H 'Host: www.ed.test' http://127.0.0.1/ || fail "www itself"
x sh -c 'echo tok > /var/www/acme/.well-known/acme-challenge/e'
WANT="200 " retry -H 'Host: ed.test' http://127.0.0.1/.well-known/acme-challenge/e || fail "acme challenge must not redirect"
t site edit ed.test --redirect-to evil.test 2>/dev/null && fail "accepted a foreign redirect target"

echo "=== HTTPS, then a new name extends the certificate"
t site https --skip-dns-check ed.test >/dev/null
WANT="301 https://www.ed.test/a" retry --resolve ed.test:443:127.0.0.1 https://ed.test/a || fail "https redirect to www"
WANT="301 https://www.ed.test/a" retry -H 'Host: ed.test' http://127.0.0.1/a || fail "http to https www in one step"
t site edit ed.test --aliases www.ed.test,shop.ed.test --skip-dns-check
x openssl x509 -noout -text -in /etc/letsencrypt/live/ed.test/cert.pem | grep -q 'DNS:shop.ed.test' || fail "certificate not extended"
t site edit ed.test --redirect-to none
WANT="200 " retry --resolve ed.test:443:127.0.0.1 https://ed.test/ || fail "redirect not removed"

echo "=== app port and static path"
t site edit ed.test --port 8123 --static-path /assets/
x sh -c 'echo asset > /home/ed/htdocs/ed.test/public/a.txt; chown ed:ed /home/ed/htdocs/ed.test/public/a.txt'
x grep -q 'PORT="8123"' /etc/supervisor/conf.d/ed-test.conf || fail "supervisor port"
for i in 1 2 3 4 5 6; do x ss -ltn | grep -q ':8123 ' && break; sleep 1; done
x ss -ltn | grep -q ':8123 ' || fail "app not on the new port"
x curl -sk --resolve ed.test:443:127.0.0.1 https://ed.test/ | grep -q 'testapp v1' || fail "proxy to the new port"
x curl -sk --resolve ed.test:443:127.0.0.1 https://ed.test/assets/a.txt | grep -q asset || fail "static path"
t site edit ed.test --port 22 2>/dev/null && fail "accepted port 22"

t site rm --user ed.test >/dev/null
echo "=== own nginx directives"
t site add --domain own.test --type static >/dev/null
printf 'add_header X-Own yes always;\nlocation = /moved { return 301 /new; }\n' > /tmp/own.conf
docker cp /tmp/own.conf "$NAME":/root/own.conf
t site nginx own.test --set /root/own.conf
sleep 1
x curl -sI -H 'Host: own.test' http://127.0.0.1/ | grep -qi '^x-own: yes' || fail "own header missing"
x curl -sI -H 'Host: own.test' http://127.0.0.1/moved | grep -q ' 301' || fail "own location missing"
echo 'this is not nginx' | docker exec -i "$NAME" tuimgmt site nginx own.test --set - 2>/dev/null && fail "broken directives accepted"
t site nginx own.test | grep -q 'X-Own' || fail "previous directives not kept"
x nginx -t 2>/dev/null || fail "nginx config broken"
t site rm --files --user own.test >/dev/null
x test -e /etc/nginx/tuimgmt/custom/own.test/site.conf && fail "custom file left"
echo "PASS edit debian $V"
