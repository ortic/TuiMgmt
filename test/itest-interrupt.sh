#!/bin/sh
# Integration test: the setup is killed in the middle of apt (like a dropped
# SSH session), then run again; it must finish and be idempotent.
#   make build-all && test/itest-interrupt.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --privileged --cgroupns=host \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
  "$(test/image.sh "$V")" >/dev/null
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
sleep 3
x() { docker exec "$NAME" "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
setup() {
  x sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true
           exec tuimgmt setup --yes "$@"' sh "$@"
}

echo "=== first run, killed while dpkg unpacks"
setup > /tmp/$NAME.cut 2>&1 &
for i in $(seq 300); do
  if x pgrep -x dpkg >/dev/null 2>&1 && x sh -c 'ls /var/lib/dpkg/updates/ 2>/dev/null | grep -q .'; then break; fi
  sleep 0.5
done
x pgrep -x dpkg >/dev/null || fail "dpkg never ran"
sleep 2
x sh -c 'pkill -KILL -x tuimgmt; pkill -KILL -x apt-get; pkill -KILL -x dpkg; pkill -KILL -f /usr/bin/dpkg' || true
wait || true
tail -3 /tmp/$NAME.cut
echo "dpkg --audit after the kill:"; x dpkg --audit | head -5 || true

# Where the kill lands is chance: also leave a package cut off while unpacked.
x sh -c 'p=$(dpkg-query -W -f "\${db:Status-Status} \${Package}\n" | awk "\$1==\"unpacked\" || \$1==\"half-configured\" || \$1==\"half-installed\" {print \$2; exit}"); p=${p:-libmariadb3}
  echo "cut off while unpacking: $p"; sed -i "/^Package: $p\$/,/^\$/s/^Status: .*/Status: install reinstreq half-installed/" /var/lib/dpkg/status'

echo "=== second run finishes"
setup > "/tmp/$NAME.second" 2>&1 || { tail -30 "/tmp/$NAME.second"; fail "second run"; }
grep -E "interrupted earlier|dpkg --configure" "/tmp/$NAME.second" || echo "(dpkg needed no repair)"
tail -5 "/tmp/$NAME.second"
echo "=== third run changes nothing"
setup > "/tmp/$NAME.third"
if grep -- '-> changed' "/tmp/$NAME.third"; then fail "third run changed something"; fi
x systemctl is-active nginx supervisor mariadb fail2ban
[ -z "$(x dpkg --audit)" ] || fail "dpkg still inconsistent"
echo "PASS interrupt debian $V"
