#!/bin/sh
# postremove of the distcache .deb and .rpm (built by scripts/gen-packages.sh).
#
# Reloads systemd after the unit is gone. It deletes nothing, not even on
# dpkg --purge: the data in /var/lib/distcache, /etc/distcache/password and
# the distcache user stay, and the script says so.
set -e

case "${1:-}" in
  remove | purge | 0)
    if [ -d /run/systemd/system ]; then
      systemctl daemon-reload >/dev/null 2>&1 || true
    fi
    echo "distcache: kept /var/lib/distcache (data), /etc/distcache/password and the distcache user;"
    echo "remove them yourself if they are no longer needed."
    ;;
esac
exit 0
