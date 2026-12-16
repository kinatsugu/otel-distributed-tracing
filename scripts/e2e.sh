#!/usr/bin/env bash
# docker compose で全体を起動した状態で、次の3つを確かめる。
#   1. Go と Python のスパンが、1本のトレースとして Jaeger に届いている
#   2. 両サービスのログに、同じ trace_id が出ている
#   3. 両サービスのメトリクスが Prometheus に届いている
set -euo pipefail

GATEWAY=${GATEWAY:-http://localhost:8080}
JAEGER=${JAEGER:-http://localhost:16686}
PROMETHEUS=${PROMETHEUS:-http://localhost:9090}

# 期待どおりの結果になるまで、最大 timeout 秒くり返す。
retry() {
  local timeout=$1; shift
  for _ in $(seq "$timeout"); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  echo "timed out: $*" >&2
  return 1
}

retry 60 curl -fsS "$GATEWAY/healthz"

trace_id=$(curl -fsS "$GATEWAY/orders/o-1" | jq -r .trace_id)
echo "trace_id: $trace_id"

# 1. Jaeger にトレースが届き、両方のサービスのスパンが入っていること
has_both_services() {
  curl -fsS "$JAEGER/api/traces/$trace_id" | jq -e '
    .data[0] as $t
    | ([$t.processes[].serviceName] | unique) == ["gateway", "inventory"]
      and ($t.spans | length) >= 5'
}
retry 60 has_both_services
curl -fsS "$JAEGER/api/traces/$trace_id" | jq -r '
  .data[0] as $t
  | $t.spans | sort_by(.startTime)[]
  | "  \($t.processes[.processID].serviceName)\t\(.operationName)\t\(.duration)µs"'

# 2. 両サービスのログに同じ trace_id が出ていること
for svc in gateway inventory; do
  retry 10 sh -c "docker compose logs --no-log-prefix $svc | grep -Eq '\"trace_id\": ?\"$trace_id\"'"
  echo "log ok: $svc"
done

# 3. Prometheus に両サービスのメトリクスが届いていること
for metric in orders_lookups_total stock_queries_total; do
  retry 60 sh -c "curl -fsS '$PROMETHEUS/api/v1/query?query=$metric' | jq -e '.data.result | length > 0'"
  echo "metric ok: $metric"
done

echo "all checks passed"
