#!/bin/sh
# Upgrade test: a certificate obtained by an older tuimgmt (challenge in the
# site's public/) is moved to the root-owned /var/www/acme by the setup of
# the new one, and renewals keep working. Needs Pebble like itest-certs.sh:
#   make build-all && test/itest.sh 13 && test/itest-acme.sh 13 [old-commit]
set -eu
V=${1:-13}
OLD=${2:-4613800} # the parent of "ACME challenges from root-owned /var/www/acme" (b1b2210)
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker network create tuimgmt-net >/dev/null 2>&1 || true
# a stopped one (left by an interrupted run) is started again
if ! docker start tuimgmt-pebble >/dev/null 2>&1; then
  docker run -d --name tuimgmt-pebble --network tuimgmt-net --network-alias pebble \
    -e PEBBLE_VA_ALWAYS_VALID=1 -e PEBBLE_WFE_NONCEREJECT=0 ghcr.io/letsencrypt/pebble:latest >/dev/null
  sleep 2
fi
docker network connect tuimgmt-net "$NAME" 2>/dev/null || true
W=$(mktemp -d)
git worktree add -q --detach "$W" "$OLD"
(cd "$W" && CGO_ENABLED=0 go build -o "$W/tuimgmt-old" ./cmd/tuimgmt)
docker cp "$W/tuimgmt-old" "$NAME":/usr/local/bin/tuimgmt
git worktree remove --force "$W"

x() { docker exec "$NAME" "$@"; }
t() { docker exec -e TUIMGMT_ACME_SERVER=https://pebble:14000/dir "$NAME" sh -c \
  'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
https() { x curl -sk --resolve "$1:443:127.0.0.1" "https://$1$2"; }
fail() { echo "FAIL: $*"; exit 1; }

echo "=== certificate with tuimgmt $OLD"
t site add --domain old.test --type static --https --skip-dns-check >/dev/null
x grep -q 'webroot_path = /home/old/htdocs/old.test/public' /etc/letsencrypt/renewal/old.test.conf || fail "old layout expected"

echo "=== setup of the new version migrates"
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
t setup --yes | grep -E 'rewrote|webroot →'
x grep -q 'root /var/www/acme;' /etc/nginx/sites-available/old.test.conf || fail "vhost not rewritten"
x grep -q '/home/' /etc/letsencrypt/renewal/old.test.conf && fail "renewal config still uses /home"
x grep -q 'webroot_path = /var/www/acme,' /etc/letsencrypt/renewal/old.test.conf || fail "renewal webroot"
[ "$(x stat -c '%U %a' /var/www/acme/.well-known/acme-challenge)" = "root 755" ] || fail "acme folder owner/mode"
x sh -c 'echo tok > /var/www/acme/.well-known/acme-challenge/probe'
[ "$(x curl -s -H 'Host: old.test' http://127.0.0.1/.well-known/acme-challenge/probe)" = tok ] || fail "challenge not served from /var/www/acme"
x rm /var/www/acme/.well-known/acme-challenge/probe
https old.test / | grep -q old.test || fail "https after the migration"
t setup --yes | grep -- '-> changed' | grep -v 'Save state' && fail "second setup changed something" || true

echo "=== renewals"
before=$(x openssl x509 -noout -serial -in /etc/letsencrypt/live/old.test/cert.pem)
for c in "test --all" "renew --force old.test" "renew --all"; do
  out=$(t cert $c 2>&1) || { echo "$out" | tail -5; fail "cert $c"; }
  echo "$out" | tail -1
done
[ "$(x openssl x509 -noout -serial -in /etc/letsencrypt/live/old.test/cert.pem)" != "$before" ] || fail "forced renewal didn't renew"
t cert renew 2>/dev/null && fail "renew without a name or --all"
t site rm --user old.test >/dev/null
echo "PASS acme debian $V"
