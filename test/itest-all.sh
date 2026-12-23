#!/bin/sh
# Runs every integration test on one OS version (12, 13, 24.04, 26.04) and prints a summary:
#   test/itest-all.sh 13        (or 12; logs in /tmp/tuimgmt-itest-<V>-<test>.log)
# ITEST_NAME=<container> runs it in a container of that name instead of
# tuimgmt-itest-<V> (for several runs at once).
# Takes a while: run it in the background and look at the summary.
set -u
V=${1:-13}
make -s build-all >/dev/null || exit 1
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
LOG=/tmp/$NAME
pass=""; failed=""
# Pebble stays if another run started it
PEBBLE=$(docker ps -aq -f name=^tuimgmt-pebble$)
run() { # name command…
	n=$1; shift
	if "$@" > "$LOG-$n.log" 2>&1; then pass="$pass $n"; echo "ok   $n"
	else failed="$failed $n"; echo "FAIL $n (see $LOG-$n.log)"; tail -5 "$LOG-$n.log" | sed 's/^/     /'; fi
}
# one container set up with PHP for most tests
run setup test/itest.sh "$V" --php
for t in sites apps db users settings fw sftp backup restic pgredis alerts fleet tasks security edit certs auth redirect upgrade storage; do
	run "$t" "test/itest-$t.sh" "$V"
done
docker rm -f "$NAME" >/dev/null 2>&1
# these bring their own containers
run interrupt test/itest-interrupt.sh "$V"
docker rm -f "$NAME" >/dev/null 2>&1
run acme sh -c "test/itest.sh $V >/dev/null && test/itest-acme.sh $V"
docker rm -f "$NAME" >/dev/null 2>&1
if make -s release VERSION=v9.9.9 >/dev/null 2>&1; then run dist test/itest-dist.sh "$V"; else failed="$failed dist(build)"; fi
make -s build-all >/dev/null
docker rm -f "$NAME" >/dev/null 2>&1
[ -n "$PEBBLE" ] || docker rm -f tuimgmt-pebble >/dev/null 2>&1
echo "$V passed:$pass"
[ -z "$failed" ] || { echo "$V FAILED:$failed"; exit 1; }
