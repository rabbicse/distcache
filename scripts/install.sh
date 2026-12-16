#!/bin/sh
# Installs DistCache on Linux or macOS from a GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.sh | sh
#   curl -fsSL .../install.sh | sh -s -- --version 2.1.0 --cli-only
#   sh install.sh [--version X.Y.Z] [--prefix DIR] [--cli-only] [--systemd]
#
# It picks the archive for this machine (linux or darwin, amd64 or arm64),
# downloads it with the release's SHA256SUMS, refuses it unless the
# checksum matches, and copies the binaries to <prefix>/bin (default
# /usr/local/bin). Without --version it takes the latest release.
#
#   --version V   install release V (a leading "v" is fine); also positional
#   --prefix DIR  install into DIR/bin (default /usr/local)
#   --cli-only    install only distcache-cli, from the CLI-only archive
#   --systemd     Linux: also set the server up as a systemd service, as the
#                 header of deploy/systemd/distcache.service describes: a
#                 distcache system user, /var/lib/distcache (0750),
#                 /etc/distcache/distcache.conf (loopback, data in
#                 /var/lib/distcache; kept if present), a generated
#                 /etc/distcache/password (root, 0600; kept if present), the
#                 unit in /etc/systemd/system, and `systemctl enable --now`.
#
# sudo is used only for what the current user cannot write. DISTCACHE_BASE_URL
# replaces the download location: the directory holding SHA256SUMS and the
# archives, for example http://127.0.0.1:8000 or file:///tmp/dist (curl only)
# to test against a local copy of a release.
set -eu

REPO_URL="https://github.com/rabbicse/distcache"

version=""
prefix="/usr/local"
cli_only=no
with_systemd=no

die() {
  echo "install.sh: $*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: install.sh [--version X.Y.Z] [--prefix DIR] [--cli-only] [--systemd]

Installs DistCache from a GitHub release (default: the latest) after checking
it against the release's SHA256SUMS.

  --version V   install release V; also accepted as the only argument
  --prefix DIR  install the binaries into DIR/bin (default /usr/local)
  --cli-only    install only distcache-cli
  --systemd     Linux: also install and start the distcache systemd service
                (system user, /etc/distcache, generated password)

DISTCACHE_BASE_URL replaces the download location (the directory holding
SHA256SUMS and the archives).
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --version) [ $# -ge 2 ] || die "--version needs a value"; version="$2"; shift 2 ;;
    --version=*) version="${1#--version=}"; shift ;;
    --prefix) [ $# -ge 2 ] || die "--prefix needs a directory"; prefix="$2"; shift 2 ;;
    --prefix=*) prefix="${1#--prefix=}"; shift ;;
    --cli-only) cli_only=yes; shift ;;
    --systemd) with_systemd=yes; shift ;;
    -h | --help) usage; exit 0 ;;
    -*) die "unknown option $1 (see --help)" ;;
    *) [ -z "$version" ] || die "more than one version given"; version="$1"; shift ;;
  esac
done
version="${version#v}"
if [ -n "$version" ] && ! printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+([-.+][0-9A-Za-z.-]+)?$'; then
  die "version $version is not x.y.z"
fi
[ -n "$prefix" ] || die "--prefix is empty"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  MINGW* | MSYS* | CYGWIN* | Windows_NT) die "on Windows use scripts/install.ps1 (PowerShell) instead" ;;
  *) die "unsupported operating system $(uname -s); releases exist for Linux, macOS and Windows" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) die "unsupported architecture $(uname -m); releases exist for amd64 and arm64" ;;
esac

if [ "$with_systemd" = yes ]; then
  [ "$os" = linux ] || die "--systemd works only on Linux"
  [ "$cli_only" = no ] || die "--systemd installs the server; it cannot be combined with --cli-only"
  command -v systemctl >/dev/null 2>&1 || die "--systemd needs systemctl, which is not on PATH"
fi

name=distcache
if [ "$cli_only" = yes ]; then name=distcache-cli; fi

# fetch URL FILE downloads URL to FILE with curl or wget.
if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q -O "$2" "$1"; }
else
  die "need curl or wget to download the release"
fi

# sha256 FILE prints FILE's SHA-256.
if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | awk '{ print $1 }'; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | awk '{ print $1 }'; }
else
  die "need sha256sum or shasum to verify the download"
fi

if [ -n "${DISTCACHE_BASE_URL:-}" ]; then
  base="${DISTCACHE_BASE_URL%/}"
elif [ -n "$version" ]; then
  base="$REPO_URL/releases/download/v$version"
else
  # GitHub redirects this to the assets of the latest release.
  base="$REPO_URL/releases/latest/download"
fi

tmp="$(mktemp -d 2>/dev/null || mktemp -d -t distcache)"
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS" || die "cannot download $base/SHA256SUMS"

# Without a version, the archive names in SHA256SUMS tell which one it is.
if [ -z "$version" ]; then
  version="$(awk -v n="$name" -v s="-$os-$arch.tar.gz" '
    { f = $2; sub(/^\*/, "", f)
      if (index(f, n "-") == 1 && substr(f, length(f) - length(s) + 1) == s) {
        v = substr(f, length(n) + 2, length(f) - length(n) - 1 - length(s))
        if (v ~ /^[0-9]/) { print v; exit }
      } }' "$tmp/SHA256SUMS")"
  [ -n "$version" ] || die "no $name archive for $os/$arch in $base/SHA256SUMS"
fi

file="$name-$version-$os-$arch.tar.gz"
want="$(awk -v f="$file" '{ n = $2; sub(/^\*/, "", n); if (n == f) { print $1; exit } }' "$tmp/SHA256SUMS")"
[ -n "$want" ] || die "$file is not listed in $base/SHA256SUMS"
echo "Downloading $file" >&2
fetch "$base/$file" "$tmp/$file" || die "cannot download $base/$file"
got="$(sha256 "$tmp/$file")"
[ "$got" = "$want" ] || die "checksum mismatch for $file: expected $want, got $got; nothing was installed"
tar -C "$tmp" -xzf "$tmp/$file" || die "cannot unpack $file"
src="$tmp/$name-$version-$os-$arch"

if [ "$cli_only" = yes ]; then
  bins="distcache-cli"
else
  bins="distcache-server distcache-cli distcache-bench"
fi
for b in $bins; do
  [ -f "$src/$b" ] || die "$file has no $b"
done

# as_root runs a command as root: directly when already root, else via sudo.
as_root() {
  if [ "$(id -u)" -eq 0 ]; then
    "$@"
  elif command -v sudo >/dev/null 2>&1; then
    sudo "$@"
  else
    die "this step needs root and sudo is not installed: $*"
  fi
}

bindir="${prefix%/}/bin"
# Use sudo for the binaries only when the current user cannot write bindir.
if mkdir -p "$bindir" 2>/dev/null && [ -w "$bindir" ]; then
  as_bin() { "$@"; }
else
  if [ "$(id -u)" -ne 0 ] && ! command -v sudo >/dev/null 2>&1; then
    die "$bindir is not writable and sudo is not installed; use --prefix \"\$HOME/.local\" or run as root"
  fi
  echo "Writing to $bindir needs root; using sudo" >&2
  as_bin() { as_root "$@"; }
  as_bin mkdir -p "$bindir"
fi
for b in $bins; do
  as_bin cp "$src/$b" "$bindir/.$b.new"
  as_bin chmod 0755 "$bindir/.$b.new"
  as_bin mv -f "$bindir/.$b.new" "$bindir/$b"
  echo "Installed $bindir/$b" >&2
done

if [ "$with_systemd" = yes ]; then
  case "$bindir" in
    /home/* | /root/* | /run/user/*)
      die "the unit sets ProtectHome=true, so it cannot run $bindir/distcache-server; use a --prefix outside home directories" ;;
  esac
  echo "Setting up the systemd service" >&2
  if ! getent passwd distcache >/dev/null 2>&1; then
    nologin=/usr/sbin/nologin
    [ -x "$nologin" ] || nologin=/sbin/nologin
    as_root useradd --system --user-group --home-dir /var/lib/distcache --no-create-home --shell "$nologin" distcache
  fi
  as_root install -d -o distcache -g distcache -m 0750 /var/lib/distcache
  as_root install -d -m 0755 /etc/distcache
  if as_root test -e /etc/distcache/distcache.conf; then
    echo "Kept the existing /etc/distcache/distcache.conf" >&2
  else
    sed -e 's|^bind .*|bind 127.0.0.1|' -e 's|^dir .*|dir /var/lib/distcache|' "$src/distcache.conf" >"$tmp/distcache.conf"
    as_root install -m 0640 -o root -g distcache "$tmp/distcache.conf" /etc/distcache/distcache.conf
  fi
  if as_root test -e /etc/distcache/password; then
    echo "Kept the existing /etc/distcache/password" >&2
  else
    # 32 random bytes as 64 hex digits; the file is created 0600 from the start.
    pw="$(dd if=/dev/urandom bs=32 count=1 2>/dev/null | od -An -tx1 -v | tr -d ' \n')"
    [ "${#pw}" -eq 64 ] || die "could not generate a password"
    (umask 077 && printf '%s\n' "$pw" >"$tmp/password")
    pw=
    as_root install -m 0600 -o root -g root "$tmp/password" /etc/distcache/password
    rm -f "$tmp/password"
    echo "Generated /etc/distcache/password" >&2
  fi
  sed "s|/usr/local/bin/distcache-server|$bindir/distcache-server|" "$src/distcache.service" >"$tmp/distcache.service"
  as_root install -m 0644 "$tmp/distcache.service" /etc/systemd/system/distcache.service
  as_root systemctl daemon-reload
  as_root systemctl enable --now distcache
  cat >&2 <<EOF

DistCache is running as the systemd service "distcache" on 127.0.0.1:7390.
  Config: /etc/distcache/distcache.conf   Data: /var/lib/distcache
  Logs:   journalctl -u distcache
  Connect: REDISCLI_AUTH="\$(sudo cat /etc/distcache/password)" $bindir/distcache-cli PING
EOF
  exit 0
fi

case ":$PATH:" in
  *":$bindir:"*) ;;
  *) echo "Note: $bindir is not on your PATH" >&2 ;;
esac
if [ "$cli_only" = yes ]; then
  echo "Done. Try: distcache-cli -h <host> -p 7390 PING" >&2
else
  echo "Done. Start a server with: distcache-server --dir <data directory>" >&2
fi
