#!/bin/sh
# Integration test of the firewall and fail2ban, in the container
# test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-fw.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
SSHC=""   # SSH_CONNECTION the commands see: "client-ip client-port server-ip server-port"
t() { docker exec -e SSH_CONNECTION="$SSHC" "$NAME" sh -c \
  'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
num() { t fw list | grep -- "$1" | awk '{print $1}' | head -1; }

echo "=== firewall rules"
t fw list
t fw allow --port 8080 --from 10.0.0.0/8 --comment itest
t fw list | grep -q 'itest' || fail "rule not added"
ssh4=$(t fw list | awk '$2=="v4" && $3=="22/tcp" {print $1; exit}')
[ -n "$ssh4" ] || fail "no SSH rule"
if t fw rm "$ssh4"; then fail "deleting the SSH rule must be refused"; fi
SSHC="10.1.2.3 50000 172.17.0.2 22"
if t fw deny --port 22 --from 10.1.2.3; then fail "blocking your own address must be refused"; fi
t fw deny --port 22 --from 192.0.2.99
SSHC=""
t fw rm "$(num itest)"
t fw rm "$(num 192.0.2.99)"
t fw list | grep -qE 'itest|192.0.2.99' && fail "rules left"

echo "=== firewall off and on"
t fw disable
x ufw status | grep -q 'Status: inactive' || fail "still active"
t fw enable
x ufw status | grep -q 'Status: active' || fail "not active"
x ufw status | grep -q '22/tcp' || fail "SSH rule gone"

echo "=== fail2ban bans"
t ban ban sshd 192.0.2.7
t ban list | grep -q 192.0.2.7 || fail "not banned"
SSHC="192.0.2.8 5000 172.17.0.2 22"
if t ban ban sshd 192.0.2.8; then fail "banning your own address must be refused"; fi
SSHC=""
t ban unban 192.0.2.7
t ban list | grep -q 192.0.2.7 && fail "still banned"

echo "=== the probes filter"
hits() { # log line's request and status -> number of matches
  printf '192.0.2.50 - - [24/Dec/2026:10:00:00 +0000] "%s HTTP/1.1" %s 153 "-" "x"\n' "$1" "$2" |
    docker exec -i "$NAME" sh -c 'cat > /root/probe.log; fail2ban-regex /root/probe.log /etc/fail2ban/filter.d/tuimgmt-probes.conf' |
    sed -n 's/^Lines: .* \([0-9]*\) matched.*/\1/p'; }
for r in "GET /wp-login.php" "POST //blog/wp-login.php" "POST /xmlrpc.php" "GET /wp-admin/" "GET /wp-admin/setup-config.php?step=1" \
  "GET //site/wp-includes/wlwmanifest.xml" "GET /.env" "GET /api/.env.production" "GET /.git/config" "GET /phpMyAdmin/index.php" \
  "GET /wp-config.php.bak" "GET /vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php" "GET /cgi-bin/luci"; do
  [ "$(hits "$r" 404)" = 1 ] || fail "not a probe: $r"
done
[ "$(hits "GET /wp-login.php" 200)" = 0 ] || fail "a working login counts"
for r in "GET /" "GET /favicon.ico" "GET /about?next=/wp-login.php" "GET /wp-admin/css/a.css.map" "GET /wp-content/a.png" "GET /spma/x" "GET /.well-known/x" "GET /environment"; do
  [ "$(hits "$r" 404)" = 0 ] || fail "counts as a probe: $r"
done

echo "=== probes over HTTP get the address banned, a real login page doesn't"
IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")
get() { curl -s -m 5 -o /dev/null -w '%{http_code}' -H "Host: $1" "http://$IP$2" || true; }
j() { x fail2ban-client status tuimgmt-probes; }
t site add --domain probes.test --type static
for _ in 1 2 3 4 5 6; do [ "$(get probes.test /)" != 000 ] && break; sleep 0.5; done
x sh -c 'echo login > "$(ls -d /home/*/htdocs/probes.test/public)/wp-login.php"'
for _ in 1 2 3 4 5; do c=$(get probes.test /wp-login.php); [ "$c" = 200 ] || fail "login page: $c"; done
sleep 3
j | grep -q 'Total failed:.0$' || { j; fail "a working login page counted"; }
get probes.test /xmlrpc.php; get probes.test /.env
sleep 3
j | grep -q 'Currently banned:.0$' || { j; fail "banned after 2"; }
get probes.test /phpmyadmin/
for _ in 1 2 3 4 5 6 7 8 9 10; do j | grep -q 'Currently banned:.1$' && break; sleep 1; done
j; j | grep -q 'Currently banned:.1$' || fail "not banned after 3 probes"
[ "$(get probes.test /)" = 000 ] || fail "a banned address still gets in"
[ "$(x fail2ban-client get tuimgmt-probes bantime)" = 86400 ] || fail "bantime"
t ban unban "$(j | sed -n 's/.*Banned IP list:.//p')"
[ "$(get probes.test /)" != 000 ] || fail "still blocked after the unban"
if t ban settings --jails nginx-botsearch=on; then fail "an unknown jail must be refused"; fi
t ban settings --jails tuimgmt-probes=off >/dev/null
x fail2ban-client status | grep -q tuimgmt-probes && fail "probes jail still running"
t ban settings --jails tuimgmt-probes=on >/dev/null

echo "=== fail2ban settings"
t ban settings --bantime 2h --maxretry 3 --ignoreip "127.0.0.1/8 ::1 10.0.0.0/8" --jails recidive=on
[ "$(x fail2ban-client get sshd maxretry)" = 3 ] || fail "maxretry: $(x fail2ban-client get sshd maxretry)"
x fail2ban-client status | grep -q recidive || fail "recidive not running"
echo "=== the setup keeps the settings"
x sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec; exec tuimgmt setup --yes' | sed -n '/Configure fail2ban/,/->/p' | grep -q -- '-> ok, nothing to change' || fail "setup changed the fail2ban settings"
[ "$(x fail2ban-client get sshd maxretry)" = 3 ] || fail "setup reset maxretry"
t ban settings --bantime 1h --maxretry 5 --ignoreip "127.0.0.1/8 ::1" --jails recidive=off
x fail2ban-client status | grep -q recidive && fail "recidive still running"
echo "PASS fw debian $V"
