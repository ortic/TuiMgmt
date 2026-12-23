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

echo "=== one certificate per domain"
certs() { t cert list | awk '$NF ~ /\.test$/ { print $1 }' | grep hub | sort | tr '\n' ' '; }
served() { x sh -c "echo | openssl s_client -connect 127.0.0.1:443 -servername $1 2>/dev/null | openssl x509 -noout -ext subjectAltName | grep -o 'DNS:.*'"; }
x sh -c 'ip=$(hostname -I | cut -d" " -f1); echo "$ip hub.test a.hub.test b.hub.test # itest-hub" >> /etc/hosts'
t site add --domain hub.test --aliases a.hub.test,b.hub.test,gone.hub.test --type static --https --per-domain > /tmp/itest-hub.$$ 2>&1 && fail "a name without a certificate must be reported"
grep -q "gone.hub.test: has no DNS record" /tmp/itest-hub.$$ || fail "report: $(cat /tmp/itest-hub.$$)"
sleep 1
for n in hub.test a.hub.test b.hub.test; do
  [ "$(served $n)" = "DNS:$n" ] || fail "$n serves the certificate of $(served $n)"
  https $n / | grep -q '<h1>hub.test</h1>' || fail "https://$n"
  [ "$(code -H "Host: $n" http://127.0.0.1/)" = 301 ] || fail "http://$n should redirect"
done
[ "$(code -H 'Host: gone.hub.test' http://127.0.0.1/)" = 200 ] || fail "the name without a certificate must work over HTTP"
t site list | grep '^hub.test ' | grep -q partly || fail "site list"
echo "--- a renewal test, and the DNS is fixed"
t cert test --all
x sh -c 'ip=$(hostname -I | cut -d" " -f1); echo "$ip gone.hub.test # itest-hub" >> /etc/hosts'
t site https hub.test
sleep 1
[ "$(served gone.hub.test)" = "DNS:gone.hub.test" ] || fail "the repaired name"
echo "--- one certificate for all and back"
t site https --per-domain=false hub.test
sleep 1
[ "$(certs)" = "hub.test " ] || fail "certificates left: $(certs)"
served a.hub.test | grep -q 'DNS:gone.hub.test' || fail "shared certificate: $(served a.hub.test)"
t site https --per-domain hub.test
sleep 1
[ "$(certs)" = "a.hub.test b.hub.test gone.hub.test hub.test " ] || fail "certificates: $(certs)"
[ "$(served hub.test)" = "DNS:hub.test" ] || fail "the main certificate still has the others: $(served hub.test)"
echo "--- names come and go"
t site edit hub.test --aliases a.hub.test,b.hub.test,new.hub.test > /tmp/itest-hub.$$ 2>&1 && fail "edit: a name without a certificate must be reported"
grep -q "new.hub.test: has no DNS record" /tmp/itest-hub.$$ || fail "edit: $(cat /tmp/itest-hub.$$)"
[ "$(certs)" = "a.hub.test b.hub.test hub.test " ] || fail "edit: $(certs)"
t cert rm b.hub.test
sleep 1
[ "$(code -H 'Host: b.hub.test' http://127.0.0.1/)" = 200 ] || fail "b back on HTTP"
[ "$(served a.hub.test)" = "DNS:a.hub.test" ] || fail "a must keep its certificate"
t cert rm hub.test && fail "the site's main certificate goes with nohttps"
t site rm --user hub.test
[ -z "$(certs)" ] || fail "certificates left: $(certs)"
x sh -c "grep -v itest-hub /etc/hosts > /root/hosts; cat /root/hosts > /etc/hosts; rm /root/hosts"
rm -f /tmp/itest-hub.$$

echo "=== DNS validation (the test answers instead of the DNS)"
D=/run/tuimgmt-dns
waitfor() { i=0; until x sh -c "$1"; do i=$((i + 1)); [ $i -lt 40 ] || fail "timeout: $1"; sleep 0.5; done; }
t site add --domain intern.test --aliases www.intern.test --type static
t site https --dns intern.test > /tmp/itest-dns.$$ 2>&1 & P=$!
waitfor "test -e $D/ready"
[ "$(x sh -c "grep -c '^[a-z.]*intern.test [A-Za-z0-9_-]\{43\}\$' $D/records")" = 2 ] || fail "records: $(x cat $D/records)"
x touch $D/stop
wait $P && fail "a stopped validation must fail"
grep -q '_acme-challenge.www.intern.test' /tmp/itest-dns.$$ || fail "no instructions: $(cat /tmp/itest-dns.$$)"
x pgrep -x certbot && fail "certbot still runs after the stop"
x test -e $D && fail "$D left"
t cert list | grep -q '^intern.test ' && fail "a certificate after the stop"
echo "--- tuimgmt dies while it waits"
t site https --dns intern.test > /dev/null 2>&1 & P=$!
waitfor "test -e $D/ready"
x pkill -9 -x tuimgmt; wait $P || true
waitfor "! pgrep -x certbot"
echo "--- records published"
t site https --dns intern.test > /tmp/itest-dns.$$ 2>&1 & P=$!
waitfor "test -e $D/ready"
x touch $D/go
wait $P || fail "dns: $(cat /tmp/itest-dns.$$)"
rm -f /tmp/itest-dns.$$
sleep 1
https www.intern.test / | grep -q 'intern.test' || fail "https after DNS validation"
CONF=/etc/letsencrypt/renewal/intern.test.conf
x grep -q '^autorenew = False' $CONF || fail "the timer must leave it alone: $(x cat $CONF)"
x grep -q 'renew_by_default\|force_renewal' $CONF && fail "force was saved: $(x cat $CONF)"
t cert list | grep -q 'DNS validation, renew by hand.*intern.test' || fail "cert list doesn't tell"
t cert test intern.test && fail "a DNS renewal can't be tested"
t cert test --all
echo "--- back to HTTP validation"
t site https --dns=false --skip-dns-check intern.test
x grep -q '^authenticator = webroot' $CONF || fail "still DNS: $(x cat $CONF)"
x grep -q '^autorenew' $CONF && fail "autorenew left"
t cert test intern.test
t site rm --user intern.test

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
