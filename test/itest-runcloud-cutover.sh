#!/bin/sh
# Integration test of the whole RunCloud import: stage, check, a cutover
# that fails and rolls back by itself, cutover, rollback, cutover, clean-up.
#   make build-all && test/itest-runcloud-cutover.sh 26.04
# Starts its own container (no tuimgmt setup) with a fake RunCloud: packages
# from a local apt repository with RunCloud's relations (nginx-rc conflicts
# with nginx, runcloud-agent needs nginx-rc), nginx-rc a static web server
# on port 80, RunCloud's configuration files for one PHP app.
set -eu
V=${1:-26.04}
IMG=$(test/image.sh "$V")
NAME=${ITEST_NAME:-tuimgmt-itest-rc-$V}
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --privileged --cgroupns=host \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock "$IMG" >/dev/null
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
sleep 3
# Certificates come from Pebble, as in itest-certs.sh.
docker network create tuimgmt-net >/dev/null 2>&1 || true
docker start tuimgmt-pebble >/dev/null 2>&1 || docker run -d --name tuimgmt-pebble --network tuimgmt-net --network-alias pebble \
  -e PEBBLE_VA_ALWAYS_VALID=1 -e PEBBLE_WFE_NONCEREJECT=0 ghcr.io/letsencrypt/pebble:latest >/dev/null
docker network connect tuimgmt-net "$NAME"
docker exec "$NAME" sh -c 'echo "$(hostname -I | cut -d" " -f1) hub.test hub2.test" >> /etc/hosts'
# Everything under Docker's AppArmor profile (see itest.sh: the host's
# profile for mariadbd hits unconfined processes).
x() { docker exec -i -e TUIMGMT_ACME_SERVER=https://pebble:14000/dir "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec "$@"' sh "$@"; }
t() { x tuimgmt "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
U=demo; W=/home/$U/webapps/demo; D=/home/$U/htdocs/demo.test
get() { x curl -sS --max-time 10 --resolve "demo.test:$1:127.0.0.1" "http://demo.test:$1/${2:-}"; }
client() { x curl -sS --max-time 10 --resolve "client.test:80:127.0.0.1" "http://client.test/"; }
active() { [ "$(x systemctl is-active "$1" 2>/dev/null || true)" = active ]; }
installed() { x dpkg-query -W -f='${db:Status-Status}' "$1" 2>/dev/null | grep -qx installed; }

echo "=== a RunCloud server"
x sh -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mariadb-server redis-server python3-minimal apt-utils acl rsync firewalld fail2ban >/dev/null && systemctl enable --now firewalld && firewall-cmd -q --permanent --add-port=22/tcp --add-port=80/tcp --add-port=443/tcp && firewall-cmd -q --reload'
x sh -s <<'EOF'
set -e
mkdeb() { # name depends conflicts unit-command
  d=/srv/build/$1; mkdir -p $d/DEBIAN $d/lib/systemd/system $d/usr/share/doc/$1 && echo fake > $d/usr/share/doc/$1/README
  { echo "Package: $1"; echo "Version: 1.0-1"; echo "Architecture: all"; echo "Maintainer: test <t@t>"
    [ -n "$2" ] && echo "Depends: $2"; [ -n "$3" ] && echo "Conflicts: $3" && echo "Replaces: $3"
    echo "Description: fake RunCloud package"; } > $d/DEBIAN/control
  if [ -n "$4" ]; then
    unit=$1; [ "$1" = php82rc ] && unit=php82rc-fpm
    printf '[Service]\nExecStart=%s\n[Install]\nWantedBy=multi-user.target\n' "$4" > $d/lib/systemd/system/$unit.service
    printf '#!/bin/sh\nsystemctl daemon-reload\nsystemctl enable --now %s.service || true\n' $unit > $d/DEBIAN/postinst
    chmod 755 $d/DEBIAN/postinst
  fi
  dpkg-deb -b -Zgzip $d /srv/rc/ >/dev/null
}
mkdir -p /srv/rc
mkdeb nginx-rc "" nginx "/usr/bin/python3 -m http.server 80 --bind 0.0.0.0 --directory /home/demo/webapps/demo/public"
mkdeb apache2-rc "" apache2 "/bin/sleep infinity"
mkdeb php82rc "" "" "/bin/sleep infinity"
mkdeb php82rc-pecl-imagick php82rc ""  ""
mkdeb runcloud-agent "nginx-rc, apache2-rc, php82rc" "" "/bin/sleep infinity"
cd /srv/rc && apt-ftparchive packages . > Packages
printf 'Types: deb\nURIs: file:/srv/rc\nSuites: ./\nTrusted: yes\n' > /etc/apt/sources.list.d/runcloud.sources
apt-get update -qq 2>/dev/null; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq runcloud-agent >/dev/null && dpkg -i /srv/rc/php82rc-pecl-imagick_*.deb >/dev/null
EOF
x sh -s <<EOF
set -e
useradd -m -s /bin/bash $U && groupadd -g 1500 users-rc && usermod -aG users-rc $U
install -d -m 755 /home/$U/webapps /home/$U/logs/nginx && echo old-log > /home/$U/logs/nginx/x.log
install -d -o $U -g $U $W $W/public $W/storage /home/$U/.ssh
echo '<?php echo "demo-php " . PHP_MAJOR_VERSION . "." . PHP_MINOR_VERSION;' > $W/public/index.php
printf 'APP_ENV=production\nDB_CONNECTION=mysql\nDB_HOST=localhost\nDB_DATABASE=$U\nDB_USERNAME=$U\nDB_PASSWORD=pw-demo\nQUEUE_CONNECTION=redis\n' > $W/.env
chown -R $U:$U $W && chmod 755 /home/$U && setfacl -m g:users-rc:--- /home/$U
install -d -m 755 /opt/RunCloud/.ssh /opt/RunCloud/letsencrypt && echo KEY > /opt/RunCloud/.ssh/${U}_rsa && chown $U:$U /opt/RunCloud/.ssh/${U}_rsa
ln -s /opt/RunCloud/.ssh/${U}_rsa /home/$U/.ssh/id_rsa && chown -h $U:$U /home/$U/.ssh/id_rsa
mkdir -p /etc/nginx-rc/conf.d/demo.d /etc/nginx-rc/conf.d/demo.domains.d /etc/nginx-rc/extra.d /etc/php82rc/fpm.d
echo 'include /etc/nginx-rc/conf.d/demo.domains.d/*.conf;' > /etc/nginx-rc/conf.d/demo.conf
printf 'client_max_body_size 256m;\nroot $W/public;\nlocation ~ /.well-known/acme-challenge { root /opt/RunCloud/letsencrypt; }\nlocation / { include /etc/nginx-rc/conf.d/demo.d/proxy.conf; }\n' > /etc/nginx-rc/conf.d/demo.d/main.conf
echo 'proxy_pass http://backend;' > /etc/nginx-rc/conf.d/demo.d/proxy.conf
printf 'server {\n  server_name demo.test;\n  listen 80;\n  include /etc/nginx-rc/conf.d/demo.d/main.conf;\n}\n' > /etc/nginx-rc/conf.d/demo.domains.d/demo.test.conf
printf 'server {\n  server_name demo.abc.p.runcloud.link;\n  listen 80;\n}\n' > /etc/nginx-rc/conf.d/demo.domains.d/demo.abc.p.runcloud.link.conf
printf '[demo]\nuser = $U\nphp_value[memory_limit] = 256M\nphp_value[upload_max_filesize] = 256M\n' > /etc/php82rc/fpm.d/demo.conf
# a second app with the same folder (one site in tuimgmt) and one to leave out
for a in client old; do
  mkdir -p /etc/nginx-rc/conf.d/\$a.d /etc/nginx-rc/conf.d/\$a.domains.d
  echo "include /etc/nginx-rc/conf.d/\$a.domains.d/*.conf;" > /etc/nginx-rc/conf.d/\$a.conf
  sed "s/demo\\.d/\$a.d/g" /etc/nginx-rc/conf.d/demo.d/main.conf > /etc/nginx-rc/conf.d/\$a.d/main.conf
  cp /etc/nginx-rc/conf.d/demo.d/proxy.conf /etc/nginx-rc/conf.d/\$a.d/
  sed "s/demo\\.test/\$a.test/" /etc/nginx-rc/conf.d/demo.domains.d/demo.test.conf > /etc/nginx-rc/conf.d/\$a.domains.d/\$a.test.conf
  sed "s/\\[demo\\]/[\$a]/" /etc/php82rc/fpm.d/demo.conf > /etc/php82rc/fpm.d/\$a.conf
done
# two apps with HTTPS and one folder; one of the names has no DNS
useradd -m -s /bin/bash hub && usermod -aG users-rc hub && install -d -m 755 /home/hub/webapps
install -d -o hub -g hub /home/hub/webapps/hub /home/hub/webapps/hub/public
echo '<?php echo "hub ", \$_SERVER["HTTP_HOST"], " ", \$_SERVER["HTTPS"] ?? "off";' > /home/hub/webapps/hub/public/index.php && chown hub:hub /home/hub/webapps/hub/public/index.php
for a in hub hub2; do
  mkdir -p /etc/nginx-rc/conf.d/\$a.d /etc/nginx-rc/conf.d/\$a.domains.d
  echo "include /etc/nginx-rc/conf.d/\$a.domains.d/*.conf;" > /etc/nginx-rc/conf.d/\$a.conf
  sed "s/demo\\.d/\$a.d/g; s#$W#/home/hub/webapps/hub#" /etc/nginx-rc/conf.d/demo.d/main.conf > /etc/nginx-rc/conf.d/\$a.d/main.conf
  cp /etc/nginx-rc/conf.d/demo.d/proxy.conf /etc/nginx-rc/conf.d/\$a.d/
  printf "[\$a]\nuser = hub\n" > /etc/php82rc/fpm.d/\$a.conf
done
printf 'server {\n  server_name hub.test;\n  listen 443 ssl;\n  ssl_certificate x;\n}\n' > /etc/nginx-rc/conf.d/hub.domains.d/hub.test.conf
printf 'server {\n  server_name hub2.test nodns.test;\n  listen 443 ssl;\n  ssl_certificate x;\n}\n' > /etc/nginx-rc/conf.d/hub2.domains.d/hub2.test.conf
printf '[mysqld]\nbind-address=0.0.0.0\n' > /etc/mysql/mariadb.conf.d/99-server.cnf
mkdir -p /etc/fail2ban && printf '[DEFAULT]\nbanaction = iptables\n' > /etc/fail2ban/jail.local
systemctl restart mariadb
mariadb -e "CREATE DATABASE $U; CREATE USER '$U'@'%' IDENTIFIED BY 'pw-demo'; GRANT ALL ON $U.* TO '$U'@'%'"
EOF
x redis-cli rpush queues:default job1 >/dev/null
redis_open() { [ "$(x redis-cli lrange queues:default 0 -1 2>&1)" = job1 ] || fail "Redis without an account: $1"; }
active nginx-rc || fail "fake nginx-rc not running"
active firewalld || fail "firewalld not running"
get 80 | grep -q index.php || fail "RunCloud doesn't serve"

echo "=== plan + stage"
t import runcloud skip old | grep -qx "Left out: old" || fail skip
t import runcloud skip nope 2>/dev/null && fail "skip takes an unknown name"
t import runcloud > /tmp/rcc-plan.log
grep -q "to   $D  (php site" /tmp/rcc-plan.log || { cat /tmp/rcc-plan.log; fail plan; }
grep -q "uses Redis (QUEUE_CONNECTION)" /tmp/rcc-plan.log || fail "plan: Redis note"
grep -q "one site for 2 RunCloud apps" /tmp/rcc-plan.log || { cat /tmp/rcc-plan.log; fail "plan: apps not joined"; }
grep -q "nodns.test has no DNS record: it gets no certificate" /tmp/rcc-plan.log || { cat /tmp/rcc-plan.log; fail "plan: DNS"; }
grep -q "old.test" /tmp/rcc-plan.log && fail "plan: skipped app"
RPID=$(x systemctl show -p MainPID --value redis-server)
t import runcloud stage > /tmp/rcc-stage.log 2>&1 || { tail -40 /tmp/rcc-stage.log; fail stage; }
grep -q "skipped while RunCloud serves" /tmp/rcc-stage.log || fail "stage: no reload skipped"
redis_open "after the stage"
[ "$(x systemctl show -p MainPID --value redis-server)" = "$RPID" ] || fail "the stage restarted Redis"
installed nginx && fail "stage installed nginx"
installed nginx-common || fail "no nginx-common"
active nginx-rc || fail "nginx-rc stopped by the stage"
get 80 | grep -q index.php || fail "RunCloud doesn't serve after the stage"
x test -f /etc/nginx/sites-available/demo.test.conf || fail "no vhost"
active php8.3-fpm || active php8.4-fpm || active php8.5-fpm || fail "no PHP-FPM"
[ "$(x ls /home/$U/htdocs)" = demo.test ] || fail "stage: not exactly one site folder"
x test -e /etc/nginx/sites-available/client.test.conf && fail "stage: a site of its own for the second app"
t import runcloud skip client 2>/dev/null && fail "skip after the stage"
grep -q "nodns.test: has no DNS record" /tmp/rcc-stage.log || fail "stage: the name without DNS isn't reported"
[ "$(x ls /etc/letsencrypt/renewal | tr '\n' ' ')" = "hub.test.conf hub2.test.conf " ] || fail "stage: certificates: $(x ls /etc/letsencrypt/renewal)"
installed php8.3-imagick || fail "imagick not installed"
[ "$(x stat -c %a /home/$U)" = 755 ] || fail "home mode changed while RunCloud serves"
x sh -c "ls /var/lib/tuimgmt/runcloud/debs-new/nginx_*.deb /var/lib/tuimgmt/runcloud/debs-rollback/nginx-rc_*.deb /var/lib/tuimgmt/runcloud/debs-rollback/runcloud-agent_*.deb" >/dev/null || fail "packages not downloaded"
x test -f /usr/sbin/policy-rc.d && fail "policy-rc.d left"
x grep -q '"phase": "staged"' /etc/tuimgmt/runcloud-import.json || fail "phase"
t import runcloud stage > /tmp/rcc-stage2.log 2>&1 || { tail -20 /tmp/rcc-stage2.log; fail "stage again"; }

echo "=== check"
t import runcloud check > /tmp/rcc-check.log 2>&1 || { cat /tmp/rcc-check.log; fail check; }
cat /tmp/rcc-check.log | grep "RunCloud:"
grep -q "tuimgmt: 200" /tmp/rcc-check.log || fail "check: tuimgmt doesn't answer 200"
x curl -s --max-time 5 http://127.0.0.1:18080/ >/dev/null 2>&1 && fail "staging nginx still running"

echo "=== a cutover that fails rolls back by itself"
x sh -c 'echo "this is broken;" > /etc/nginx/conf.d/zz-broken.conf'
t import runcloud cutover > /tmp/rcc-fail.log 2>&1 && fail "broken cutover succeeded"
grep -q "rolled back" /tmp/rcc-fail.log || { tail -30 /tmp/rcc-fail.log; fail "no rollback"; }
x rm /etc/nginx/conf.d/zz-broken.conf
active nginx-rc || fail "nginx-rc not back after the failed cutover"
redis_open "after the failed cutover"
installed runcloud-agent || fail "runcloud-agent not back"
get 80 | grep -q index.php || fail "RunCloud doesn't serve after the failed cutover"
x test -f /etc/mysql/mariadb.conf.d/99-server.cnf || fail "99-server.cnf not back"

echo "=== cutover"
t import runcloud cutover > /tmp/rcc-cut.log 2>&1 || { tail -40 /tmp/rcc-cut.log; fail cutover; }
installed nginx-rc && fail "nginx-rc still installed"
active nginx || fail "nginx not running"
get 80 | grep -q "demo-php 8\." || fail "the site doesn't answer through tuimgmt"
client | grep -q "demo-php 8\." || fail "the joined app's name doesn't answer"
grep -q "http://client.test/  200" /tmp/rcc-cut.log || fail "cutover: the second name isn't asked"
for n in hub.test hub2.test; do
  [ "$(x curl -sk --resolve "$n:443:127.0.0.1" "https://$n/")" = "hub $n on" ] || fail "https://$n after the cutover"
  x sh -c "echo | openssl s_client -connect 127.0.0.1:443 -servername $n 2>/dev/null | openssl x509 -noout -ext subjectAltName" | grep -q "DNS:$n\$" || fail "$n: not its own certificate"
done
[ "$(x curl -s --resolve nodns.test:80:127.0.0.1 http://nodns.test/)" = "hub nodns.test off" ] || fail "the name without a certificate over HTTP"
x grep -rq /opt/RunCloud /etc/letsencrypt/renewal && fail "renewals still use RunCloud's folder"
[ "$(x stat -c %a /home/$U)" = 750 ] || fail "home mode"
x sh -c 'ufw status | grep -q "Status: active"' || fail "ufw"
active fail2ban || fail "fail2ban not running after the cutover (firewalld took it along?)"
redis_open "after the cutover"
grep -q "settings redis shared off" /tmp/rcc-cut.log || fail "no hint about Redis"
active firewalld && fail "firewalld still running"
x sh -c 'ss -ltn | grep -q "127.0.0.1:3306"' || fail "MariaDB isn't on 127.0.0.1 only"
x test -f /etc/mysql/mariadb.conf.d/99-server.cnf.runcloud-import || fail "99-server.cnf not set aside"
[ "$(x cat /home/$U/.ssh/id_rsa)" = KEY ] || fail "deploy key"

echo "=== rollback"
x sh -c "echo after-cutover > $D/storage/new.txt && chown $U:$U $D/storage/new.txt"
t import runcloud rollback > /tmp/rcc-rb.log 2>&1 || { tail -30 /tmp/rcc-rb.log; fail rollback; }
redis_open "after the rollback"
active nginx-rc || fail "nginx-rc not back"
active nginx && fail "nginx still running"
get 80 | grep -q index.php || fail "RunCloud doesn't serve after the rollback"
[ "$(x cat $W/storage/new.txt)" = after-cutover ] || fail "files written after the cutover not synced back"
[ "$(x stat -c %a /home/$U)" = 755 ] || fail "home mode not restored"
x sh -c 'ufw status | grep -q "Status: inactive"' || fail "ufw still on"
active firewalld || fail "firewalld not back"

echo "=== cutover again + clean-up"
t import runcloud cutover > /tmp/rcc-cut2.log 2>&1 || { tail -30 /tmp/rcc-cut2.log; fail "cutover again"; }
get 80 | grep -q "demo-php" || fail "site after the second cutover"
active fail2ban || fail "fail2ban after the second cutover"
x sh -c 'ufw status | grep -q "Status: active"' || fail "ufw after the second cutover"
t import runcloud cleanup > /tmp/rcc-clean.log 2>&1 || { tail -30 /tmp/rcc-clean.log; fail cleanup; }
for p in runcloud-agent nginx-rc apache2-rc php82rc php82rc-pecl-imagick; do
  x dpkg-query -W -f='${db:Status-Status}' $p 2>/dev/null | grep -q . && [ "$(x dpkg-query -W -f='${db:Status-Status}' $p)" != not-installed ] && fail "$p left"
done
x test -e $W && fail "webapps left"
x test -e /home/$U/logs && fail "logs left in the home"
x test -f /var/backups/tuimgmt/runcloud/$U-logs/nginx/x.log || fail "logs not kept"
x test -e /opt/RunCloud && fail "/opt/RunCloud left"
x test -e /etc/apt/sources.list.d/runcloud.sources && fail "apt source left"
x getfacl -p /home/$U 2>/dev/null | grep -q users-rc && fail "ACL left"
x getent group users-rc >/dev/null && fail "group users-rc left"
[ "$(x mariadb -N -e "SELECT COUNT(*) FROM mysql.user WHERE User='$U' AND Host='%'")" = 0 ] || fail "$U@% left"
x mariadb -u $U -ppw-demo -h localhost -N -e "SELECT 1" $U >/dev/null || fail "$U@localhost login"
get 80 | grep -q "demo-php" || fail "site after the clean-up"
t import runcloud | grep -q "no RunCloud\|nothing; the import is done" || true
t setup --yes > /tmp/rcc-setup.log 2>&1 || { tail -20 /tmp/rcc-setup.log; fail "setup after the import"; }
redis_open "after a setup"
t site attach demo.test redis > /dev/null || fail "attach redis"
URL=$(x sed -n 's/^REDIS_URL=//p' $D/.env | tr -d '"')
[ "$(x redis-cli --no-auth-warning -u "$URL" set demo_test:k v)" = OK ] || fail "the site's Redis user"
redis_open "after the attach"
t settings redis shared off >/dev/null || fail "shared off"
x redis-cli ping 2>&1 | grep -q NOAUTH || fail "Redis still open"
[ "$(x redis-cli --no-auth-warning -u "$URL" get demo_test:k)" = v ] || fail "the site's Redis user after shared off"
echo "OK: RunCloud import (stage, check, failed cutover, cutover, rollback, clean-up)"
