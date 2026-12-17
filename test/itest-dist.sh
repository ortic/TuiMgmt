#!/bin/sh
# Integration test of the .deb package and of `tuimgmt update`:
#   make release VERSION=v9.9.9 && test/itest-dist.sh 13
# (needs no set-up container; serves dist/ over HTTP from this host)
set -eu
V=${1:-13}
NAME=tuimgmt-dist-$V
PORT=18765
fail() { echo "FAIL: $*"; exit 1; }
x() { docker exec "$NAME" "$@"; }
DEB=$(ls dist/tuimgmt_*_amd64.deb | head -1)
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" "$(test/image.sh "$V")" sleep infinity >/dev/null
python3 -m http.server -d dist -b 0.0.0.0 $PORT >/dev/null 2>&1 &
SRV=$!
trap 'kill $SRV 2>/dev/null; docker rm -f "$NAME" >/dev/null 2>&1' EXIT
GW=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}' "$NAME")

echo "=== .deb"
docker cp "$DEB" "$NAME":/root/t.deb
x sh -c 'dpkg -i /root/t.deb >/dev/null' || fail "dpkg -i"
x tuimgmt --version | grep -q 'v9.9.9' || fail "version"
x tuimgmt update 2>&1 | grep -q 'belongs to the package tuimgmt' || fail "update of the package's binary not refused"
x sh -c 'stat -c %a /' | grep -q 755 || fail "/ lost its mode"
x dpkg -r tuimgmt >/dev/null

echo "=== update from an old binary"
make -s build >/dev/null
docker cp bin/tuimgmt "$NAME":/usr/local/bin/tuimgmt
x tuimgmt --version | grep -vq 'v9.9.9' || fail "test binary is already v9.9.9"
x sh -c "TUIMGMT_BASE=http://$GW:$PORT tuimgmt update --check" | grep -q differs || fail "check"
x sh -c "TUIMGMT_BASE=http://$GW:$PORT tuimgmt update" | grep -q 'v9.9.9' || fail "update"
x tuimgmt --version | grep -q 'v9.9.9' || fail "not replaced"
x sh -c "TUIMGMT_BASE=http://$GW:$PORT tuimgmt update" | grep -q 'up to date' || fail "second update"
x sh -c 'ls -a /usr/local/bin | grep -q tuimgmt-update' && fail "temp file left"
echo "PASS dist debian $V"
