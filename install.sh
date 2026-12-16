#!/bin/sh
# Installs tuimgmt into /usr/local/bin from the GitHub releases and checks
# its SHA-256 sum.
#   curl -fsSL https://github.com/ortic/TuiMgmt/releases/latest/download/install.sh | sudo sh
#   … | sudo sh -s -- v1.0.0        a given version
# TUIMGMT_REPO=owner/repo or TUIMGMT_BASE=<url of the files> change where it downloads from.
set -eu
REPO=${TUIMGMT_REPO:-ortic/TuiMgmt}
VERSION=${1:-latest}
DEST=/usr/local/bin/tuimgmt

[ "$(id -u)" = 0 ] || { echo "run as root (sudo sh)" >&2; exit 1; }
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac
if [ -n "${TUIMGMT_BASE:-}" ]; then
  BASE=$TUIMGMT_BASE                  # tests: a folder (file:///…) or a mirror
elif [ "$VERSION" = latest ]; then
  BASE="https://github.com/$REPO/releases/latest/download"
else
  BASE="https://github.com/$REPO/releases/download/$VERSION"
fi
command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl ca-certificates; }

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
FILE=tuimgmt-linux-$ARCH
echo "downloading $FILE from $BASE"
curl -fsSL -o "$TMP/$FILE" "$BASE/$FILE"
curl -fsSL -o "$TMP/SHA256SUMS" "$BASE/SHA256SUMS"
(cd "$TMP" && grep " $FILE\$" SHA256SUMS | sha256sum -c -) || { echo "checksum mismatch" >&2; exit 1; }
install -m 755 "$TMP/$FILE" "$DEST"
echo "installed: $("$DEST" --version)"
echo "start it with: sudo tuimgmt   (from your computer: ssh -t <host> sudo tuimgmt)"
