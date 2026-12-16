#!/bin/sh
# preremove of the distcache .deb and .rpm (built by scripts/gen-packages.sh).
#
# On removal (dpkg "remove", rpm 0) it stops and disables the service; the
# server writes its data on SIGTERM before it exits. On upgrade it does
# nothing, so a running server keeps running. Data is never deleted.
set -e

case "${1:-}" in
  remove | 0)
    if [ -d /run/systemd/system ]; then
      systemctl disable --now distcache.service >/dev/null 2>&1 || true
    fi
    ;;
esac
exit 0
