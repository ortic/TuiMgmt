#!/bin/sh
# Integration test of users and SSH keys, in the container test/itest.sh left running:
#   make build-all && test/itest.sh 13 && test/itest-users.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
sshas() { x ssh -i "/root/$2" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "$1@127.0.0.1" "$3"; }

x sh -c 'rm -f /root/k1 /root/k2; ssh-keygen -q -t ed25519 -N "" -C k1 -f /root/k1; ssh-keygen -q -t rsa -b 3072 -N "" -C k2 -f /root/k2'

echo "=== add a user with sudo and a key"
out=$(t user add anna --sudo --key "$(x cat /root/k1.pub)")
echo "$out"
pw=$(echo "$out" | sed -n 's/^password of anna: //p')
[ -n "$pw" ] || fail "no password printed"
x grep -q "$pw" /var/log/tuimgmt.log && fail "password in the audit log"
[ "$(sshas anna k1 'id -un; stat -c %a .ssh .ssh/authorized_keys' | tr '\n' ' ')" = "anna 700 600 " ] || fail "ssh login or permissions"
x id -nG anna | grep -qw sudo || fail "not in sudo"
x sh -c "[ \$(stat -c %a /home/anna) = 750 ]" || fail "home mode"
t user list | grep anna
if x which sudo >/dev/null 2>&1; then
	x runuser -u anna -- sh -c "echo '$pw' | sudo -S -k -p '' true" || fail "sudo with the password"
fi

echo "=== keys"
t user key-add anna /root/k2.pub
[ "$(t user keys anna | wc -l)" = 2 ] || fail "two keys"
t user key-add anna /root/k2.pub 2>/dev/null && fail "duplicate key accepted"
fp1=$(x ssh-keygen -lf /root/k1.pub | cut -d' ' -f2)
t user key-rm anna "$fp1"
sshas anna k1 true 2>/dev/null && fail "removed key still logs in"
sshas anna k2 true || fail "second key"
t user key-add anna /root/k1.pub
t user key-add anna "ssh-ed25519 AAAAbroken x" 2>/dev/null && fail "broken key accepted"

echo "=== lock, shell, self-protection"
t user lock anna
sshas anna k1 true 2>/dev/null && fail "locked user logged in"
t user list | grep '^anna ' | grep -q true || fail "not shown as locked"
t user unlock anna
sshas anna k1 true || fail "unlocked user can't log in"
docker exec -e SUDO_USER=anna "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec; exec tuimgmt user lock anna' 2>&1 | grep -q "that's you" || fail "locked yourself"
docker exec -e SUDO_USER=anna "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec; exec tuimgmt user sudo anna off' 2>&1 | grep -q "that's you" || fail "took own sudo"
t user shell anna /usr/sbin/nologin
sshas anna k1 true 2>/dev/null && fail "nologin user got a shell"
t user shell anna /bin/bash
t user sudo anna off
x id -nG anna | grep -qw sudo && fail "still in sudo"
t user groups anna sudo,adm
x id -nG anna | grep -qw adm || fail "groups"
t user groups anna nosuchgroup 2>/dev/null && fail "unknown group accepted"
t user passwd anna --password 'new-pass-123'
x sh -c "grep '^anna:' /etc/shadow | cut -d: -f2" | grep -q '^\$' || fail "password not set"

echo "=== symlink in .ssh doesn't make root read or write other files"
sum=$(x sha256sum /etc/shadow)
x runuser -u anna -- sh -c 'rm -f ~/.ssh/authorized_keys; ln -s /etc/shadow ~/.ssh/authorized_keys'
t user keys anna 2>&1 | grep -q 'root:' && fail "shadow content shown"
t user key-add anna /root/k2.pub 2>/dev/null || true
[ "$(x sha256sum /etc/shadow)" = "$sum" ] || fail "/etc/shadow changed"
x runuser -u anna -- rm -f /home/anna/.ssh/authorized_keys

echo "=== site users"
t site add --domain own.test --type static --skip-dns-check >/dev/null
t user rm own 2>&1 | grep -q "owns sites" || fail "deleted a user with a site"
t site rm --user own.test

echo "=== delete"
t user rm anna
x id anna 2>/dev/null && fail "user left"
x test -d /home/anna && fail "home left"
x getent group anna && fail "group left"
echo "PASS users debian $V"
