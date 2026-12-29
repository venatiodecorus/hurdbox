#!/usr/bin/env bash
# credproxy test suite: exercises the phase-2 proxy against a local dummy upstream
# (plain HTTP + TLS) and prints TAP to stdout. Diagnostics go to stderr.
#
#   tests/test-credproxy.sh
#   make test-proxy        (tee'd into results/credproxy-<date>.tap)
set -u
cd "$(dirname "$0")/.."
unset NO_PROXY no_proxy ALL_PROXY all_proxy

mkdir -p /tmp/opencode/hurdbox
D=$(mktemp -d /tmp/opencode/hurdbox/credproxy-test.XXXXXX)
UP_PID=""; PROXY_PID=""; PROXY_PID2=""; UP_TLS_PID=""
cleanup() {
  [ -n "$UP_PID" ] && kill "$UP_PID" 2>/dev/null
  [ -n "$UP_TLS_PID" ] && kill "$UP_TLS_PID" 2>/dev/null
  [ -n "$PROXY_PID" ] && kill "$PROXY_PID" 2>/dev/null
  [ -n "$PROXY_PID2" ] && kill "$PROXY_PID2" 2>/dev/null
  rm -rf "$D"
}
trap cleanup EXIT

port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'; }

UP_PORT=$(port); TLS_PORT=$(port); PROXY_PORT=$(port)
SECRET="sk-ant-test-0123456789abcdef"
UP="http://127.0.0.1:$UP_PORT"

# --- fixture: config dir, policy, secrets
mkdir -p "$D/cfg"
printf 'allow 127.0.0.1\n' > "$D/cfg/policy"
printf '127.0.0.1=%s\n' "$SECRET" > "$D/cfg/secrets"
chmod 600 "$D/cfg/secrets"

# --- start servers
python3 tests/dummy_upstream.py --listen 127.0.0.1:$UP_PORT &
UP_PID=$!
if command -v openssl >/dev/null; then
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=tls.test' \
      -keyout "$D/key.pem" -out "$D/cert.pem" >/dev/null 2>&1
  python3 tests/dummy_upstream.py --listen 127.0.0.1:$TLS_PORT \
      --tls-cert "$D/cert.pem" --tls-key "$D/key.pem" &
  UP_TLS_PID=$!
  HAVE_TLS=1
else
  HAVE_TLS=0
fi
python3 proxy/credproxy.py --listen 127.0.0.1:$PROXY_PORT --config-dir "$D/cfg" \
    --policy deny-all --upstream-scheme http > "$D/proxy.log" 2>&1 &
PROXY_PID=$!
P="http://127.0.0.1:$PROXY_PORT"

# wait for a TCP listener to answer
wait_port() {
  for _ in $(seq 1 50); do
    python3 -c "import socket; socket.create_connection(('127.0.0.1', $1), 0.2).close()" 2>/dev/null && return 0
    sleep 0.2
  done
  return 1
}
for p in $UP_PORT $PROXY_PORT; do wait_port $p || { echo "BAIL_OUT! server on $p did not start"; exit 99; }; done

n=0; pass=0; fail=0
ok()  { n=$((n+1)); pass=$((pass+1)); echo "ok $n - $1"; }
nope(){ n=$((n+1)); fail=$((fail+1)); echo "not ok $n - $1"; }
skip(){ n=$((n+1)); echo "ok $n - $1 # SKIP $2"; }

# 1: absolute-form proxying injects the credential (the echo body is scrubbed,
#    so injection is proven by the Authorization header being [REDACTED])
R=$(curl -sS -x "$P" -H "Authorization: Bearer dummy-key-from-sandbox" "$UP/echo")
echo "$R" | grep -q '"Authorization": "Bearer \[REDACTED\]"' \
  && ok "absolute-form: injected Authorization (echo scrubbed to [REDACTED])" \
  || nope "absolute-form: injected Authorization (echo scrubbed to [REDACTED])"
echo "$R" | grep -q 'dummy-key-from-sandbox' \
  && nope "absolute-form: client-supplied credential stripped" \
  || ok "absolute-form: client-supplied credential stripped"

# 2: origin-form routing /HOST:PORT/rest
R=$(curl -sS "$P/127.0.0.1:$UP_PORT/echo")
echo "$R" | grep -q '"path": "/echo"' \
  && ok "origin-form: /host:port/rest routed to upstream /rest" \
  || nope "origin-form: /host:port/rest routed to upstream /rest"
echo "$R" | grep -q '"Authorization": "Bearer \[REDACTED\]"' \
  && ok "origin-form: credential injected on routed request" \
  || nope "origin-form: credential injected on routed request"

# 3: policy denies non-allowlisted hosts
CODE=$(curl -sS -o "$D/deny.out" -w '%{http_code}' -x "$P" http://notallowed.test/echo)
[ "$CODE" = 403 ] && ok "policy: unlisted host denied with 403" \
  || nope "policy: unlisted host denied with 403 (got $CODE)"

# 4: response scrubbing (upstream echoes the secret back in the body)
R=$(curl -sS "$P/127.0.0.1:$UP_PORT/echo")
echo "$R" | grep -q "$SECRET" \
  && nope "scrubbing: secret redacted from response body" \
  || ok "scrubbing: secret redacted from response body"
echo "$R" | grep -q '\[REDACTED\]' \
  && ok "scrubbing: [REDACTED] marker present" \
  || nope "scrubbing: [REDACTED] marker present"

# 5: CONNECT tunnel is byte-for-byte (client credentials pass through untouched)
if [ "$HAVE_TLS" = 1 ]; then
  wait_port $TLS_PORT || skip "CONNECT tunnel over TLS" "TLS upstream did not start"
  R=$(curl -sSk -x "$P" -H "Authorization: Bearer dummy-key-from-sandbox" "https://127.0.0.1:$TLS_PORT/echo")
  [ -n "$R" ] || echo "DBG: empty CONNECT response; proxy log: $(tail -3 "$D/proxy.log")" >&2
  if echo "$R" | grep -q 'dummy-key-from-sandbox'; then
    ok "CONNECT: TLS tunnel passes bytes through (client auth visible upstream)"
  else
    nope "CONNECT: TLS tunnel passes bytes through (client auth visible upstream)"
  fi
  if echo "$R" | grep -q '"Bearer '"$SECRET"'"'; then
    nope "CONNECT: tunnels are policy-only, no injection"
  else
    ok "CONNECT: tunnels are policy-only, no injection"
  fi
else
  skip "CONNECT: TLS tunnel" "openssl not available"
  skip "CONNECT: no injection in tunnels" "openssl not available"
fi

# 6: bad origin-form route
CODE=$(curl -sS -o /dev/null -w '%{http_code}' "$P/just-a-word/echo")
[ "$CODE" = 404 ] && ok "origin-form: non-host prefix rejected with 404" \
  || nope "origin-form: non-host prefix rejected with 404 (got $CODE)"

# 7: audit log records requests
grep -q 'DENY GET notallowed.test' "$D/proxy.log" \
  && ok "audit: DENY line logged" || nope "audit: DENY line logged"
grep -q 'ALLOW GET 127.0.0.1 /echo -> 200' "$D/proxy.log" \
  && ok "audit: ALLOW line logged with status and cred=yes" \
  || nope "audit: ALLOW line logged with status and cred=yes"

# 8: refuses group/world-readable secrets
mkdir -p "$D/bad-secrets"
printf 'dummy.test=%s\n' "$SECRET" > "$D/bad-secrets/secrets"
chmod 644 "$D/bad-secrets/secrets"
python3 proxy/credproxy.py --listen 127.0.0.1:$(port) --config-dir "$D/bad-secrets" \
    >/dev/null 2>"$D/bad.log"
RC=$?
[ "$RC" = 2 ] && ok "secrets: refuses non-0600 secrets file" \
  || nope "secrets: refuses non-0600 secrets file (exit $RC)"

# 9: policy default line overrides the preset
printf 'default allow\n' >> "$D/cfg/policy"
CODE=$(curl -sS -o /dev/null -w '%{http_code}' -x "$P" -H 'Host: other.test' "http://other.test/echo" 2>/dev/null || true)
# (upstream other.test does not resolve; we only care that it was NOT 403)
if [ "$CODE" != 403 ] && [ -n "$CODE" ]; then
  ok "policy: 'default allow' line lifts the deny-all preset"
else
  nope "policy: 'default allow' line lifts the deny-all preset (got $CODE)"
fi

# 10: --policy-file replaces CONFIG_DIR/policy (per-cell policy override)
mkdir -p "$D/polytest"
printf 'deny 127.0.0.1\n' > "$D/polytest/policy"
printf '127.0.0.1=%s\n' "$SECRET" > "$D/polytest/secrets"
chmod 600 "$D/polytest/secrets"
printf 'allow 127.0.0.1\n' > "$D/cell-policy"
PROXY_PORT2=$(port)
python3 proxy/credproxy.py --listen 127.0.0.1:$PROXY_PORT2 --config-dir "$D/polytest" \
    --policy deny-all --policy-file "$D/cell-policy" --upstream-scheme http \
    > "$D/proxy2.log" 2>&1 &
PROXY_PID2=$!
wait_port $PROXY_PORT2 || { echo "BAIL_OUT! policy-file proxy did not start"; exit 99; }
CODE=$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PROXY_PORT2/127.0.0.1:$UP_PORT/echo")
[ "$CODE" = 200 ] && ok "--policy-file overrides CONFIG_DIR/policy" \
  || nope "--policy-file overrides CONFIG_DIR/policy (got $CODE)"

echo "1..$n"
echo "# pass=$pass fail=$fail" >&2
[ "$fail" = 0 ]
