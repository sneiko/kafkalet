#!/usr/bin/env bash
# Generates throwaway TLS material for the `tls` compose profile into e2e/certs/out/.
#
#   ca.pem / ca.key              test CA
#   broker.pem / broker.key      broker cert, SAN localhost, kafka-tls, 127.0.0.1
#   broker.p12                   broker keystore (PKCS12, password changeit)
#   truststore.p12 / .jks        CA truststore (password changeit) for broker and for
#                                the app's JKS/PKCS12 truststore feature
#   client.pem / client.key      client cert signed by the CA (mTLS)
#   rogue-ca.pem                 unrelated CA (server verification must FAIL with it)
#   rogue-client.pem/.key        client cert signed by rogue CA (mTLS must REJECT it)
#
# Requires openssl and keytool. Never use these files anywhere but the local test broker.
set -euo pipefail

cd "$(dirname "$0")"
OUT=out
PASS=changeit
DAYS=825
rm -rf "$OUT"
mkdir -p "$OUT"
cd "$OUT"

command -v openssl >/dev/null || { echo "openssl not found" >&2; exit 1; }
command -v keytool >/dev/null || { echo "keytool not found (install a JDK)" >&2; exit 1; }

mkca() { # name cn
  openssl req -x509 -newkey rsa:2048 -nodes -keyout "$1.key" -out "$1.pem" \
    -days 3650 -subj "/CN=$2/O=kafkalet-e2e" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" 2>/dev/null
}

mkleaf() { # name cn ca san extKeyUsage
  openssl req -newkey rsa:2048 -nodes -keyout "$1.key" -out "$1.csr" -subj "/CN=$2/O=kafkalet-e2e" 2>/dev/null
  {
    echo "basicConstraints=CA:FALSE"
    echo "keyUsage=critical,digitalSignature,keyEncipherment"
    echo "extendedKeyUsage=$5"
    [ -n "$4" ] && echo "subjectAltName=$4"
  } > "$1.ext"
  openssl x509 -req -in "$1.csr" -CA "$3.pem" -CAkey "$3.key" -CAcreateserial \
    -out "$1.pem" -days "$DAYS" -sha256 -extfile "$1.ext" 2>/dev/null
  rm -f "$1.csr" "$1.ext"
}

mkca ca kafkalet-e2e-ca
mkca rogue-ca kafkalet-e2e-rogue-ca

mkleaf broker kafka-tls ca "DNS:localhost,DNS:kafka-tls,IP:127.0.0.1" "serverAuth,clientAuth"
mkleaf client kafkalet-client ca "" "clientAuth"
mkleaf rogue-client rogue-client rogue-ca "" "clientAuth"

openssl pkcs12 -export -in broker.pem -inkey broker.key -certfile ca.pem \
  -name broker -passout "pass:$PASS" -out broker.p12

for type in PKCS12 JKS; do
  ext=$([ "$type" = PKCS12 ] && echo p12 || echo jks)
  keytool -importcert -noprompt -alias e2e-ca -file ca.pem \
    -keystore "truststore.$ext" -storetype "$type" -storepass "$PASS" >/dev/null 2>&1
done

chmod 644 ./*
rm -f ./*.srl
echo "generated in $(pwd):"
ls -1
