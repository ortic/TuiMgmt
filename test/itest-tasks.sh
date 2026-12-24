#!/bin/sh
# Integration test of scheduled tasks, in the container test/itest.sh left
# running (ITEST_NAME picks another container):
#   make build-all && test/itest.sh 13 && test/itest-tasks.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; t task list 2>/dev/null || true; exit 1; }
S=/home/tk/htdocs/tk.test
U=/etc/systemd/system/tuimgmt-task-tk.test

t site rm --files --user tk.test >/dev/null 2>&1 || true
t site add --domain tk.test --no-app >/dev/null
x sh -c "echo GREETING=hi >> $S/.env"

echo "=== a task runs as the site user, in its folder, with .env"
t task add tk.test hello --schedule 'every tuesday' --command 'true' 2>/dev/null && fail "bad schedule accepted"
t task add tk.test 'a b' --schedule hourly --command 'true' 2>/dev/null && fail "bad name accepted"
t task add tk.test hello --schedule minutely --command 'echo "$GREETING from $(id -un) in $(pwd) 100%" >> out.txt'
x systemctl is-enabled tuimgmt-task-tk.test--hello.timer >/dev/null || fail "timer not enabled"
t task run tk.test hello >/dev/null
sleep 2
x grep -qx "hi from tk in $S 100%" "$S/out.txt" || fail "output: $(x cat $S/out.txt 2>&1)"
x sh -c "[ \$(stat -c %U $S/out.txt) = tk ]" || fail "owner"
t task list tk.test | grep -q 'hello .*minutely .*on .*success' || fail "list after a run"

echo "=== .env values are the same as for the app"
x runuser -u tk -- sh -c "cp $S/.env $S/.env.keep; printf '%s\\n' 'V_NAME=My Shop' 'V_URL=https://h/x?a=1&b=2' 'V_PW=pa\$\$w' \"V_MSG=it's\" >> $S/.env"
t task add tk.test env --schedule hourly --command 'env | grep ^V_ | sort > env2.txt' >/dev/null
t task run tk.test env >/dev/null
sleep 2
[ "$(x cat $S/env2.txt)" = "V_MSG=it's
V_NAME=My Shop
V_PW=pa\$\$w
V_URL=https://h/x?a=1&b=2" ] || fail "env: $(x cat $S/env2.txt)"
x runuser -u tk -- mv $S/.env.keep $S/.env
t task disable tk.test env >/dev/null
t task add tk.test env --schedule daily --command true >/dev/null
t task list tk.test | grep -q 'env .*daily .*off' || fail "changing an off task turned it on"

echo "=== the Laravel scheduler follows the site's PHP"
# Only one PHP version available (a repository without older ones): skip.
if t php list | grep -qw "8\.4"; then
  V1=$(x ls /etc/php | sort -V | tail -1)
  t site rm --files --user tkp.test >/dev/null 2>&1 || true
  t site add --domain tkp.test --type php --php "$V1" >/dev/null
  t task add tkp.test scheduler --laravel >/dev/null
  t app queue tkp.test >/dev/null
  t php install 8.4 >/dev/null 2>&1
  t site php tkp.test 8.4 >/dev/null
  t task list tkp.test | grep -q '/usr/bin/php8.4 artisan' || fail "still the old PHP"
  x grep -q '^command=/usr/bin/php8.4 artisan queue' /etc/supervisor/conf.d/tkp-test-queue.conf || fail "queue worker with the old PHP"
  t site php tkp.test "$V1" >/dev/null
  t task add tkp.test own --schedule daily --command 'php8.4 -v' >/dev/null
  t php remove 8.4 >/dev/null 2>&1 && fail "removed a PHP that a task uses"
  t site rm --files --user tkp.test >/dev/null
  t php remove 8.4 >/dev/null 2>&1 || fail "php remove"
else
  echo "no PHP 8.4 available: skipped"
fi

echo "=== the timer fires by itself"
n=$(x sh -c "wc -l < $S/out.txt")
for _ in $(seq 1 35); do sleep 2; [ "$(x sh -c "wc -l < $S/out.txt")" -gt "$n" ] && break; done
[ "$(x sh -c "wc -l < $S/out.txt")" -gt "$n" ] || fail "minutely timer didn't run"

echo "=== a failing task: result, log, alert"
t task add tk.test broken --schedule hourly --command 'echo going wrong; exit 3' >/dev/null
t task run tk.test broken >/dev/null
sleep 2
t task list tk.test | grep -q 'broken .*exit-code' || fail "failed result"
t task log tk.test broken | grep -q 'going wrong' || fail "log"
t alerts status | grep -q 'task broken of tk.test failed' || fail "alert"

echo "=== .env symlinked to /etc/shadow: the user's shell can't read it"
x runuser -u tk -- sh -c "cd $S && mv .env .env.real && ln -s /etc/shadow .env"
t task add tk.test leak --schedule hourly --command 'env > env.txt' >/dev/null
t task run tk.test leak >/dev/null
sleep 2
x grep -q 'root:' "$S/env.txt" 2>/dev/null && fail "shadow leaked"
x runuser -u tk -- sh -c "cd $S && rm .env && mv .env.real .env"

echo "=== what a run leaves in the background goes on, until the task is deleted"
t task add tk.test bg --schedule daily --command '(sleep 4; echo done > bg.txt; sleep 300) > /dev/null 2>&1 &' >/dev/null
t task run tk.test bg >/dev/null
sleep 7
x grep -qx done "$S/bg.txt" || fail "background process killed"
x sed -i '/^KillMode/d' "$U--bg.service"
t repair >/dev/null
x grep -qx 'KillMode=process' "$U--bg.service" || fail "repair left the old unit"
t task rm tk.test bg >/dev/null
sleep 1
x pgrep -u tk -f 'sleep 300' >/dev/null && fail "background process left after the task was deleted"

echo "=== cron jobs: listed, moved"
printf '%s\n' 'MAILTO=root' "*/5 * * * * tk cd $S && echo 5\\% >> cron.txt" "@reboot tk true" | docker exec -i "$NAME" sh -c 'mkdir -p /etc/cron.d; cat > /etc/cron.d/tk'
t task list tk.test | grep -q '/etc/cron.d/tk:2 ' || fail "cron job not listed"
t task adopt tk.test nightly 2>/dev/null && fail "two jobs, none chosen"
t task adopt tk.test nightly --cron /etc/cron.d/tk:3 2>/dev/null && fail "@reboot moved"
t task adopt tk.test nightly --cron /etc/cron.d/tk:2 --schedule nonsense 2>/dev/null && fail "bad schedule accepted"
x grep -q '^\*/5' /etc/cron.d/tk || fail "the cron line didn't come back"
t task adopt tk.test five --cron /etc/cron.d/tk:2 >/dev/null
x grep -q '^# moved to the tuimgmt task five of tk.test: \*/5' /etc/cron.d/tk || fail "cron line: $(x cat /etc/cron.d/tk)"
t task run tk.test five >/dev/null
sleep 2
x grep -qx '5%' "$S/cron.txt" || fail "moved job"
x rm /etc/cron.d/tk

echo "=== change, off, delete with the site"
t task add tk.test hello --schedule hourly --command 'true' >/dev/null
[ "$(t task list tk.test | grep -c '^tk.test  *hello ')" = 1 ] || fail "changed task twice"
t task list tk.test | grep -q 'hello .*hourly' || fail "schedule not changed"
t task disable tk.test hello >/dev/null
x systemctl is-enabled tuimgmt-task-tk.test--hello.timer >/dev/null 2>&1 && fail "still enabled"
t site rm --files --user tk.test >/dev/null
x sh -c "ls $U--* 2>/dev/null" && fail "units left after the site was deleted"
t alerts status | grep -q 'task broken' && fail "alert of a deleted task"
echo "PASS tasks debian $V"
