#!/usr/bin/env bash
# End-to-end performance smoke test for the admin surfaces.
#
# It builds the server, starts it with a fresh temporary data directory,
# configures the first-run admin password, seeds providers/routes through the
# admin API, then measures:
#   - POST /admin/login          (password verification + session issue)
#   - GET  /admin                (overview)
#   - GET  /admin/providers
#   - GET  /admin/routes
#   - GET  /admin/diagnostics
#
# Requirements: bash, curl, sed, awk, sort, go.
# Usage:
#   scripts/perf-admin.sh
#   PORT=18081 ITERATIONS=50 LOGIN_ITERATIONS=20 SEED_PROVIDERS=25 scripts/perf-admin.sh

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PORT="${PORT:-18080}"
ITERATIONS="${ITERATIONS:-25}"
LOGIN_ITERATIONS="${LOGIN_ITERATIONS:-10}"
SEED_PROVIDERS="${SEED_PROVIDERS:-12}"
ADMIN_PASSWORD="perf-admin-password-123"
BASE_URL="http://127.0.0.1:${PORT}"

for bin in curl awk sort sed; do
	if ! command -v "$bin" >/dev/null 2>&1; then
		echo "error: required command not found: $bin" >&2
		exit 1
	fi
done

if curl -sS --max-time 1 "$BASE_URL/admin/login" >/dev/null 2>&1; then
	echo "error: port ${PORT} is already serving HTTP; set PORT=<free port>" >&2
	exit 1
fi

TMP_DIR="$(mktemp -d)"
SERVER_PID=""
cleanup() {
	if [[ -n "$SERVER_PID" ]] && kill -0 "$SERVER_PID" 2>/dev/null; then
		kill "$SERVER_PID" 2>/dev/null || true
		wait "$SERVER_PID" 2>/dev/null || true
	fi
	rm -rf "$TMP_DIR"
}
trap cleanup EXIT

echo "Building kokekokkor..."
(cd "$ROOT_DIR" && go build -trimpath -o "$TMP_DIR/kokekokkor" ./cmd/kokekokkor)

DATA_DIR="$TMP_DIR/data"
mkdir -p "$DATA_DIR"
COOKIE_JAR="$TMP_DIR/cookies.txt"
touch "$COOKIE_JAR"

echo "Starting server on ${BASE_URL} (data: ${DATA_DIR})..."
env -u KOKEKOKKOR_ADMIN_PASSWORD -u KOKEKOKKOR_API_KEY \
	KOKEKOKKOR_ADDR="127.0.0.1:${PORT}" \
	KOKEKOKKOR_DATA_DIR="$DATA_DIR" \
	"$TMP_DIR/kokekokkor" >"$TMP_DIR/server.log" 2>&1 &
SERVER_PID=$!

ready=0
for _ in $(seq 1 100); do
	if curl -fsS -o /dev/null "$BASE_URL/admin/login" 2>/dev/null; then
		ready=1
		break
	fi
	if ! kill -0 "$SERVER_PID" 2>/dev/null; then
		echo "error: server exited during startup" >&2
		cat "$TMP_DIR/server.log" >&2
		exit 1
	fi
	sleep 0.1
done
if [[ "$ready" -ne 1 ]]; then
	echo "error: server did not become ready in time" >&2
	cat "$TMP_DIR/server.log" >&2
	exit 1
fi

echo "Configuring first-run admin password..."
setup_code="$(curl -sS -o /dev/null -w '%{http_code}' \
	-c "$COOKIE_JAR" -b "$COOKIE_JAR" \
	-X POST -H 'Content-Type: application/x-www-form-urlencoded' \
	--data-urlencode "password=${ADMIN_PASSWORD}" \
	--data-urlencode "confirm_password=${ADMIN_PASSWORD}" \
	"$BASE_URL/admin/setup")"
if [[ "$setup_code" != "303" && "$setup_code" != "200" ]]; then
	echo "error: admin setup returned HTTP ${setup_code}" >&2
	cat "$TMP_DIR/server.log" >&2
	exit 1
fi

providers_html="$(curl -fsS -b "$COOKIE_JAR" "$BASE_URL/admin/providers")"
csrf="$(printf '%s' "$providers_html" | grep -o 'name="csrf_token" value="[^"]*"' | head -n 1 | sed 's/.*value="\([^"]*\)"/\1/')"
if [[ -z "$csrf" ]]; then
	echo "error: failed to extract CSRF token from /admin/providers" >&2
	exit 1
fi

echo "Seeding ${SEED_PROVIDERS} providers and routes..."
for i in $(seq 1 "$SEED_PROVIDERS"); do
	code="$(curl -sS -o /dev/null -w '%{http_code}' \
		-b "$COOKIE_JAR" -H "X-CSRF-Token: ${csrf}" \
		-X POST -H 'Content-Type: application/x-www-form-urlencoded' \
		--data-urlencode "csrf_token=${csrf}" \
		--data-urlencode "provider_id=perf-provider-${i}" \
		--data-urlencode "protocol=openai" \
		--data-urlencode "base_url=https://api${i}.example.com/v1" \
		--data-urlencode "enabled=true" \
		"$BASE_URL/admin/providers")"
	if [[ "$code" -ge 400 ]]; then
		echo "error: creating provider ${i} returned HTTP ${code}" >&2
		cat "$TMP_DIR/server.log" >&2
		exit 1
	fi

	code="$(curl -sS -o /dev/null -w '%{http_code}' \
		-b "$COOKIE_JAR" -H "X-CSRF-Token: ${csrf}" \
		-X POST -H 'Content-Type: application/x-www-form-urlencoded' \
		--data-urlencode "csrf_token=${csrf}" \
		--data-urlencode "model=perf-model-${i}" \
		--data-urlencode "targets=perf-provider-${i}:perf-upstream-${i}" \
		"$BASE_URL/admin/routes")"
	if [[ "$code" -ge 400 ]]; then
		echo "error: creating route ${i} returned HTTP ${code}" >&2
		cat "$TMP_DIR/server.log" >&2
		exit 1
	fi
done

# measure_request <label> <iterations> <curl args...>
measure_request() {
	local label="$1"
	local count="$2"
	shift 2
	local out="$TMP_DIR/${label//[^a-zA-Z0-9]/_}.times"
	local sorted="${out}.sorted"
	: >"$out"

	local i code
	for ((i = 0; i < count; i++)); do
		code="$(curl -sS -o /dev/null -w '%{http_code} %{time_total}' "$@" 2>>"$TMP_DIR/curl.err")"
		printf '%s\n' "$code" >>"$out"
	done

	local bad
	bad="$(awk '$1 < 200 || $1 >= 400 { count++ } END { print count + 0 }' "$out")"
	if [[ "$bad" -ne 0 ]]; then
		echo "error: ${label} had ${bad} non-2xx/3xx responses" >&2
		cat "$out" >&2
		cat "$TMP_DIR/curl.err" >&2 || true
		exit 1
	fi

	sort -n -k2 "$out" >"$sorted"
	local stats
	stats="$(awk '
		{ value[NR] = $2; sum += $2 }
		END {
			n = NR
			if (n == 0) { printf "0 0 0 0 0\n"; exit }
			idx = int((n - 1) * 0.95) + 1
			printf "%d %.2f %.2f %.2f %.2f\n", n, (sum / n) * 1000, value[idx] * 1000, value[1] * 1000, value[n] * 1000
		}
	' "$sorted")"
	read -r n avg p95 min max <<<"$stats"
	printf '%-28s n=%-4s avg=%8s ms  p95=%8s ms  min=%8s ms  max=%8s ms\n' \
		"$label" "$n" "$avg" "$p95" "$min" "$max"
}

echo
echo "Benchmarking (iterations: pages=${ITERATIONS}, login=${LOGIN_ITERATIONS})..."
measure_request "POST /admin/login" "$LOGIN_ITERATIONS" \
	-X POST -H 'Content-Type: application/x-www-form-urlencoded' \
	--data-urlencode "password=${ADMIN_PASSWORD}" \
	"$BASE_URL/admin/login"
measure_request "GET /admin" "$ITERATIONS" -b "$COOKIE_JAR" "$BASE_URL/admin"
measure_request "GET /admin/providers" "$ITERATIONS" -b "$COOKIE_JAR" "$BASE_URL/admin/providers"
measure_request "GET /admin/routes" "$ITERATIONS" -b "$COOKIE_JAR" "$BASE_URL/admin/routes"
measure_request "GET /admin/diagnostics" "$ITERATIONS" -b "$COOKIE_JAR" "$BASE_URL/admin/diagnostics"
