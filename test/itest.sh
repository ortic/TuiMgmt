#!/bin/sh
# Integration test: runs `tuimgmt setup` twice in a Debian or Ubuntu
# container with systemd and checks the result.
#   make build-all && test/itest.sh 13 [setup flags, e.g. --php]
# Versions: 12, 13 (Debian), 24.04, 26.04 (Ubuntu). The images come from
# test/Dockerfile; test/image.sh builds them when they are missing.
set -eu
V=${1:-13}; [ $# -gt 0 ] && shift
IMG=$(test/image.sh "$V")
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --privileged --cgroupns=host \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
  "$IMG" >/dev/null
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
sleep 3
x() { docker exec "$NAME" "$@"; }

# `docker exec` runs unconfined, and then the host's own AppArmor profile for
# /usr/sbin/mariadbd (when the host runs MariaDB) blocks the container's.
# So the setup runs under Docker's profile, like a container's own processes.
setup() {
  x sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null ||
           echo "exec docker-default" > /proc/self/attr/exec 2>/dev/null || true
           exec tuimgmt setup --yes "$@"' sh "$@"
}
echo "=== first run"; setup "$@"
echo "=== second run"; setup "$@" > "/tmp/$NAME.second"; cat "/tmp/$NAME.second"
if grep -- '-> changed' "/tmp/$NAME.second"; then echo "FAIL: second run changed something"; exit 1; fi

echo "=== checks"
case " $* " in *" --no-mariadb "*) MARIADB=no ;; *) MARIADB=yes ;; esac
SQL=mariadb; case " $* " in *" --mysql "*) SQL=mysql ;; esac
if [ $MARIADB = yes ]; then
  x systemctl is-active nginx supervisor $SQL fail2ban certbot.timer
else
  x systemctl is-active nginx supervisor fail2ban certbot.timer
  if x test -e /usr/sbin/mariadbd; then echo "FAIL: MariaDB installed with --no-mariadb"; exit 1; fi
fi
if [ $SQL = mysql ]; then
  x test -e /usr/sbin/mariadbd && { echo "FAIL: MariaDB installed with --mysql"; exit 1; }
  x sh -c 'ss -ltn | grep -E ":3306|:33060"' | grep -v 127.0.0.1 && { echo "FAIL: MySQL listens beyond localhost"; exit 1; }
fi
x nginx -t
code=$(x curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1/ || true)
[ "$code" = "000" ] || { echo "FAIL: catch-all should close the connection, got $code"; exit 1; }
if [ $MARIADB = yes ] && x $SQL --batch -N -e "SHOW DATABASES" | grep -qx test; then echo "FAIL: test db exists"; exit 1; fi
x ufw status verbose
x fail2ban-client status
x cat /etc/tuimgmt/state.json
x tail -3 /var/log/tuimgmt.log
# the audit log: readable with the command, root only, rotated
x tuimgmt audit show --json | grep -q '"entry":"bootstrap: completed"' || { echo "FAIL: audit show"; exit 1; }
[ "$(x stat -c %a /var/log/tuimgmt.log)" = 600 ] || { echo "FAIL: mode of the audit log"; exit 1; }
x logrotate -d /etc/logrotate.d/tuimgmt 2>&1 | grep -q "error" && { echo "FAIL: logrotate refuses the audit log's config"; exit 1; }
echo "PASS $IMG"
