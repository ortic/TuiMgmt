#!/bin/sh
# Integration test of PHP versions and settings, in the container test/itest.sh
# left running (with or without --php):
#   make build-all && test/itest.sh 13 && test/itest-settings.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
get() { for i in 1 2 3 4 5; do out=$(x curl -s -H "Host: $1" http://127.0.0.1/) && [ -n "$out" ] && echo "$out" | grep -q "$2" && { echo "$out"; return 0; }; sleep 1; done; echo "$out"; return 1; }

echo "=== PHP later"
t php list
t php install
latest=$(t php list | sed -n 's/^\([0-9.]*\) (default).*/\1/p')
[ -n "$latest" ] || fail "no default PHP"
x systemctl is-active "php$latest-fpm" || fail "fpm not running"
older=$(t php list | sed -n 's/^available: //p' | tr ' ' '\n' | grep -vx "$latest" | head -1)
echo "latest $latest, older $older"
[ -n "$older" ] && t php install "$older"
t php install 5.0 2>/dev/null && fail "installed a missing version"
t php install 8.2 2>&1 | grep -q "too old" || fail "8.2 not refused as too old"
t php list | sed -n 's/^available: //p' | tr ' ' '\n' | grep -qx 8.2 && fail "8.2 listed as available"
if [ -n "$older" ]; then
  echo "=== all versions from 8.3"
  t php install all
  for v in $(t php list | sed -n 's/^available: //p'); do
    x systemctl is-active --quiet "php$v-fpm" || fail "php$v-fpm not running after install all"
  done
  t php list | grep -q "^$latest (default)" || fail "default isn't the newest after install all"
  for v in $(t php list | sed -n 's/^\([0-9.]*\).*sites: *$/\1/p' | grep -vx "$latest" | grep -vx "$older"); do
    t php remove "$v" >/dev/null || fail "remove $v"
  done
fi

echo "=== a site switches PHP version"
t site add --domain php.test --type php --php "$latest" --skip-dns-check >/dev/null
x sh -c 'echo "<?php echo \"v=\" . PHP_MAJOR_VERSION . \".\" . PHP_MINOR_VERSION;" > /home/php/htdocs/php.test/public/index.php'
get php.test "v=$latest" || fail "site doesn't run PHP $latest"
# Only one PHP version available (a repository without older ones): skip.
if [ -n "$older" ]; then
  t php remove "$latest" 2>&1 | grep -q "used by php.test" || fail "removed a version in use"
  t site php php.test "$older"
  get php.test "v=$older" || fail "site didn't switch to $older"
  x test -f "/etc/php/$latest/fpm/pool.d/php-test.conf" && fail "old pool left"
  t site list | grep php.test
  t php remove "$latest"
  x test -d "/etc/php/$latest" && fail "/etc/php/$latest left"
  t php list | grep -q "^$older (default)" || fail "default not moved to $older"
  get php.test "v=$older" || fail "site broken after removing the other version"
else
  echo "only PHP $latest available: no switch"
fi
echo "=== limits"
t site limits php.test --upload 300 --memory 256
x grep -q 'client_max_body_size 300m;' /etc/nginx/sites-available/php.test.conf || fail "nginx upload limit"
x sh -c 'echo "<?php echo ini_get(\"memory_limit\"), \" \", ini_get(\"upload_max_filesize\");" > /home/php/htdocs/php.test/public/index.php'
get php.test "256M 300M" || fail "PHP limits"
t site limits php.test --memory 5 2>/dev/null && fail "accepted 5 MB"
t site limits php.test
x grep -q client_max_body_size /etc/nginx/sites-available/php.test.conf && fail "limit not reset"
t site rm --user php.test

echo "=== settings"
t settings ports 9100 9110
t site add --domain port.test --no-app --skip-dns-check | grep -q 9100 || fail "port range not used"
t site rm --user port.test
t settings ports 80 90 2>/dev/null && fail "accepted low ports"
t settings email ops@example.ch
t settings email nonsense 2>/dev/null && fail "accepted a bad email"
t settings auto-updates off
x apt-config dump APT::Periodic::Unattended-Upgrade | grep -q '"0"' || fail "auto updates still on"
t settings auto-updates on
x apt-config dump APT::Periodic::Unattended-Upgrade | grep -q '"1"' || fail "auto updates off"
t settings list
t settings list | grep -q 'ops@example.ch' || fail "email not saved"
t setup --yes >/dev/null
t settings list | grep -q '9100-9110' || fail "setup lost the port range"

echo "=== upgrade"
t settings upgrade | tail -3
echo "PASS settings debian $V"
