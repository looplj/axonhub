#!/usr/bin/env bash
# Run on an isolated test host. The two binaries are built with testdata/bench.sh.
set -euo pipefail
: "${PG_CONTAINER:?dedicated PostgreSQL container name}" "${CDC_BENCH_PG_DSN:?loopback test DSN}" "${RAW:?HEAD test binary}" "${CANDIDATE:?candidate test binary}"
[[ $CDC_BENCH_PG_DSN == postgres://*@127.0.0.1:*/axonhub_payload_test\?sslmode=disable ]] || exit 2
docker inspect -f '{{range $key, $v := .Config.Labels}}{{println $key}}{{end}}' "$PG_CONTAINER" | grep -qx test || exit 2
port=$(docker port "$PG_CONTAINER" 5432/tcp)
[[ $port == 127.0.0.1:* && $CDC_BENCH_PG_DSN == *"@$port/axonhub_payload_test?sslmode=disable" ]] || exit 2
export GOMAXPROCS=1 CDC_SCHEMA=cdc_upgrade_$(date +%s)
export AXONHUB_TEST_PAYLOAD_PG_DSN=$CDC_BENCH_PG_DSN
psql_test() { docker exec -i "$PG_CONTAINER" psql -U postgres -d axonhub_payload_test -v ON_ERROR_STOP=1 "$@"; }
psql_test -qc 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements'
for stage in old upgrade old_again enable reject stop race; do
  case $stage in old|old_again|reject) bin=$RAW;; *) bin=$CANDIDATE;; esac
  CDC_STAGE=$stage "$bin" -test.run '^TestCDCUpgrade$' -test.v > "$CDC_SCHEMA-$stage.log"
done
psql_test -v fixture="$CDC_SCHEMA" < "$(dirname "$0")/testdata/physical.sql" > physical.log
"$CANDIDATE" -test.run '^TestCDCCodecCPU$' -test.v -cdc-bodies 24 -cdc-mixed > finalcpu.log
"$CANDIDATE" -test.run '^$' -test.bench '^BenchmarkRequestBodyChunkCodec$' -test.benchmem -test.benchtime=250ms -test.count=5 > finalcodec.log
run() {
  local binary=$RAW
  if [[ $1 == candidate ]]; then binary=$CANDIDATE; fi
  # Only this disposable instance. Migration SQL from repeated fresh schemas
  # otherwise evicts entries during measurements and invalidates deltas.
  psql_test -qc 'SELECT pg_stat_statements_reset()' >/dev/null
  "$binary" -test.run '^TestCDCBizMatrix$' -test.v -cdc-bodies 24 -cdc-modes "$1" -cdc-mixed >"final-$2-$1.log"
}
for i in 1 2 3 4 5; do
  if ((i%2)); then run raw "$i"; run candidate "$i"; else run candidate "$i"; run raw "$i"; fi
done
