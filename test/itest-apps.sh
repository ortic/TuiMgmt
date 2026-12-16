#!/bin/sh
# Integration test of the app presets (Node.js site, Laravel queue worker) and
# editing programs, in the container test/itest.sh V --php left running:
#   make build-all && test/itest.sh 13 --php && test/itest-apps.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
running() { x supervisorctl status | grep "^$1" | grep -c RUNNING || true; }
waitrun() { # name count
	for _ in $(seq 30); do [ "$(running "$1")" = "$2" ] && return 0; sleep 0.5; done
	x supervisorctl status; fail "$1: expected $2 RUNNING"
}

echo "=== Node.js site"
t site add --domain node.test --node --health / > /tmp/$NAME.node || { cat /tmp/$NAME.node; fail "site add --node"; }
grep -q 'tuimgmt app start node-test' /tmp/$NAME.node || fail "no start hint"
x test -x /usr/bin/node || fail "nodejs not installed"
x grep -q '^autostart=false' /etc/supervisor/conf.d/node-test.conf || fail "should wait for server.js"
echo 'require("http").createServer((q, r) => r.end("node ok " + process.env.USER)).listen(process.env.PORT, "127.0.0.1");' |
	docker exec -i "$NAME" runuser -u node -- sh -c 'cat > /home/node/htdocs/node.test/app/server.js'
t app start node-test
x grep -q '^autostart=true' /etc/supervisor/conf.d/node-test.conf || fail "autostart not turned on"
waitrun node-test 1
sleep 1
x curl -s -H 'Host: node.test' http://127.0.0.1/ | grep -q 'node ok node' || fail "node app not served"

echo "=== Laravel queue worker"
t site add --domain blog.test --type php >/dev/null
t app queue blog.test --procs 2 --queue high,default
x grep -q 'queue:work --sleep=3 --tries=3 --max-time=3600 --queue=high,default' /etc/supervisor/conf.d/blog-test-queue.conf || fail "queue command"
x grep -q '^stopwaitsecs=3600' /etc/supervisor/conf.d/blog-test-queue.conf || fail "stop wait"
t app queue blog.test 2>/dev/null && fail "second queue worker accepted"
t app queue node.test 2>/dev/null && fail "queue worker for a non-PHP site"
echo '<?php while (true) { sleep(1); }' | docker exec -i "$NAME" runuser -u blog -- sh -c 'cat > /home/blog/htdocs/blog.test/artisan'
t app start blog-test-queue
waitrun blog-test-queue 2
x sh -c 'ps -o user=,args= -C "$(ls /usr/bin/php8.* | head -1 | xargs basename)"' | grep 'artisan queue:work' | grep -q '^blog ' || fail "worker not running as blog"

echo "=== edit"
t app edit blog-test-queue --procs 3 --stop-wait 120
waitrun blog-test-queue 3
x grep -q '^stopwaitsecs=120' /etc/supervisor/conf.d/blog-test-queue.conf || fail "stop wait not changed"
t app edit blog-test-queue --user root 2>/dev/null && fail "queue worker user changed"
t app edit node-test --command /bin/true 2>/dev/null && fail "site app command changed"
t app edit blog-test-queue --procs 3 | grep -q 'nothing changed' || fail "no-op edit"

echo "=== deleting the site removes its worker"
t site rm --files --user blog.test >/dev/null
x test -e /etc/supervisor/conf.d/blog-test-queue.conf && fail "worker conf left"
x supervisorctl status | grep -q blog-test && fail "worker still known to supervisor"
t site rm --files --user node.test >/dev/null
echo "PASS apps debian $V"
