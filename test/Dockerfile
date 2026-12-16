# A Debian with systemd, to try the bootstrap like on a real server.
#   docker build --build-arg DEBIAN=13 -t tuimgmt-debian13 test/
ARG DEBIAN=13
FROM debian:${DEBIAN}
ENV container=docker
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      systemd systemd-sysv dbus openssh-server iproute2 ca-certificates curl procps \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /usr/sbin/policy-rc.d \
 && systemctl mask getty@tty1.service systemd-logind.service
# The image normally forbids starting services in package scripts; a real server does not.
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
