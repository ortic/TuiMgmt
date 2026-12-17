#!/bin/sh
# Prints the name of the test image for an OS version and builds it from
# test/Dockerfile when it is missing:
#   12, 13        → tuimgmt-debian12, tuimgmt-debian13 (debian:12, debian:13)
#   24.04, 26.04  → tuimgmt-ubuntu24.04, tuimgmt-ubuntu26.04 (ubuntu:24.04, …)
set -eu
V=$1
case $V in
  *.*) IMG=tuimgmt-ubuntu$V; BASE=ubuntu:$V ;;
  *)   IMG=tuimgmt-debian$V; BASE=debian:$V ;;
esac
if ! docker image inspect "$IMG" >/dev/null 2>&1; then
  docker build -q --build-arg BASE="$BASE" -t "$IMG" "$(dirname "$0")" >&2
fi
echo "$IMG"
