#!/bin/sh
set -eu
: "${PUNK_DOMAIN:?set PUNK_DOMAIN to the public hostname for the central profile}"
# A server in bootstrap mode answers 200 even without credentials. Start
# public ingress only once the unauthenticated session probe returns 401.
if ! wget -T 5 -S -O /dev/null http://punk:9090/v1/session 2>&1 |
    grep -Eq '^[[:space:]]*HTTP/1\.[01] 401([[:space:]]|$)'; then
    echo "Central startup requires a reachable punk server with an active API key." >&2
    echo "Check docker compose logs punk. To create the first key, run" >&2
    echo "  docker compose exec punk punk apikey create --name ops --subject ops" >&2
    echo "Then retry docker compose --profile central up -d" >&2
    exit 1
fi
exec caddy run --config /etc/caddy/Caddyfile --adapter caddyfile
