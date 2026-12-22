#!/bin/sh
# Integration test of container apps (site add --docker, deploy from stdin,
# a file and a registry-less retag, rollback, failed deploy, stop, KILL,
# site rm), in the container test/itest.sh V left running (Docker runs
# inside it; it is --privileged):
#   make build-all && test/itest.sh 13 && test/itest-docker.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
B=$(mktemp -d)
trap 'rm -rf "$B"' EXIT
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x() { docker exec "$NAME" "$@"; }
t() { docker exec -i "$NAME" sh -c 'echo "exec docker-default" > /proc/self/attr/apparmor/exec 2>/dev/null || true; exec tuimgmt "$@"' sh "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
get() { x curl -s -H "Host: $1" "http://127.0.0.1$2"; }
waitrun() {
	for _ in $(seq 40); do x supervisorctl -c /etc/supervisor/supervisord.conf status ki-test | grep -q RUNNING && x curl -sf -o /dev/null http://127.0.0.1:"$PORT"/health && return 0; sleep 0.5; done
	x supervisorctl -c /etc/supervisor/supervisord.conf status; x tail -20 /var/log/supervisor/ki-test.err.log; fail "ki-test isn't up"
}

echo "=== images (built here, FROM scratch)"
for v in v1 v2; do CGO_ENABLED=0 go build -ldflags "-X main.version=$v" -o "$B/testapp-$v" ./test/testapp; done
CGO_ENABLED=0 go build -ldflags "-X main.broken=yes" -o "$B/testapp-broken" ./test/testapp
for v in v1 v2 broken; do
	printf 'FROM scratch\nCOPY testapp-%s /testapp\nENTRYPOINT ["/testapp"]\n' "$v" > "$B/Dockerfile"
	docker build -q -t "tuimgmt-testapp:$v" "$B" >/dev/null
done

echo "=== settings docker on"
# Docker in this container can't put overlay on overlay: vfs. It also shows
# that settings docker on keeps what daemon.json has.
x sh -c 'mkdir -p /etc/docker && echo "{\"storage-driver\": \"vfs\", \"features\": {\"containerd-snapshotter\": false}}" > /etc/docker/daemon.json'
if x test -x /usr/bin/docker; then # an earlier run
	x systemctl restart docker
	t site rm ki.test >/dev/null 2>&1 || true
	x docker rmi -f ki:latest tuimgmt/ki-test:prev >/dev/null 2>&1 || true
fi
t settings docker on > /tmp/$NAME.docker 2>&1 || { tail -20 /tmp/$NAME.docker; fail "settings docker on"; }
x docker info >/dev/null || fail "dockerd not running"
x grep -q '"ip": "127.0.0.1"' /etc/docker/daemon.json || fail "daemon.json"
x grep -q '"storage-driver": "vfs"' /etc/docker/daemon.json || fail "daemon.json lost its settings"
t settings list | grep -q '^docker' || fail "settings list without docker"

echo "=== site add --docker"
t site add --domain ki.test --docker ki:latest --health /health > /tmp/$NAME.site || { cat /tmp/$NAME.site; fail "site add"; }
grep -q 'docker save ki:latest' /tmp/$NAME.site || fail "no deploy hint"
x grep -q '^user=root' /etc/supervisor/conf.d/ki-test.conf || fail "not run as root"
x grep -q '^autostart=false' /etc/supervisor/conf.d/ki-test.conf || fail "should wait for the image"
PORT=$(x sh -c "sed -n 's/^.*\"port\":\([0-9]*\).*$/\1/p' /etc/supervisor/conf.d/ki-test.conf")
echo 'GREETING="hello docker"' | docker exec -i "$NAME" runuser -u ki -- sh -c 'cat >> /home/ki/htdocs/ki.test/.env'

echo "=== deploy from stdin (docker save of another name: retagged)"
docker save tuimgmt-testapp:v1 | t app deploy ki-test - || fail "deploy v1"
x grep -q '^autostart=true' /etc/supervisor/conf.d/ki-test.conf || fail "autostart not turned on"
waitrun
sleep 1
get ki.test / | grep -q 'testapp v1 greeting=hello docker host=ki.test' || fail "v1: $(get ki.test /)"
x ps -eo args | grep -q 'hello docker' && fail ".env value in the process list"
x ss -ltn | grep -q "0.0.0.0:$PORT" && fail "app listens on all addresses"

echo "=== deploy from a file, rollback, forward"
docker save -o "$B/v2.tar" tuimgmt-testapp:v2
docker cp "$B/v2.tar" "$NAME":/root/v2.tar
t app deploy ki-test /root/v2.tar || fail "deploy v2"
waitrun
get ki.test / | grep -q 'testapp v2' || fail "v2: $(get ki.test /)"
t app rollback ki-test || fail "rollback"
waitrun
get ki.test / | grep -q 'testapp v1' || fail "after rollback: $(get ki.test /)"
t app rollback ki-test || fail "forward"
waitrun
get ki.test / | grep -q 'testapp v2' || fail "after forward: $(get ki.test /)"

echo "=== failed deploy goes back"
docker save tuimgmt-testapp:broken | t app deploy ki-test - 2>/tmp/$NAME.broken && fail "broken image deployed"
grep -q 'rolled back to the previous image' /tmp/$NAME.broken || { cat /tmp/$NAME.broken; fail "no rollback message"; }
waitrun
get ki.test / | grep -q 'testapp v2' || fail "after failed deploy: $(get ki.test /)"
t app rollback ki-test >/dev/null && waitrun && get ki.test / | grep -q "testapp v1" || fail "rollback after a failed deploy: $(get ki.test /)"
t app rollback ki-test >/dev/null && waitrun

echo "=== an image that is on the server (docker build there), under the app's own name"
docker save tuimgmt-testapp:v1 | docker exec -i "$NAME" docker load >/dev/null
x docker tag tuimgmt-testapp:v1 ki:latest # what docker build -t ki . does
t app deploy ki-test ki:latest || fail "deploy a local image"
waitrun
get ki.test / | grep -q 'testapp v1' || fail "local image: $(get ki.test /)"
t app rollback ki-test || fail "rollback to what ran before the build"
waitrun
get ki.test / | grep -q 'testapp v2' || fail "rollback after a local build: $(get ki.test /)"
x docker tag tuimgmt-testapp:v1 ki:new
t app deploy ki-test ki:new || fail "deploy ki:new"
waitrun
get ki.test / | grep -q 'testapp v1' || fail "ki:new: $(get ki.test /)"
t app rollback ki-test >/dev/null && waitrun

echo "=== stop, start, KILL of the docker client"
t app stop ki-test
sleep 1
[ -z "$(x docker ps -q --filter name=tuimgmt-ki-test)" ] || fail "container still runs after stop"
t app start ki-test
waitrun
x pkill -KILL -f 'docker run --rm --name tuimgmt-ki-test' || fail "no docker client to kill"
sleep 3
waitrun
get ki.test / | grep -q 'testapp v2' || fail "after KILL: $(get ki.test /)"

echo "=== site rm"
t site rm ki.test >/dev/null || fail "site rm"
sleep 1
[ -z "$(x docker ps -aq --filter name=tuimgmt-ki-test)" ] || fail "container left after site rm"
echo "docker OK"
