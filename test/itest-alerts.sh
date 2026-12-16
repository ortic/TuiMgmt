#!/bin/sh
# Integration test of alerts, in the container test/itest.sh left running
# (ITEST_NAME picks another container):
#   make build-all && test/itest.sh 13 && test/itest-alerts.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
B=$(mktemp -d)
CGO_ENABLED=0 go build -o "$B/hookrecv" ./test/hookrecv
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
docker cp "$B/hookrecv" "$NAME":/root/hookrecv; rm -rf "$B"
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; x cat /root/hooks.log 2>/dev/null || true; exit 1; }
hooks() { x sh -c 'cat /root/hooks.log 2>/dev/null' ; }
n() { hooks | grep -c '^---$' || true; }
URL='http://127.0.0.1:18080/hook?token=sekret123'

t alerts off >/dev/null 2>&1 || true
x sh -c 'pkill -x hookrecv; rm -f /root/hooks.log /root/hook-fail; (setsid /root/hookrecv >/dev/null 2>&1 &)'
sleep 1

echo "=== set: a test message goes out first"
t alerts set 'ftp://x/y' 2>/dev/null && fail "bad URL accepted"
t alerts set 'http://127.0.0.1:1/nothing' 2>/dev/null && fail "unreachable webhook accepted"
x test -e /etc/tuimgmt/alerts.json && fail "saved although the test failed"
t alerts set "$URL"
hooks | grep -q 'POST /hook?token=sekret123 application/json' || fail "no json test message"
hooks | grep -q '"text":"tuimgmt on .*alerts are on"' || fail "test message text"
x sh -c '[ $(stat -c %a /etc/tuimgmt/alerts.json) = 600 ]' || fail "conf mode"
x systemctl is-enabled tuimgmt-alerts.timer >/dev/null || fail "timer"

echo "=== a problem is sent once, its end once"
x systemctl start tuimgmt-alerts.service    # what the timer runs; settles the current state
before=$(n)
x systemctl stop nginx
x systemctl start tuimgmt-alerts.service
[ "$(n)" = $((before + 1)) ] || fail "no alert for nginx"
hooks | grep -q 'service nginx is inactive' || fail "alert text"
x systemctl start tuimgmt-alerts.service
[ "$(n)" = $((before + 1)) ] || fail "sent twice"
x touch /root/hook-fail
x systemctl start nginx
x systemctl start tuimgmt-alerts.service && fail "check should fail while the webhook is down"
x rm /root/hook-fail
x systemctl start tuimgmt-alerts.service
hooks | grep -q 'resolved: service nginx is inactive' || fail "resolved not sent after the webhook came back"
t alerts status | grep -q 'no problems' || fail "status"

echo "=== text format (ntfy)"
t alerts set "$URL" --format text >/dev/null
hooks | grep -q 'text/plain; charset=utf-8 title="tuimgmt on' || fail "text format"
t alerts test >/dev/null
hooks | tail -3 | grep -q 'test message' || fail "alerts test"

echo "=== the token stays out of logs and command lines"
x sh -c 'grep -rq sekret123 /var/log/tuimgmt.log /etc/systemd/system/tuimgmt-alerts.* ; [ $? = 1 ]' || fail "token in a log or unit"
x sh -c 'journalctl --no-pager | grep -q sekret123; [ $? = 1 ]' || fail "token in the journal"

echo "=== off"
t alerts off
x test -e /etc/tuimgmt/alerts.json && fail "conf left"
x test -e /etc/systemd/system/tuimgmt-alerts.timer && fail "timer left"
x pkill -x hookrecv || true
x rm -f /root/hooks.log /root/hookrecv
echo "PASS alerts debian $V"
