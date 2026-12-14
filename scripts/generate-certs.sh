#!/usr/bin/env bash

set -euo pipefail

if (( $# != 1 )); then
    printf 'Usage: %s <domain>\n' "$0" >&2
    exit 2
fi

domain=$1
export LC_ALL=C
label='[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?'
if (( ${#domain} > 253 )) || [[ ! $domain =~ ^$label(\.$label)*$ || $domain =~ ^[0-9.]+$ ]]; then
    printf 'Expected a DNS hostname without a scheme, port or path.\n' >&2
    exit 2
fi

# OpenSSL limits the common name to 64 characters. The SAN always carries the full name.
subject="/CN=$domain"
if (( ${#domain} > 64 )); then
    subject="/O=Soukarr"
fi

cd "$(dirname "$0")/.."

umask 077
mkdir -p certs

for file in ca.key ca.crt ca.srl server.key server.csr server.ext server.crt; do
    if [[ -e "certs/$file" || -L "certs/$file" ]]; then
        printf 'Refusing to overwrite existing TLS material in certs/.\n' >&2
        exit 1
    fi
done

# Keep Git Bash from converting OpenSSL subjects into Windows paths.
export MSYS_NO_PATHCONV=1

# Define extensions once, independent of the system's OpenSSL defaults.
cat > certs/server.ext <<EOF
[req]
distinguished_name=dn

[dn]

[ca_cert]
basicConstraints=critical,CA:TRUE
keyUsage=critical,keyCertSign,cRLSign
subjectKeyIdentifier=hash

[server_cert]
basicConstraints=critical,CA:FALSE
subjectAltName=DNS:$domain
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
EOF

# Generate private CA
openssl genrsa -out certs/ca.key 4096

openssl req -x509 -new \
    -key certs/ca.key \
    -sha256 \
    -days 3650 \
    -out certs/ca.crt \
    -subj "/CN=Internal Extension Store CA" \
    -config certs/server.ext \
    -extensions ca_cert

# Generate server key
openssl genrsa -out certs/server.key 2048

# Generate certificate signing request
openssl req -new \
    -config certs/server.ext \
    -key certs/server.key \
    -out certs/server.csr \
    -subj "$subject"

# Sign server certificate
openssl x509 -req \
    -in certs/server.csr \
    -CA certs/ca.crt \
    -CAkey certs/ca.key \
    -CAcreateserial \
    -out certs/server.crt \
    -days 365 \
    -sha256 \
    -extfile certs/server.ext \
    -extensions server_cert

printf 'Certificates generated for %s.\n' "$domain"
