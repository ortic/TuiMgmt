#!/bin/sh
# Integration test of moving /home, the MariaDB files and the backups to another
# disk (a loop-mounted ext4 file at /mnt/data), in the container test/itest.sh
# left running:   make build-all && test/itest.sh 13 --php && test/itest-storage.sh 13
# It moves them back at the end (by hand, as an admin would), so other tests
# can use the container again.
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
# docker-default for MariaDB (see itest.sh); unconfined (u) for mount
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
u() { docker exec "$NAME" tuimgmt "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
M="mariadb --protocol=socket"
# MariaDB from 1:11.8.6-5 on (Ubuntu 26.04) keeps its files in /var/lib/mariadb
D=$(x sh -c 'if [ -d /var/lib/mariadb ] && [ ! -e /var/lib/mysql ]; then echo /var/lib/mariadb; else echo /var/lib/mysql; fi')

echo "=== a disk at /mnt/data"
x sh -c 'command -v mkfs.ext4 >/dev/null || apt-get install -y -qq e2fsprogs >/dev/null; mountpoint -q /mnt/data || { truncate -s 3G /root/data.img && mkfs.ext4 -q -F /root/data.img && mkdir -p /mnt/data && mount -o loop /root/data.img /mnt/data; }'
x sh -c 'grep -q /mnt/data /etc/fstab || echo "/root/data.img /mnt/data ext4 loop,nofail 0 2" >> /etc/fstab'
t site rm --files --user --db stor.test >/dev/null 2>&1 || true
t site add --domain stor.test --type php --db >/dev/null
x runuser -u stor -- sh -c 'echo stored > /home/stor/htdocs/stor.test/public/s.txt'
x sh -c "$M -e 'CREATE TABLE stor_test.t (v text); INSERT INTO stor_test.t VALUES (\"kept\")'"
t backup run stor.test >/dev/null
x sh -c 'id remo >/dev/null 2>&1 || { useradd -m -G sudo -s /bin/bash remo && mkdir -m 700 /home/remo/.ssh && echo "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq6 admin" > /home/remo/.ssh/authorized_keys && chown -R remo: /home/remo/.ssh; }'

echo "=== refused: same disk, unknown folder, not a folder"
u storage move home /srv 2>&1 | grep -q 'same disk' || fail "same disk accepted"
u storage move nope /mnt/data 2>&1 | grep -q 'one of' || fail "unknown folder accepted"
u storage move home /mnt/nothere 2>&1 | grep -q "isn't a folder" || fail "missing disk accepted"
u storage move all /mnt/data --dry-run | grep -q 'home: /home would go to /mnt/data/home' || fail "dry run"
x test -e /mnt/data/home && fail "dry run changed something"

echo "=== move"
u storage move home mysql backups /mnt/data
u storage list | grep -q '^home .*/mnt/data/home' || fail "home not listed as moved"
for p in /home $D /var/backups/tuimgmt; do
  x mountpoint -q $p || fail "$p not mounted"
  x test -d $p.tuimgmt-old || fail "$p.tuimgmt-old missing"
done
x grep -q "^/mnt/data/mysql $D none bind,nofail,x-systemd.requires-mounts-for=/mnt/data,x-tuimgmt 0 0\$" /etc/fstab || fail "fstab"
x test -f /etc/systemd/system/mariadb.service.d/tuimgmt-storage.conf || fail "mariadb drop-in"
x systemctl show -p RequiresMountsFor mariadb.service | grep -q $D || fail "RequiresMountsFor"
x systemctl is-active --quiet mariadb || fail "mariadb not running"
x systemctl is-active --quiet supervisor || fail "supervisor not running"
[ "$(x $M -N -e 'SELECT v FROM stor_test.t')" = kept ] || fail "data lost"
x sh -c "$M -e 'INSERT INTO stor_test.t VALUES (\"new\")'"
x test "$(x stat -c %U /home/stor/htdocs/stor.test/public/s.txt)" = stor || fail "owner lost"
sleep 1
x sh -c 'curl -s -H "Host: stor.test" http://127.0.0.1/s.txt' | grep -q stored || fail "site doesn't serve"
x sh -c 'ls /mnt/data/backups/sites/stor.test | grep -q .' || fail "backups not moved"
t backup run stor.test >/dev/null || fail "backup after the move"
u storage move home /mnt/data 2>&1 | grep -q 'already' || fail "moved twice"
echo "--- the mount point keeps only the admin's keys (disk missing at boot)"
x umount /home
x test -f /home/remo/.ssh/authorized_keys || fail "admin keys not in the mount point"
x test -e /home/stor && fail "site home in the mount point"
x mount /home

echo "=== reboot-like: units stop, mounts go, mounts come back from fstab"
x systemctl stop mariadb
x umount $D
x systemctl daemon-reload
x systemctl start mariadb
x mountpoint -q $D || fail "mariadb started without its mount being mounted again"
[ "$(x $M -N -e 'SELECT COUNT(*) FROM stor_test.t')" = 2 ] || fail "data after remount"

echo "=== clean"
u storage clean all
x test -e /home.tuimgmt-old && fail "old home left"
x test -e $D.tuimgmt-old && fail "old mysql left"
u storage clean home 2>&1 | grep -q "nothing to remove" || fail "clean twice"

echo "=== back (by hand) for the other tests"
x systemctl stop supervisor mariadb
for p in /home $D /var/backups/tuimgmt; do
  k=$(x sh -c "grep ' $p none bind' /etc/fstab | cut -d' ' -f1")
  x umount $p
  x rm -rf $p
  x cp -a $k $p
  x sed -i "\\| $p none bind|d" /etc/fstab
done
x sh -c 'rm -f /etc/systemd/system/*.service.d/tuimgmt-storage.conf; systemctl daemon-reload; systemctl start mariadb supervisor'
t site rm --files --user --db stor.test >/dev/null
x userdel -r remo 2>/dev/null || true
x umount /mnt/data
x sed -i '\|/mnt/data|d' /etc/fstab
x rm -f /root/data.img
echo "storage: all passed"
