#!/usr/bin/env bash
# Disposable #807 reproduction: file-owned jul.toml edited to fixed.toml
# without a reload, then published. Usage: AUTH=file_owned|managed repro.sh <jul-binary> <out-dir>
set -euo pipefail
JUL=$1 OUT=$2 AUTH=${AUTH:-file_owned} REPO=${REPO:-$(git rev-parse --show-toplevel)/examples/ask-jul-baseline}
LAB=$(mktemp -d) TOKEN=repro-$RANDOM$RANDOM
P1= P2= PJ=
# Installed before the first child starts, so a failure at any step stops every
# child started so far and removes the lab directory.
cleanup() {
  local rc=$?
  set +e
  [ "$rc" -ne 0 ] && [ -s "$LAB/jul.out" ] && cat "$LAB/jul.out" >&2
  for p in $PJ $P2 $P1; do kill "$p" 2>/dev/null; done
  for p in $PJ $P2 $P1; do wait "$p" 2>/dev/null; done
  rm -rf "$LAB"
  return "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$OUT"
overlay() {
  cat <<EOF
[admin]
enabled = true
listen = "127.0.0.1:18090"
token = "\${env:REPRO_TOKEN}"
EOF
}
build() { { printf "[global]\nconfig_authority = \"%s\"\n\n" "$AUTH"; overlay; sed -n "/^\[\[servers\]\]/,\$p" "$1"; }; }
build "$REPO/jul.toml" > "$LAB/jul.toml"
build "$REPO/fixed.toml" > "$LAB/fixed.toml"
(cd "$REPO/portal" && exec python3 -m http.server 18082 --bind 127.0.0.1) >/dev/null 2>&1 & P1=$!
(cd "$REPO/api" && exec python3 -m http.server 18083 --bind 127.0.0.1) >/dev/null 2>&1 & P2=$!
"$JUL" version-key init -file "$LAB/vk" >/dev/null
REPRO_TOKEN=$TOKEN "$JUL" -config "$LAB/jul.toml" -effective-version-key-file "$LAB/vk" >"$LAB/jul.out" 2>&1 & PJ=$!
for _ in $(seq 50); do curl -fsS http://127.0.0.1:18090/healthz >/dev/null 2>&1 && break; sleep 0.1; done
A=(-sS -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json")
adopt() {
  curl "${A[@]}" -X POST http://127.0.0.1:18090/api/config/authority/refresh > /dev/null
  local prev base
  prev=$(curl "${A[@]}" -X POST -d '{}' http://127.0.0.1:18090/api/v1/config/adopt-external/preview)
  base=$(curl "${A[@]}" http://127.0.0.1:18090/api/v1/config/export | python3 -c 'import json,sys;print(json.load(sys.stdin)["base_version"])')
  python3 -c 'import json,sys;p=json.loads(sys.argv[1]);print(json.dumps({"observed_digest":p["observed_digest"],"base_version":p.get("base_version") or sys.argv[2],"mode":"hot","confirm":True}))' "$prev" "$base" |
    curl "${A[@]}" -H "Idempotency-Key: repro-807-$1" -X POST -d @- http://127.0.0.1:18090/api/v1/config/adopt-external
}
if [ "$AUTH" = managed ]; then adopt baseline > "$OUT/0-managed-baseline-adopt.json"; sleep 0.5; fi
body='{"method":"GET","path":"/api/","host":"127.0.0.1"}'
capture() {
  local tag=$1
  curl -sS http://127.0.0.1:18081/api/ > "$OUT/$tag-live-traffic.txt"
  curl "${A[@]}" -X POST -d "$body" http://127.0.0.1:18090/api/routes/test | python3 -m json.tool > "$OUT/$tag-legacy-route-test.json"
  curl "${A[@]}" -X POST -d "$body" http://127.0.0.1:18090/api/v1/routes/test | python3 -m json.tool > "$OUT/$tag-v1-route-test.json"
  curl "${A[@]}" http://127.0.0.1:18090/api/v1/config/export | python3 -c 'import json,sys;d=json.load(sys.stdin);d["routes"]=[{k:r.get(k) for k in ("match","match_type","target")} for r in d.get("routes",[])];d.pop("upstreams",None);d.pop("listeners",None);print(json.dumps(d,indent=2))' > "$OUT/$tag-v1-export.json"
  [ -n "${HOOK:-}" ] && TOKEN=$TOKEN OUT=$OUT "$HOOK" "$tag"
  curl "${A[@]}" http://127.0.0.1:18090/api/v1/status | python3 -c 'import json,sys;d=json.load(sys.stdin);print(json.dumps({k:d.get(k) for k in ("serving_version","persisted_version","config_authority","config_state")},indent=2))' > "$OUT/$tag-v1-status.json"
}
capture 1-initial
cp "$LAB/fixed.toml" "$LAB/jul.toml.tmp" && mv "$LAB/jul.toml.tmp" "$LAB/jul.toml"
capture 2-edited-unreloaded
if [ "$AUTH" = managed ]; then
  adopt edit > "$OUT/publish.json"
else
  curl "${A[@]}" -X POST http://127.0.0.1:18090/reload > "$OUT/publish.json"
fi
for _ in $(seq 50); do curl -sS http://127.0.0.1:18081/api/ | grep -q API && break; sleep 0.1; done
capture 3-after-reload
echo "captured to $OUT"
