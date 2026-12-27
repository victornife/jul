#!/bin/sh
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

set -eu

example_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_dir=$(CDPATH= cd -- "$example_dir/../.." && pwd)

if [ "${1:-}" != "--inside" ]; then
    mode=${1:-}
    source=${2:-static}
    protocol=${3:-h1}
    [ "$#" -le 3 ] || { echo "too many arguments" >&2; exit 2; }
    case "$mode" in
        baseline|downloads|flood|post-burst|limits|range) ;;
        *) echo "usage: $0 baseline|downloads|flood|post-burst|limits|range [static|proxy|cache|post|mixed] [h1|h2|h3]" >&2; exit 2 ;;
    esac
    case "$source" in
        static|proxy|cache|post|mixed) ;;
        *) echo "download source must be static, proxy, cache, post, or mixed" >&2; exit 2 ;;
    esac
    case "$protocol" in
        h1|h2|h3) ;;
        *) echo "protocol must be h1, h2, or h3" >&2; exit 2 ;;
    esac
    if [ "$protocol" != h1 ] && { [ "$mode" = limits ] || [ "$mode" = range ]; }; then
        echo "limits and range modes currently support h1 only" >&2
        exit 2
    fi
    if [ "$mode" = limits ] && [ "$source" != static ]; then
        echo "limits mode does not take a download source" >&2
        exit 2
    fi
    if [ "$mode" = range ] && { [ "$source" = post ] || [ "$source" = mixed ]; }; then
        echo "range mode supports static, proxy, or cache" >&2
        exit 2
    fi
    if [ "$mode" = post-burst ] && [ "$source" != post ]; then
        echo "post-burst mode requires the post source" >&2
        exit 2
    fi
    parent_netns=$(readlink /proc/self/ns/net)
    exec unshare -Urn -- env JUL_FIXTURE_PARENT_NETNS="$parent_netns" sh "$0" --inside "$mode" "$source" "$protocol"
fi

mode=$2
source=$3
protocol=$4
named_lending=${JUL_DOWNLOAD_PACING_NAMED_LENDING:-0}
case "$named_lending:$mode:$source" in
    0:*|1:baseline:static|1:downloads:static|1:flood:static) ;;
    *) echo "JUL_DOWNLOAD_PACING_NAMED_LENDING=1 requires a static baseline, downloads, or flood run" >&2; exit 2 ;;
esac
if [ "$named_lending" -eq 1 ] && [ -z "${JUL_DOWNLOAD_PACING_RATE:-}" ]; then
    echo "named lending requires JUL_DOWNLOAD_PACING_RATE and JUL_DOWNLOAD_PACING_BURST" >&2
    exit 2
fi
if [ -z "${JUL_FIXTURE_PARENT_NETNS:-}" ] ||
    [ "$(readlink /proc/self/ns/net)" = "$JUL_FIXTURE_PARENT_NETNS" ]; then
    echo "fixture requires a private network namespace" >&2
    exit 1
fi
tmpdir=$(mktemp -d /tmp/jul-download-pacing.XXXXXXXX)
server_pid=
backend_pid=
client_pid=
cleanup() {
    for pid in "$client_pid" "$server_pid" "$backend_pid"; do
        if [ -n "$pid" ]; then
            kill "$pid" 2>/dev/null || true
            wait "$pid" 2>/dev/null || true
        fi
    done
    python3 - "$tmpdir" <<'PY'
import pathlib
import shutil
import sys
path = pathlib.Path(sys.argv[1])
if path.parent != pathlib.Path("/tmp") or not path.name.startswith("jul-download-pacing."):
    raise SystemExit("refusing to clean unexpected temporary directory")
shutil.rmtree(path)
PY
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
umask 077
mkdir "$tmpdir/content"
python3 -c 'import secrets; print(secrets.token_hex(32))' > "$tmpdir/admin-token"
printf 'header = "Authorization: Bearer %s"\n' "$(cat "$tmpdir/admin-token")" > "$tmpdir/admin-curl.conf"
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$example_dir" python3 -c \
    'import pathlib, sys; from workload import sample_body; pathlib.Path(sys.argv[1]).write_bytes(sample_body())' \
    "$tmpdir/content/sample.bin"

if [ -n "${JUL_BINARY:-}" ]; then
    cp "$(realpath "$JUL_BINARY")" "$tmpdir/jul"
else
    if [ "$protocol" = h3 ]; then
        (cd "$repo_dir" && CGO_ENABLED=0 go build -tags http3 -o "$tmpdir/jul" ./cmd/jul)
    else
        (cd "$repo_dir" && CGO_ENABLED=0 go build -o "$tmpdir/jul" ./cmd/jul)
    fi
fi
if [ "$protocol" != h1 ] || [ "$mode" = post-burst ]; then
    if [ -n "${JUL_MULTIPLEX_BINARY:-}" ]; then
        cp "$(realpath "$JUL_MULTIPLEX_BINARY")" "$tmpdir/multiplex"
    else
        (cd "$repo_dir" && CGO_ENABLED=0 go build -o "$tmpdir/multiplex" ./examples/download-pacing/multiplex)
    fi
fi
if [ "$protocol" != h1 ]; then
    openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=Jul pacing fixture' \
        -addext 'subjectAltName=IP:10.77.0.1' -keyout "$tmpdir/server.key" \
        -out "$tmpdir/server.crt" >/dev/null 2>&1
fi
export JUL_EFFECTIVE_VERSION_KEY_FILE=/version-key
if ! chroot "$tmpdir" /jul version-key init -file /version-key >/dev/null; then
    echo "fixture needs a statically linked Linux Jul binary and a private key directory" >&2
    exit 1
fi

cat >"$tmpdir/jul.toml" <<EOF
[global]
log_level = "warn"

[admin]
enabled = true
listen = "127.0.0.1:19090"
console = false
token = "\${file:/admin-token}"

[cache]
enabled = true
memory_max_size = "16m"
max_entry_size = "4m"
default_ttl = "5m"
range_enabled = true
max_ranges = 1

[[upstreams]]
name = "api"
servers = ["127.0.0.1:18081"]

[[upstreams]]
name = "saturation"
servers = ["127.0.0.1:18081"]
  [upstreams.resilience]
  max_active_requests = 1
  max_pending_requests = 0

[[servers]]
listen = "10.77.0.1:18080"
EOF
if [ "$protocol" != h1 ]; then
    cat >>"$tmpdir/jul.toml" <<EOF
  [servers.tls]
  enabled = true
  cert = "/server.crt"
  key = "/server.key"
EOF
    if [ "$protocol" = h3 ]; then
        printf '  [servers.http3]\n  enabled = true\n' >>"$tmpdir/jul.toml"
    fi
fi
cat >>"$tmpdir/jul.toml" <<EOF

  [[servers.locations]]
  match = { type = "exact", path = "/tiny.txt" }
  proxy_pass = "http://api"

  [[servers.locations]]
  match = { type = "exact", path = "/slow" }
  proxy_pass = "http://saturation"

  [[servers.locations]]
  match = { type = "exact", path = "/proxy.bin" }
  proxy_pass = "http://api"

  [[servers.locations]]
  match = { type = "exact", path = "/cached.bin" }
  proxy_pass = "http://api"
  cache = true

  [[servers.locations]]
  match = { type = "exact", path = "/post.bin" }
  proxy_pass = "http://api"
  cache = true
  download_pacing_post = true
EOF
if [ "$mode" = post-burst ]; then
    cat >>"$tmpdir/jul.toml" <<EOF

  [[servers.locations]]
  match = { type = "exact", path = "/post-burst" }
  proxy_pass = "http://api"
  download_pacing_post = true
EOF
fi
cat >>"$tmpdir/jul.toml" <<EOF

  [[servers.locations]]
  match = { type = "exact", path = "/quota" }
  return = 204
    [servers.locations.rate_limit]
    enabled = true
    key = "ip"
    rate = 1
    burst = 1

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/content"
EOF
if [ "$named_lending" -eq 1 ]; then
    cat >>"$tmpdir/jul.toml" <<'EOF'

  [[servers.locations]]
  match = { type = "exact", path = "/sample.bin" }
  root = "/content"
  download_pacing_subpool = "media"
EOF
fi
if [ -n "${JUL_DOWNLOAD_PACING_RATE:-}" ] || [ -n "${JUL_DOWNLOAD_PACING_BURST:-}" ]; then
    for value in "${JUL_DOWNLOAD_PACING_RATE:-}" "${JUL_DOWNLOAD_PACING_BURST:-}" "${JUL_DOWNLOAD_PACING_TOLERANCE:-524288}"; do
        case "$value" in
            ''|*[!0-9]*) echo "pacing rate, burst and tolerance must be non-negative integers" >&2; exit 1 ;;
        esac
    done
    printf '\n[download_pacing]\nenabled = true\nrate_bytes_per_second = %s\nburst_bytes = %s\n' \
        "$JUL_DOWNLOAD_PACING_RATE" "$JUL_DOWNLOAD_PACING_BURST" >>"$tmpdir/jul.toml"
    if [ "$named_lending" -eq 1 ]; then
        printf 'lend_unused_capacity = true\n\n[download_pacing.subpools.media]\nrate_bytes_per_second = %s\nburst_bytes = %s\nreserved_rate_bytes_per_second = %s\n' \
           "$JUL_DOWNLOAD_PACING_RATE" "$JUL_DOWNLOAD_PACING_BURST" "$((JUL_DOWNLOAD_PACING_RATE * 3 / 5))" >>"$tmpdir/jul.toml"
    fi
fi
chroot "$tmpdir" /jul check -config /jul.toml >/dev/null

ip link set lo up
ip link add server-veth type veth peer name client-veth
ip addr add 10.77.0.1/24 dev server-veth
ip link set server-veth up
tc qdisc add dev server-veth root tbf rate 4mbit burst 64kb latency 300ms

PYTHONDONTWRITEBYTECODE=1 python3 "$example_dir/backend.py" "$tmpdir/slow-ready" "$mode" >"$tmpdir/backend.log" 2>&1 &
backend_pid=$!
chroot "$tmpdir" /jul -config /jul.toml >"$tmpdir/jul.log" 2>&1 &
server_pid=$!
scheme=http
if [ "$protocol" != h1 ]; then
    scheme=https
    export CURL_CA_BUNDLE="$tmpdir/server.crt"
fi
for _ in $(seq 1 100); do
    if curl --noproxy '*' --max-time 1 -sf -r 0-0 -o /dev/null "$scheme://10.77.0.1:18080/sample.bin"; then
        break
    fi
    if ! kill -0 "$server_pid" 2>/dev/null || ! kill -0 "$backend_pid" 2>/dev/null; then
        echo "fixture server exited before readiness" >&2
        cat "$tmpdir/jul.log" "$tmpdir/backend.log" >&2
        exit 1
    fi
    sleep 0.05
done
curl --noproxy '*' --max-time 1 -sf -r 0-0 -o /dev/null "$scheme://10.77.0.1:18080/sample.bin"
for _ in $(seq 1 100); do
    if curl --noproxy '*' --max-time 1 -sf -o /dev/null "$scheme://10.77.0.1:18080/tiny.txt"; then
        break
    fi
    if ! kill -0 "$server_pid" 2>/dev/null || ! kill -0 "$backend_pid" 2>/dev/null; then
        echo "fixture backend exited before readiness" >&2
        cat "$tmpdir/jul.log" "$tmpdir/backend.log" >&2
        exit 1
    fi
    sleep 0.05
done
curl --noproxy '*' --max-time 1 -sf -o /dev/null "$scheme://10.77.0.1:18080/tiny.txt"

if [ "$source" = cache ]; then
    curl --noproxy '*' --max-time 30 -sf -D "$tmpdir/cache-miss-headers" -o /dev/null "$scheme://10.77.0.1:18080/cached.bin"
    curl --noproxy '*' --max-time 30 -sf -D "$tmpdir/cache-hit-headers" -o /dev/null "$scheme://10.77.0.1:18080/cached.bin"
    sh "$example_dir/check-header.sh" "$tmpdir/cache-miss-headers" X-Cache MISS &&
        sh "$example_dir/check-header.sh" "$tmpdir/cache-hit-headers" X-Cache HIT || {
            echo "fixture failed to warm the download cache" >&2
            exit 1
        }
fi

scrape_pacing() {
    curl --noproxy '*' --max-time 2 --config "$tmpdir/admin-curl.conf" \
        -fsS -o "$tmpdir/metrics" http://127.0.0.1:19090/metrics || return 1
    awk '
        $1 == "jul_download_pacing_charged_bytes_total" { charged = $2; found++ }
        $1 == "jul_download_pacing_grants" { grants = $2; found++ }
        $1 == "jul_download_pacing_waiters" { waiters = $2; found++ }
        END {
            if (found != 3) exit 1
            printf "%.0f %.0f %.0f\n", charged, grants, waiters
        }' "$tmpdir/metrics"
}
wait_for_settlement() {
    for _ in $(seq 1 40); do
        stats=$(scrape_pacing) || return 1
        set -- $stats
        if [ "$2" = 0 ] && [ "$3" = 0 ]; then
            printf '%s\n' "$1"
            return 0
        fi
        sleep 0.05
    done
    echo "fixture pacing grants did not settle" >&2
    return 1
}
pacing_counter() {
    awk -v metric="$1" 'index($1, metric) == 1 { total += $2 } END { printf "%.0f\n", total }' "$tmpdir/metrics"
}
before_charge=$(wait_for_settlement)
before_waits=$(pacing_counter jul_download_pacing_waits_total)
before_queue_rejections=$(pacing_counter jul_download_pacing_queue_rejections_total)
before_post_refusals=$(pacing_counter jul_download_pacing_post_admission_refusals_total)
before_upstream_refusals=$(pacing_counter jul_upstream_admission_rejected_total)
clock_ticks=$(getconf CLK_TCK)
start_cpu_ticks=$(awk '{print $14 + $15}' "/proc/$server_pid/stat")
max_rss_kb=0
max_threads=0
max_waiters=0
max_grants=0
sample_server() {
    sample=$(awk '
        /^VmRSS:/ { rss = $2 }
        /^Threads:/ { threads = $2 }
        END {
            if (rss == "" || threads == "") exit 1
            print rss, threads
        }' "/proc/$server_pid/status") || {
            echo "could not sample fixture server resources" >&2
            exit 1
        }
    set -- $sample
    [ "$1" -le "$max_rss_kb" ] || max_rss_kb=$1
    [ "$2" -le "$max_threads" ] || max_threads=$2
    if [ "$mode" = post-burst ]; then
        stats=$(scrape_pacing) || return 1
        set -- $stats
        [ "$2" -le "$max_grants" ] || max_grants=$2
        [ "$3" -le "$max_waiters" ] || max_waiters=$3
    fi
}
sample_server

unshare -n -- sh -c '
    set -eu
    dir=$1
    example=$2
    mode=$3
    source=$4
    protocol=$5
    set --
    if [ -n "${JUL_DOWNLOAD_PACING_RATE:-}" ]; then
        set -- --rate "$JUL_DOWNLOAD_PACING_RATE" --burst "$JUL_DOWNLOAD_PACING_BURST" \
            --tolerance "${JUL_DOWNLOAD_PACING_TOLERANCE:-524288}"
    fi
    slow_pid=
    workload_pid=
    cleanup_client() {
        for pid in "$slow_pid" "$workload_pid"; do
            if [ -n "$pid" ]; then
                kill "$pid" 2>/dev/null || true
                wait "$pid" 2>/dev/null || true
            fi
        done
    }
    trap cleanup_client EXIT
    trap "exit 1" HUP INT TERM
    : > "$dir/client-ready"
    while ! ip link show client-veth >/dev/null 2>&1; do sleep 0.02; done
    ip link set lo up
    ip addr add 10.77.0.2/24 dev client-veth
    ip link set client-veth up
    status=0
    if [ "$protocol" != h1 ] || [ "$mode" = post-burst ]; then
        if [ "$protocol" != h1 ]; then
            set -- --ca "$dir/server.crt" "$@"
        fi
        "$dir/multiplex" --mode "$mode" --source "$source" --protocol "$protocol" "$@" &
        workload_pid=$!
        wait "$workload_pid" || status=$?
        workload_pid=
    else
    case "$mode" in
        baseline)
            python3 "$example/workload.py" --mode baseline --download-source "$source" --p95-ms 150 --p99-ms 250 &
            workload_pid=$!
            wait "$workload_pid" || status=$?
            workload_pid=
            ;;
        downloads)
            python3 "$example/workload.py" --mode downloads --download-source "$source" "$@" &
            workload_pid=$!
            wait "$workload_pid" || status=$?
            workload_pid=
            ;;
        flood)
            python3 "$example/workload.py" --mode flood --download-source "$source" --min-overlap 20 --p95-ms 150 --p99-ms 250 "$@" &
            workload_pid=$!
            wait "$workload_pid" || status=$?
            workload_pid=
            ;;
        limits)
            first=$(curl --noproxy "*" --max-time 3 -sS -o /dev/null -w "%{http_code}" http://10.77.0.1:18080/quota)
            second=$(curl --noproxy "*" --max-time 3 -sS -o /dev/null -w "%{http_code}" http://10.77.0.1:18080/quota)
            curl --noproxy "*" --max-time 10 -sS -o "$dir/slow-body" -w "%{http_code}" \
                http://10.77.0.1:18080/slow > "$dir/slow-status" &
            slow_pid=$!
            for attempt in $(seq 1 100); do
                [ -f "$dir/slow-ready" ] && break
                sleep 0.05
            done
            [ -f "$dir/slow-ready" ] || exit 1
            overload=$(curl --noproxy "*" --max-time 3 -sS -o /dev/null -w "%{http_code}" http://10.77.0.1:18080/slow)
            wait "$slow_pid"
            slow_pid=
            slow_status=$(cat "$dir/slow-status")
            printf "quota=%s,%s upstream_saturation=%s admitted_slow=%s\n" \
                "$first" "$second" "$overload" "$slow_status"
            [ "$first" = 204 ] && [ "$second" = 429 ] && [ "$overload" = 503 ] &&
                [ "$slow_status" = 200 ] && printf "ok\n" | cmp -s - "$dir/slow-body" || status=1
            ;;
        range)
            case "$source" in
                static) path=/sample.bin ;;
                proxy) path=/proxy.bin ;;
                cache) path=/cached.bin ;;
            esac
            code=$(curl --noproxy "*" --max-time 10 -sS -r 1024-2047 \
                -D "$dir/range-headers" -o "$dir/range-body" -w "%{http_code}" \
                "http://10.77.0.1:18080$path")
            python3 -c "import pathlib, sys; pathlib.Path(sys.argv[1]).write_bytes(bytes((0, 1)) * 512)" "$dir/range-expected"
            printf "range_source=%s status=%s\n" "$source" "$code"
            [ "$code" = 206 ] &&
                sh "$example/check-header.sh" "$dir/range-headers" Content-Range "bytes 1024-2047/2097152" &&
                cmp -s "$dir/range-expected" "$dir/range-body" || status=1
            etag=$(tr -d "\r" < "$dir/range-headers" | sed -n "s/^[Ee][Tt][Aa][Gg]: //p")
            [ -n "$etag" ] || { echo "range response did not include an ETag" >&2; exit 1; }
            matching=$(curl --noproxy "*" --max-time 10 -sS -r 1024-2047 \
                -H "If-Range: $etag" -D "$dir/matching-headers" -o "$dir/matching-body" -w "%{http_code}" \
                "http://10.77.0.1:18080$path")
            stale=$(curl --noproxy "*" --max-time 15 -sS -r 1024-2047 \
                -H "If-Range: \"not-current\"" -D "$dir/stale-headers" -o "$dir/stale-body" -w "%{http_code}" \
                "http://10.77.0.1:18080$path")
            [ "$matching" = 206 ] &&
                sh "$example/check-header.sh" "$dir/matching-headers" Content-Range "bytes 1024-2047/2097152" &&
                cmp -s "$dir/range-expected" "$dir/matching-body" &&
                [ "$stale" = 200 ] && cmp -s "$dir/content/sample.bin" "$dir/stale-body" || status=1
            if tr -d "\r" < "$dir/stale-headers" | grep -iq "^content-range:"; then
                status=1
            fi
            if [ "$source" = cache ]; then
                for headers in "$dir/range-headers" "$dir/matching-headers" "$dir/stale-headers"; do
                    sh "$example/check-header.sh" "$headers" X-Cache HIT || status=1
                done
            fi
            printf "if_range_match=%s if_range_stale=%s\n" "$matching" "$stale"
            [ "$status" = 0 ] || echo "Range response integrity or cache-hit check failed" >&2
            ;;
    esac
    fi
    : > "$dir/client-done"
    while [ ! -f "$dir/client-release" ]; do sleep 0.02; done
    exit "$status"
' sh "$tmpdir" "$example_dir" "$mode" "$source" "$protocol" &
client_pid=$!
for _ in $(seq 1 100); do
    [ -f "$tmpdir/client-ready" ] && break
    if ! kill -0 "$client_pid" 2>/dev/null; then
        echo "client namespace exited before readiness" >&2
        exit 1
    fi
    sleep 0.05
done
[ -f "$tmpdir/client-ready" ]
ip link set client-veth netns "$client_pid"
for attempt in $(seq 1 800); do
    [ -f "$tmpdir/client-done" ] && break
    if ! kill -0 "$client_pid" 2>/dev/null; then
        echo "client namespace exited before completion" >&2
        exit 1
    fi
    if [ $((attempt % 5)) = 0 ]; then
        sample_server
    fi
    sleep 0.05
done
[ -f "$tmpdir/client-done" ] || { echo "client workload timed out" >&2; exit 1; }
sample_server
after_charge=$(wait_for_settlement)
charged=$((after_charge - before_charge))
end_cpu_ticks=$(awk '{print $14 + $15}' "/proc/$server_pid/stat")
cpu_ticks=$((end_cpu_ticks - start_cpu_ticks))
printf 'fixture_resources: peak_sampled_rss_kib=%s peak_sampled_threads=%s cpu_ticks=%s ticks_per_second=%s\n' \
    "$max_rss_kb" "$max_threads" "$cpu_ticks" "$clock_ticks" >&2
tc -s qdisc show dev server-veth >&2
: > "$tmpdir/client-release"
status=0
wait "$client_pid" || status=$?
client_pid=
case "$mode" in
    baseline|downloads|flood)
        expected=0
        if [ -n "${JUL_DOWNLOAD_PACING_RATE:-}" ]; then
            if [ "$mode" != baseline ]; then expected=$((2 * 2 * 1024 * 1024)); fi
            if [ "$mode" != downloads ]; then expected=$((expected + 50 * 3)); fi
            if [ "$protocol" != h1 ]; then expected=$((expected + 3)); fi
        fi
        printf 'fixture_accounting: charged_bytes=%s expected_bytes=%s\n' "$charged" "$expected" >&2
        if [ "$charged" -ne "$expected" ]; then
            echo "fixture server accounting did not match delivered body bytes" >&2
            status=1
        fi
        ;;
    post-burst)
        expected=0
        if [ -n "${JUL_DOWNLOAD_PACING_RATE:-}" ]; then
            expected=$((200 * 1024 + 4 * 3))
        fi
        printf 'fixture_accounting: charged_bytes=%s expected_bytes=%s\n' "$charged" "$expected" >&2
        if [ "$charged" -ne "$expected" ]; then
            echo "POST burst accounting did not match delivered body bytes" >&2
            status=1
        fi
        waits=$(($(pacing_counter jul_download_pacing_waits_total) - before_waits))
        queue_rejections=$(($(pacing_counter jul_download_pacing_queue_rejections_total) - before_queue_rejections))
        post_refusals=$(($(pacing_counter jul_download_pacing_post_admission_refusals_total) - before_post_refusals))
        upstream_refusals=$(($(pacing_counter jul_upstream_admission_rejected_total) - before_upstream_refusals))
        printf 'fixture_post_burst: waits=%s peak_sampled_waiters=%s peak_sampled_grants=%s queue_rejections=%s post_refusals=%s upstream_refusals=%s\n' \
            "$waits" "$max_waiters" "$max_grants" "$queue_rejections" "$post_refusals" "$upstream_refusals" >&2
        if [ "$queue_rejections" -ne 0 ] || [ "$post_refusals" -ne 0 ] || [ "$upstream_refusals" -ne 0 ]; then
            echo "POST burst encountered an admission or queue refusal" >&2
            status=1
        fi
        if [ -n "${JUL_DOWNLOAD_PACING_RATE:-}" ] && [ "$waits" -eq 0 ]; then
            echo "POST burst did not exercise a pacing wait" >&2
            status=1
        fi
        curl --noproxy '*' --max-time 2 -fsS -o "$tmpdir/burst-stats" \
            http://127.0.0.1:18081/post-burst-stats
        if ! python3 - "$tmpdir/burst-stats" <<'PY'
import json
import sys
with open(sys.argv[1], encoding="utf-8") as f:
    stats = json.load(f)
print(f"fixture_origin: {json.dumps(stats, sort_keys=True)}", file=sys.stderr)
if stats["arrivals"] != 200 or stats["peak_active"] != 200 or stats["active"] != 0:
    raise SystemExit("POST burst did not reach and release 200 simultaneous origin calls")
PY
        then
            status=1
        fi
        ;;
esac
if [ "$max_rss_kb" -gt 131072 ] || [ "$max_threads" -gt 128 ] || [ "$cpu_ticks" -gt $((clock_ticks * 15)) ]; then
    echo "fixture exceeded the predeclared server resource limits" >&2
    status=1
fi
exit "$status"
