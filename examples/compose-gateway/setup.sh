#!/usr/bin/env bash
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
# Creates the lab CA, server certificate and admin token. Never overwrites.
set -euo pipefail

out="${1:-$(dirname "$0")/generated}"
if [ -e "$out" ]; then
	echo "setup: $out already exists; remove it to generate new credentials" >&2
	exit 1
fi
umask 077
mkdir -p "$out/ca" "$out/tls"

openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=Jul Compose lab CA" \
	-addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
	-keyout "$out/ca/ca.key" -out "$out/tls/ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=localhost" \
	-keyout "$out/tls/server.key" -out "$out/ca/server.csr" 2>/dev/null
cat >"$out/ca/server.ext" <<'EXT'
basicConstraints=CA:FALSE
extendedKeyUsage=serverAuth
subjectAltName=DNS:localhost,DNS:app-one.localhost,DNS:app-two.localhost,IP:127.0.0.1
EXT
openssl x509 -req -in "$out/ca/server.csr" -CA "$out/tls/ca.crt" -CAkey "$out/ca/ca.key" \
	-CAcreateserial -days 30 -extfile "$out/ca/server.ext" -out "$out/tls/server.crt" 2>/dev/null

token="$(openssl rand -hex 32)"
printf 'JUL_ADMIN_TOKEN=%s\nJUL_TLS_GID=%s\n' "$token" "$(id -g)" >"$out/gateway.env"

# The container user reaches these through the JUL_TLS_GID supplementary group.
chmod 0750 "$out/tls"
chmod 0640 "$out/tls"/*
echo "setup: wrote $out/gateway.env and $out/tls"
