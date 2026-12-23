#!/bin/sh
# Integration test of tuimgmt-fleet and `tuimgmt status`: from this host
# over real SSH into the container test/itest.sh left running (ITEST_NAME
# picks another container):
#   make build build-all && test/itest.sh 13 && test/itest-fleet.sh 13
set -eu
V=${1:-13}
NAME=${ITEST_NAME:-tuimgmt-itest-$V}
make -s build
T=$(mktemp -d)
x() { docker exec "$NAME" "$@"; }
fail() { echo "FAIL: $*"; exit 1; }
docker cp bin/tuimgmt-linux-amd64 "$NAME":/usr/local/bin/tuimgmt
x sh -c 'command -v sudo >/dev/null || { apt-get update -qq && apt-get install -y -qq sudo; }' >/dev/null
trap 'rm -rf "$T"; x sh -c "[ -e /root/tuimgmt.away ] && mv /root/tuimgmt.away /usr/local/bin/tuimgmt; rm -f /etc/sudoers.d/tuimgmt-fleet; userdel -rf fleety" >/dev/null 2>&1 || true' EXIT
IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")

# an ssh with a config of its own (ssh ignores $HOME)
ssh-keygen -q -t ed25519 -N "" -C fleet -f "$T/key"
mkdir -p "$T/bin" "$T/conf"
# RemoteCommand and RequestTTY as the README suggests for working by hand
cat > "$T/ssh_config" <<C
Host nokey
  User nobody
  IdentityFile /dev/null
Host down
  Port 1
Host web down
  User fleety
  IdentityFile $T/key
Host *
  HostName $IP
  IdentitiesOnly yes
  UserKnownHostsFile $T/known
  RequestTTY yes
  RemoteCommand sudo tuimgmt
C
printf '#!/bin/sh\nexec /usr/bin/ssh -F %s "$@"\n' "$T/ssh_config" > "$T/bin/ssh"; chmod +x "$T/bin/ssh"
export XDG_CONFIG_HOME="$T/conf" PATH="$T/bin:$PATH"
fleet() { bin/tuimgmt-fleet "$@"; }

x sh -c 'userdel -rf fleety 2>/dev/null; useradd -m -s /bin/bash -G sudo fleety && echo fleety:pw1 | chpasswd && install -d -o fleety -m 700 /home/fleety/.ssh'
docker cp "$T/key.pub" "$NAME":/home/fleety/.ssh/authorized_keys
x sh -c 'chown fleety: /home/fleety/.ssh/authorized_keys; chmod 600 /home/fleety/.ssh/authorized_keys; mkdir -p /run/sshd; systemctl start ssh; rm -f /etc/sudoers.d/tuimgmt-fleet'

echo "=== tuimgmt status"
x tuimgmt status | grep -q '^Disk /' || fail "text"
x tuimgmt status --json | python3 -c 'import json,sys; s=json.load(sys.stdin); assert s["schema"]==1 and s["setup"] and s["mem_total"] and s["updates"] is not None and s["os"], s' || fail "json"
x runuser -u fleety -- tuimgmt status --json 2>/dev/null && fail "without root"

echo "=== add: what can go wrong"
fleet add web 2>"$T/e" && fail "unknown host key accepted"
grep -q 'unknown SSH host key' "$T/e" || fail "host key: $(cat "$T/e")"
ssh-keyscan -t ed25519 "$IP" 2>/dev/null > "$T/known"
fleet add nokey 2>"$T/e" && fail "refused login accepted"
grep -q 'login refused' "$T/e" || fail "auth: $(cat "$T/e")"
fleet add down 2>"$T/e" && fail "unreachable server accepted"
grep -q 'unreachable: ' "$T/e" || fail "down: $(cat "$T/e")"
fleet add -- '-oProxyCommand=touch /tmp/x' 2>/dev/null && fail "option as host"
[ -z "$(fleet list)" ] || fail "something was saved"

echo "=== sudo asks for a password: only the status rule is missing"
fleet add web --name shop --group production > "$T/o"
grep -q 'sudo needs a password' "$T/o" || fail "$(cat "$T/o")"
RULE=$(grep NOPASSWD "$T/o")
[ "$RULE" = "fleety ALL=(root) NOPASSWD: /usr/local/bin/tuimgmt status --json" ] || fail "rule: $RULE"
x sh -c 'echo "$1" > /etc/sudoers.d/tuimgmt-fleet && chmod 440 /etc/sudoers.d/tuimgmt-fleet && visudo -cq' sh "$RULE" || fail "sudo refuses the rule"
fleet status --json shop | python3 -c 'import json,sys; s=json.load(sys.stdin); assert s["name"]=="shop" and s["status"]["host"], s' || fail "status over ssh"
ssh -o RemoteCommand=none -T web sudo -n tuimgmt site list 2>/dev/null && fail "the rule allows more than the status"

echo "=== problems"
x systemctl stop nginx
fleet status > "$T/o" && fail "exit code with a problem"
grep -q 'service nginx is inactive' "$T/o" || fail "$(cat "$T/o")"
x systemctl start nginx

echo "=== without tuimgmt, with an old one"
x mv /usr/local/bin/tuimgmt /root/tuimgmt.away
fleet status 2>&1 | grep -q "tuimgmt isn't installed" || fail "missing"
x sh -c 'printf "#!/bin/sh\necho \"tuimgmt: unknown command \\\\\"status\\\\\"\" >&2; exit 1\n" > /usr/local/bin/tuimgmt; chmod 755 /usr/local/bin/tuimgmt'
fleet status 2>&1 | grep -q "too old" || fail "outdated: $(fleet status 2>&1)"
x mv /root/tuimgmt.away /usr/local/bin/tuimgmt

if command -v tmux >/dev/null; then
  echo "=== the TUI: allow the status (p), open and come back"
  x rm /etc/sudoers.d/tuimgmt-fleet
  S=fleet-$$
  tm() { tmux -L "$S" "$@"; }
  see() { i=0; while ! tm capture-pane -p -t t | grep -q "$1"; do i=$((i+1)); [ $i -lt 60 ] || { tm capture-pane -p -t t; tm kill-server; fail "TUI: no '$1'"; }; sleep 0.5; done; }
  tm new-session -d -s t -x 100 -y 30 "env PATH='$PATH' XDG_CONFIG_HOME='$XDG_CONFIG_HOME' bin/tuimgmt-fleet"
  see 'sudo needs a password'
  tm send-keys -t t p; see 'Write this rule'
  tm send-keys -t t y; see 'assword'
  tm send-keys -t t pw1 Enter
  see 'no problems'
  x visudo -cq || fail "sudoers broken"
  [ "$(x stat -c '%a %U' /etc/sudoers.d/tuimgmt-fleet)" = "440 root" ] || fail "mode of the rule"
  tm capture-pane -p -t t
  tm send-keys -t t Enter; see 'assword'
  tm send-keys -t t pw1 Enter; see 'Dashboard'
  tm send-keys -t t q; see 'tuimgmt fleet'
  tm send-keys -t t q; sleep 1
  tm kill-server 2>/dev/null || true
fi

echo "=== rm"
fleet rm shop && [ -z "$(fleet list)" ] || fail "rm"
echo "PASS fleet $V"
