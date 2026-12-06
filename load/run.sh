#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
target=${1:-500}
case "$target" in 500|1000) ;; *) echo 'Usage: bash load/run.sh 500|1000' >&2; exit 2 ;; esac
out="results/$(date -u +%Y%m%dT%H%M%SZ)-$target${RUN_SUFFIX:-}"
mkdir -p "$out"
echo "Results directory: $out"
kubectl --context telemetry -n telemetry get hpa -w > "$out/hpa.log" &
watcher=$!
trap 'kill "$watcher" 2>/dev/null || true' EXIT
run_status=0
locust -f load/locustfile.py --headless -H "${TARGET_URL:-http://127.0.0.1:8080}" \
  -u "$((target/5))" -r "$((target/5))" --run-time 5m --reset-stats \
  --csv "$out/locust" --csv-full-history 2>&1 | tee "$out/locust.log" || run_status=$?
capture_status=0
kubectl --context telemetry -n telemetry get events --sort-by=.metadata.creationTimestamp > "$out/events.log" || capture_status=$?
kubectl --context telemetry -n telemetry logs -l app=telemetry --prefix --tail=500 > "$out/service.log" || capture_status=$?
if (( run_status != 0 )); then
  exit "$run_status"
fi
exit "$capture_status"
