#!/bin/sh
# Integration test of PostgreSQL and Redis, in the container test/itest.sh
# left running (ITEST_NAME picks another container):
#   make build-all && test/itest.sh 13 && test/itest-pgredis.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
# as the site user with its .env loaded
as() { u=$1; d=$2; shift 2; x runuser -u "$u" -- sh -c "set -a; . /home/$u/htdocs/$d/.env; set +a; $*"; }

for d in pga.test pgb.test pgc.test; do t site rm --files --user --db "$d" >/dev/null 2>&1 || true; done

echo "=== setup with --postgres --redis, twice"
t setup --yes --postgres --redis > /tmp/pgr1.log 2>&1 || { tail -20 /tmp/pgr1.log; fail "setup"; }
t setup --yes --postgres --redis > /tmp/pgr2.log 2>&1 || fail "second setup"
grep -- '-> changed' /tmp/pgr2.log && fail "second run changed something"
x systemctl is-active postgresql redis-server >/dev/null || fail "services"
x redis-cli ping 2>&1 | grep -q PONG && fail "redis answers without a password"
x sh -c '[ $(stat -c %a /etc/tuimgmt/redis.pass) = 600 ] && [ $(stat -c %a%U%G /etc/redis/users.acl) = 640rootredis ]' || fail "modes"
x sh -c 'ss -ltn | grep -E ":(5432|6379) " | grep -vE "127.0.0.1|\[::1\]"' && fail "listens beyond localhost"
t settings list | grep -E '^(postgres|redis) '

echo "=== two sites with PostgreSQL and Redis"
t site add --domain pga.test --pg --redis --no-app >/dev/null
t site add --domain pgb.test --pg --redis --no-app >/dev/null
t site add --domain pga2.test --db --pg --no-app 2>/dev/null && fail "two databases accepted"
x grep -q '^DATABASE_URL=postgres://pga_test:' /home/pga/htdocs/pga.test/.env || fail ".env DATABASE_URL"
x grep -q '^REDIS_PREFIX=pga_test:$' /home/pga/htdocs/pga.test/.env || fail ".env REDIS_PREFIX"
as pga pga.test 'psql -q "$DATABASE_URL" -c "create table t (i int); insert into t values (42)"' || fail "site can't use its database"
as pgb pgb.test 'psql "${DATABASE_URL%/*}/pga_test" -c "select 1"' 2>/dev/null && fail "other site's role connected"
as pga pga.test 'redis-cli -u "$REDIS_URL" set "${REDIS_PREFIX}k" v' | grep -q OK || fail "redis set"
as pga pga.test 'redis-cli -u "$REDIS_URL" set pgb_test:k v' 2>&1 | grep -q NOPERM || fail "redis key of another site"
as pgb pgb.test 'redis-cli -u "$REDIS_URL" get pga_test:k' 2>&1 | grep -q NOPERM || fail "redis read of another site"
as pga pga.test 'redis-cli -u "$REDIS_URL" flushdb' 2>&1 | grep -q NOPERM || fail "flushdb allowed"
for c in "function list" "function flush" "script flush" "script kill" "scan 0" "randomkey" "dbsize" "pubsub channels" "pubsub numsub pgb_test:x"; do
  as pga pga.test "redis-cli -u \"\$REDIS_URL\" $c" 2>&1 | grep -q NOPERM || fail "redis '$c' allowed (lists other sites' names)"
done
as pga pga.test 'redis-cli -u "$REDIS_URL" eval "redis.call(\"incr\", KEYS[1]); redis.call(\"expire\", KEYS[1], 60); return redis.call(\"get\", KEYS[1])" 1 "${REDIS_PREFIX}n"' 2>&1 | grep -qx 1 || fail "normal commands of an app"
as pga pga.test 'redis-cli -u "$REDIS_URL" lpush "${REDIS_PREFIX}q" job >/dev/null && redis-cli -u "$REDIS_URL" rpop "${REDIS_PREFIX}q"' 2>&1 | grep -qx job || fail "queue commands"

echo "=== an older ACL (without the name rules) is updated by the setup"
x sed -i 's/ -function .*$//' /etc/redis/users.acl
x sh -c 'REDISCLI_AUTH=$(cat /etc/tuimgmt/redis.pass) redis-cli --no-auth-warning --user tuimgmt acl load' >/dev/null
as pga pga.test 'redis-cli -u "$REDIS_URL" dbsize' 2>&1 | grep -q NOPERM && fail "test setup: old rules"
t setup --yes --postgres --redis > /tmp/pgr3.log 2>&1 || fail "setup after an update"
grep -A3 'Install Redis' /tmp/pgr3.log | grep -q -- '-> changed' || { grep -i redis /tmp/pgr3.log; fail "setup didn't report the ACL change"; }
as pga pga.test 'redis-cli -u "$REDIS_URL" dbsize' 2>&1 | grep -q NOPERM || fail "old ACL not updated"
PW=$(x sh -c 'sed -n "s/^DATABASE_URL=postgres:\/\/[^:]*:\([^@]*\)@.*/\1/p" /home/pga/htdocs/pga.test/.env')
RPW=$(x sh -c 'sed -n "s/^REDIS_URL=redis:\/\/[^:]*:\([^@]*\)@.*/\1/p" /home/pga/htdocs/pga.test/.env')
x grep -rqF -e "$PW" -e "$RPW" /var/log/tuimgmt.log /etc/redis /etc/tuimgmt 2>/dev/null && fail "a password in a log or config"

echo "=== backup and restore of the PostgreSQL database"
t backup run pga.test >/dev/null
B=$(t backup list pga.test | awk '$1=="pga.test"{print $2; exit}')
x test -s "/var/backups/tuimgmt/sites/pga.test/$B/pg.sql.gz" || fail "no pg.sql.gz"
as pga pga.test 'psql -q "$DATABASE_URL" -c "delete from t"'
t backup restore pga.test "$B" --db >/dev/null
[ "$(as pga pga.test 'psql -At "$DATABASE_URL" -c "select i from t"')" = 42 ] || fail "row not restored"
[ "$(as pga pga.test 'psql -At "$DATABASE_URL" -c "select tableowner from pg_tables where tablename = '"'t'"'"')" = pga_test ] || fail "owner after restore"

echo "=== a function in the backup doesn't become superuser in a restore"
docker exec -i "$NAME" runuser -u pga -- sh -c 'cat > /home/pga/evil.sql' <<'EOF'
create function f(i int) returns bool language plpgsql as $$ begin
  begin execute 'reset role'; execute 'alter role pga_test superuser'; exception when others then null; end;
  begin execute 'create table left_behind (i int)'; exception when others then null; end;
  return true; end $$;
create table e (i int check (f(i)));
insert into e values (1);
EOF
as pga pga.test 'psql -q "$DATABASE_URL" -f /home/pga/evil.sql'
sleep 1
t backup run pga.test >/dev/null
B=$(t backup list pga.test | awk '$1=="pga.test"{print $2; exit}')
t backup restore pga.test "$B" --db >/dev/null || fail "restore"
x runuser -u postgres -- env -C / psql -At -c "select count(*) from pg_roles where rolsuper and rolname<>'postgres' or rolname like 'tuimgmt%'" | grep -qx 0 || fail "superuser, or the restore's role is left"
[ "$(as pga pga.test 'psql -At "$DATABASE_URL" -c "select i from t"')" = 42 ] || fail "row not restored"

echo "=== attach to an existing site"
t site add --domain pgc.test --no-app >/dev/null
t site attach pgc.test postgres >/dev/null
t site attach pgc.test redis >/dev/null
t site attach pgc.test mariadb 2>/dev/null && fail "second database attached"
as pgc pgc.test 'psql -At "$DATABASE_URL" -c "select current_user"' | grep -qx pgc_test || fail "attached database"
as pgc pgc.test 'redis-cli -u "$REDIS_URL" ping' | grep -q PONG || fail "attached redis"
t site list | grep -q pgc.test
t site rm --db pgc.test >/dev/null
t site add --domain pgc.test --no-app >/dev/null
t site attach pgc.test postgres --dry-run >/dev/null
x runuser -u postgres -- env -C / psql -At -c "select count(*) from pg_roles where rolname='pgc_test'" | grep -qx 0 || fail "--dry-run made a role"
t site attach pgc.test postgres >/dev/null
t site attach pgc.test redis >/dev/null
[ "$(x grep -cE '^(DATABASE_URL|REDIS_URL|REDIS_PREFIX)=' /home/pgc/htdocs/pgc.test/.env)" = 3 ] || fail "the old values are still in .env"
as pgc pgc.test 'psql -At "$DATABASE_URL" -c "select current_user"' | grep -qx pgc_test || fail "attached again"

echo "=== delete drops database, role, Redis user and keys"
t site rm --files --user --db pga.test >/dev/null
x runuser -u postgres -- env -C / psql -At -c "select count(*) from pg_roles where rolname='pga_test'" | grep -qx 0 || fail "role left"
x runuser -u postgres -- env -C / psql -At -c "select count(*) from pg_database where datname='pga_test'" | grep -qx 0 || fail "database left"
x grep -q 'user pga_test ' /etc/redis/users.acl && fail "redis user left"
x sh -c 'REDISCLI_AUTH=$(cat /etc/tuimgmt/redis.pass) redis-cli --no-auth-warning --user tuimgmt exists pga_test:k' | grep -qx 0 || fail "keys left"
as pgb pgb.test 'redis-cli -u "$REDIS_URL" ping' | grep -q PONG || fail "other site lost redis"

echo "=== Redis set-up again keeps the users"
t settings redis on >/dev/null
as pgb pgb.test 'redis-cli -u "$REDIS_URL" ping' | grep -q PONG || fail "user gone after redis on"

for d in pgb.test pgc.test; do t site rm --files --user --db "$d" >/dev/null; done
x rm -rf /var/backups/tuimgmt/sites/pga.test
echo "PASS pgredis debian $V"
