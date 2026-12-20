#!/bin/sh
# Integration test of HTTPS, in the container test/itest.sh left running.
# Certificates come from Pebble (Let's Encrypt's test CA) on a Docker
# network, set to accept every challenge:
#   make build-all && test/itest.sh 13 && test/itest-certs.sh 13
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

B=$(mktemp -d)
CGO_ENABLED=0 go build -ldflags "-X main.version=v1" -o "$B/v1" ./test/testapp
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
docker cp "$B/v1" "$NAME:/root/v1"
rm -rf "$B"

x() { docker exec "$NAME" "$@"; }
t() { docker exec -e TUIMGMT_ACME_SERVER=https://pebble:14000/dir "$NAME" sh -c \
  'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
code() { x curl -sk -o /dev/null -w '%{http_code}' "$@" || true; }
https() { x curl -sk --resolve "$1:443:127.0.0.1" "https://$1$2"; }
fail() { echo "FAIL: $*"; exit 1; }

echo "=== static site with HTTPS from the start"
t site add --domain secure.test --aliases www.secure.test --type static --https --hsts --skip-dns-check
sleep 1
https secure.test / | grep -q '<h1>secure.test</h1>' || fail "https: $(https secure.test /)"
https www.secure.test / | grep -q 'secure.test' || fail "alias not in the certificate"
[ "$(code -H 'Host: secure.test' http://127.0.0.1/x)" = 301 ] || fail "http should redirect"
x curl -skI --resolve secure.test:443:127.0.0.1 https://secure.test/ | grep -qi strict-transport-security || fail "no HSTS"
x sh -c 'echo tok > /var/www/acme/.well-known/acme-challenge/t'
[ "$(code -H 'Host: secure.test' http://127.0.0.1/.well-known/acme-challenge/t)" = 200 ] || fail "acme challenge must stay on http"
x test -x /etc/letsencrypt/renewal-hooks/deploy/tuimgmt-reload-nginx || fail "no renewal hook"
t cert list | grep -q '^secure.test ' || fail "cert list"
t cert test secure.test

echo "=== HTTPS off and on again"
t site nohttps --delete-cert secure.test
sleep 1
[ "$(code -H 'Host: secure.test' http://127.0.0.1/)" = 200 ] || fail "http after nohttps"
t cert list | grep -q '^secure.test ' && fail "cert should be deleted"
t site https --skip-dns-check secure.test
sleep 1
https secure.test / | grep -q 'secure.test' || fail "https again"
t site https secure.test 2>&1 | grep -q 'DNS' || fail "the DNS check should refuse .test names"

echo "=== proxy site: the app sees https"
t site add --domain api.test --health /health
t app deploy api-test /root/v1
t site https --skip-dns-check api.test
sleep 1
https api.test / | grep -q 'testapp v1 .*proto=https' || fail "proxy: $(https api.test /)"

echo "=== remove"
t site rm --files secure.test
t site rm --user api.test
t cert list
t cert list | grep -q '\.test ' && fail "certs left"
x nginx -t

echo "=== result of the last automatic renewal (certbot.service failing on purpose)"
x systemctl start certbot.service || true
x sh -c 'mkdir -p /etc/systemd/system/certbot.service.d; printf "[Service]\nExecStart=\nExecStart=/bin/sh -c \"echo Failed to renew certificate x.test with error: boom; exit 1\"\n" > /etc/systemd/system/certbot.service.d/itest-fail.conf; systemctl daemon-reload'
x systemctl start certbot.service 2>/dev/null && fail "certbot.service should fail"
out=$(t cert list)
echo "$out" | grep -q "FAILED (exit-code, exit status 1)" || fail "failed renewal not shown: $out"
echo "$out" | grep -q "x.test with error: boom" || fail "its output not shown: $out"
x sh -c 'rm -r /etc/systemd/system/certbot.service.d; systemctl daemon-reload; systemctl reset-failed certbot.service'
echo "PASS certs debian $V"
