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
