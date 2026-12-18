#!/bin/sh
# Exercise both profiles without starting Docker or requesting certificates.
set -eu
cd "$(dirname "$0")/.."
export PUNK_DOMAIN='' COMPOSE_PROFILES=''
test "$(docker compose config --services)" = punk
docker compose --profile central config --quiet

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
printf '%s\n' '#!/bin/sh' 'test "$1" = run && test "$PUNK_DOMAIN" = punk.example.com' > "$work/caddy"
chmod +x "$work/caddy"
export PATH="$work:$PATH"
if sh deploy/caddy-entrypoint.sh > "$work/output" 2>&1; then
    echo "Caddy must fail without a domain" >&2
    exit 1
fi
grep -q 'set PUNK_DOMAIN' "$work/output"
cat > "$work/wget" <<'PROBE'
#!/bin/sh
test "$*" = '-T 5 -S -O /dev/null http://punk:9090/v1/session' || exit 2
printf '  HTTP/1.1 %s test\n' "$TEST_STATUS" >&2
test "$TEST_STATUS" = 200
PROBE
chmod +x "$work/wget"
export PUNK_DOMAIN=punk.example.com
for status in 200 403 503; do
    if TEST_STATUS="$status" sh deploy/caddy-entrypoint.sh > "$work/output" 2>&1; then
        echo "Caddy started after a $status response to the session probe" >&2
        exit 1
    fi
    grep -q 'active API key' "$work/output"
done
TEST_STATUS=401 sh deploy/caddy-entrypoint.sh
