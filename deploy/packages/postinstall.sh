#!/bin/sh
# postinstall of the distcache .deb and .rpm (built by scripts/gen-packages.sh).
#
# Creates the distcache system user and group, hands /var/lib/distcache to
# them (0750), lets the group read /etc/distcache/distcache.conf, and
# generates /etc/distcache/password (root, 0600) unless it already exists.
# The systemd unit passes that file to the server with LoadCredential, so the
# server never runs without a password. The service is not enabled or
# started: the script prints how to do that.
#
# It runs on every install and upgrade and is safe to repeat. dpkg passes
# "configure <old-version>" (the old version is empty on a first install);
# rpm passes 1 on install and 2 or more on upgrade.
set -e

case "${1:-}" in
  abort-*) exit 0 ;;
esac

upgrade=no
case "${1:-}" in
  configure) if [ -n "${2:-}" ]; then upgrade=yes; fi ;;
  [0-9]*) if [ "$1" -ge 2 ]; then upgrade=yes; fi ;;
esac

if ! getent group distcache >/dev/null 2>&1; then
  groupadd --system distcache
fi
if ! getent passwd distcache >/dev/null 2>&1; then
  nologin=/usr/sbin/nologin
  if [ ! -x "$nologin" ]; then nologin=/sbin/nologin; fi
  useradd --system --gid distcache --home-dir /var/lib/distcache --no-create-home \
    --shell "$nologin" --comment "DistCache server" distcache
fi

# Package managers create these owned by root; set the owners on every run,
# since an rpm upgrade resets them. Only the directory itself, never the
# data files in it.
mkdir -p /var/lib/distcache
chown distcache:distcache /var/lib/distcache
chmod 0750 /var/lib/distcache
if [ -f /etc/distcache/distcache.conf ]; then
  chown root:distcache /etc/distcache/distcache.conf
  chmod 0640 /etc/distcache/distcache.conf
fi

password=kept
if [ ! -e /etc/distcache/password ]; then
  # 32 random bytes as 64 hex digits, from /dev/urandom with POSIX tools only.
  pw="$(dd if=/dev/urandom bs=32 count=1 2>/dev/null | od -An -tx1 -v | tr -d ' \n')"
  if [ "${#pw}" -ne 64 ]; then
    echo "distcache: could not generate /etc/distcache/password" >&2
    exit 1
  fi
  old_umask="$(umask)"
  umask 077
  tmp="/etc/distcache/.password.$$"
  rm -f "$tmp"
  printf '%s\n' "$pw" >"$tmp"
  umask "$old_umask"
  pw=
  chown root:root "$tmp"
  chmod 0600 "$tmp"
  mv -f "$tmp" /etc/distcache/password
  password=generated
fi

if [ -d /run/systemd/system ]; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi

if [ "$upgrade" = yes ]; then
  if [ -d /run/systemd/system ] && systemctl is-active --quiet distcache.service 2>/dev/null; then
    echo "distcache: upgraded. The running server keeps the old version until you restart it:"
    echo "  sudo systemctl restart distcache"
  fi
  exit 0
fi

cat <<EOF
DistCache is installed. The service is not started or enabled.

  Config:   /etc/distcache/distcache.conf (listens on 127.0.0.1:7390)
  Data:     /var/lib/distcache
  Password: /etc/distcache/password (root only, $password)

Start it now and at every boot:
  sudo systemctl enable --now distcache
Connect:
  REDISCLI_AUTH="\$(sudo cat /etc/distcache/password)" distcache-cli PING
EOF
