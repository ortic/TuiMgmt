#!/bin/sh
# Integration test of SFTP-only users, in the container test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-sftp.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
# unconfined: docker-default (used by t for MariaDB) forbids mount
u() { docker exec "$NAME" tuimgmt "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
o="-i /root/sk -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"
sftpas() { echo "$2" | docker exec -i "$NAME" sh -c "sftp $o -b - $1@127.0.0.1"; }
mounted() { x mountpoint -q /srv/sftp/web1/htdocs; }

x sh -c 'rm -f /root/sk /root/sk.pub; ssh-keygen -q -t ed25519 -N "" -C sk -f /root/sk; echo hello > /root/up.txt'
t site rm --files --user sftp.test >/dev/null 2>&1 || true
t site add --domain sftp.test --user web1 --type static >/dev/null
t user key-add web1 /root/sk.pub

echo "=== refused for admins and users without sites"
t user add sftpadm --sudo --no-password >/dev/null
u sftp on sftpadm 2>/dev/null && fail "admin made SFTP-only"
t user rm sftpadm >/dev/null

echo "=== on"
u sftp on web1
u sftp list | grep -qx web1 || fail "not listed"
mounted || fail "htdocs not mounted"
x sh -c '[ "$(stat -c %U:%a /srv/sftp/web1)" = root:755 ]' || fail "chroot not root-owned"
x systemctl is-enabled --quiet tuimgmt-sftp.service || fail "boot unit not enabled"
out=$(sftpas web1 'ls /
cd /htdocs/sftp.test/public
put /root/up.txt
ls')
echo "$out" | grep -q 'up.txt' || fail "upload: $out"
x sh -c '[ "$(stat -c %U /home/web1/htdocs/sftp.test/public/up.txt)" = web1 ]' || fail "uploaded file not owned by web1"
sftpas web1 'cd /etc' >/dev/null 2>&1 && fail "left the chroot"
x sh -c "ssh $o web1@127.0.0.1 id" 2>/dev/null | grep -q uid= && fail "got a shell"
x sh -c "timeout 5 ssh $o -N -L 18080:127.0.0.1:80 web1@127.0.0.1" 2>&1 | grep -qi 'denied\|prohibited\|forward' || echo "(port forwarding: no message, checking it)"
x sh -c "timeout 3 ssh $o -N -L 18080:127.0.0.1:80 web1@127.0.0.1 & sleep 1.5; curl -s -m 1 -o /dev/null -w %{http_code} http://127.0.0.1:18080/ || true; wait" | grep -q '^200' && fail "port forwarding works"
x sh -c 'curl -s -H "Host: sftp.test" http://127.0.0.1/up.txt' | grep -q hello || fail "site doesn't serve the upload"

echo "=== mounted again at boot (unit), never through a symlink"
x umount /srv/sftp/web1/htdocs
x systemctl restart tuimgmt-sftp.service
mounted || fail "unit didn't mount"
x umount /srv/sftp/web1/htdocs
x runuser -u web1 -- sh -c 'cd /home/web1 && mv htdocs htdocs.real && ln -s /root htdocs'
u sftp mount 2>&1 | grep -qi symlink || fail "mount through a symlink not refused"
mounted && fail "mounted through a symlink"
x runuser -u web1 -- sh -c 'cd /home/web1 && rm htdocs && mv htdocs.real htdocs'
u sftp mount
mounted || fail "not mounted again"

echo "=== off"
u sftp off web1
mounted && fail "still mounted"
x test -e /srv/sftp/web1 && fail "chroot left"
x id -nG web1 | grep -qw tuimgmt-sftp && fail "still in the group"
x test -e /home/web1/htdocs/sftp.test/public/up.txt || fail "files gone after off"

echo "=== deleting the site with its user cleans up"
u sftp on web1 >/dev/null
u site rm --files --user sftp.test >/dev/null
x test -e /srv/sftp/web1 && fail "chroot left after site rm"
x sh -c 'grep -q " /srv/sftp/web1" /proc/mounts' && fail "mount left after site rm"
x sshd -t || fail "sshd config broken"
echo "PASS sftp debian $V"
