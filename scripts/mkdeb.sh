#!/bin/sh
# Builds dist/tuimgmt_<version>_<arch>.deb from a binary:
#   scripts/mkdeb.sh <binary> <amd64|arm64> <version>
# The package puts tuimgmt into /usr/bin; it doesn't depend on anything,
# since tuimgmt installs nginx & co. itself on its first start.
set -eu
BIN=$1 ARCH=$2 VERSION=$3
v=${VERSION#v}
case "$v" in
  [0-9]*) ;;
  *) v="0.0.0~git$(echo "$v" | tr -c 'A-Za-z0-9.+~\n' '+')" ;;   # not a release tag
esac
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
chmod 755 "$TMP"
install -D -m 755 "$BIN" "$TMP/usr/bin/tuimgmt"
install -D -m 644 README.md "$TMP/usr/share/doc/tuimgmt/README.md"
mkdir -p "$TMP/DEBIAN"
cat > "$TMP/DEBIAN/control" <<CTL
Package: tuimgmt
Version: $v
Architecture: $ARCH
Maintainer: TuiMgmt <https://github.com/ortic/TuiMgmt>
Section: admin
Priority: optional
Homepage: https://github.com/ortic/TuiMgmt
Description: terminal UI to manage a Debian web server
 Sets up nginx, Supervisor, MariaDB, certbot, ufw and fail2ban (PHP
 optional) and manages sites, apps, certificates, users and logs.
 Start it over SSH: ssh -t host sudo tuimgmt
CTL
mkdir -p dist
dpkg-deb --root-owner-group -Zxz --build "$TMP" "dist/tuimgmt_${v}_${ARCH}.deb" >/dev/null
echo "dist/tuimgmt_${v}_${ARCH}.deb"
