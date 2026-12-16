#!/usr/bin/env bash
# Generates a throwaway CA and certificates for trying DistCache's TLS, like
# Redis's utils/gen-test-certs.sh. Not for production: use your own PKI there.
#
#   scripts/gen-tls-certs.sh            # writes tests/tls/ under the current directory
#   scripts/gen-tls-certs.sh /etc/distcache/tls
#   HOSTS="cache1.internal 10.0.0.5" scripts/gen-tls-certs.sh
#
# Files written:
#   ca.crt, ca.key          the CA (tls-ca-cert-file; clients' --cacert)
#   server.crt, server.key  the server certificate (tls-cert-file, tls-key-file),
#                           valid for localhost, 127.0.0.1, ::1 and $HOSTS, and
#                           usable as a client certificate for replication and
#                           the cluster bus
#   client.crt, client.key  a client-only certificate (clients' --cert/--key,
#                           or tls-client-cert-file/tls-client-key-file)
set -euo pipefail

DIR="${1:-tests/tls}"
DAYS="${DAYS:-365}"
mkdir -p "$DIR"
cd "$DIR"
umask 077

san="DNS:localhost,IP:127.0.0.1,IP:::1"
for h in ${HOSTS:-}; do
	if [[ "$h" =~ ^[0-9.]+$ || "$h" == *:* ]]; then
		san="$san,IP:$h"
	else
		san="$san,DNS:$h"
	fi
done

openssl genrsa -out ca.key 4096 2>/dev/null
openssl req -x509 -new -nodes -sha256 -key ca.key -days 3650 \
	-subj "/O=DistCache Test/CN=DistCache Test CA" -out ca.crt

# issue NAME CN EXTENSIONS: a key and a certificate signed by the CA.
issue() {
	local name="$1" cn="$2" ext="$3"
	openssl genrsa -out "$name.key" 2048 2>/dev/null
	openssl req -new -sha256 -key "$name.key" -subj "/O=DistCache Test/CN=$cn" -out "$name.csr"
	printf '%s\n' "$ext" >"$name.ext"
	openssl x509 -req -sha256 -in "$name.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
		-days "$DAYS" -extfile "$name.ext" -out "$name.crt" 2>/dev/null
	rm -f "$name.csr" "$name.ext"
}

issue server "DistCache server" "keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth,clientAuth
subjectAltName=$san"
issue client "DistCache client" "keyUsage=digitalSignature,keyEncipherment
extendedKeyUsage=clientAuth"
rm -f ca.srl

echo "Wrote ca.crt, server.crt/key and client.crt/key to $(pwd)"
