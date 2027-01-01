#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "$0")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
head=72ca5919639867d53c47823c20c263175f8458b1
usage() {
  printf '%s\n' 'bench.sh archive EMPTY_DIRECTORY' \
    'bench.sh build raw|prototype|candidate SOURCE_CHECKOUT OUTPUT_BINARY' \
    'bench.sh run BINARY [additional flags]' \
    'run requires CDC_BENCH_PG_DSN with a loopback /axonhub_payload_test URL.' \
    'Use an isolated PostgreSQL cluster with --label test, shared_preload_libraries=pg_stat_statements, and CREATE EXTENSION pg_stat_statements.' \
    'Use a superuser in the test cluster. The matrix checkpoints between cases and reads cluster WAL and its backend CPU counters.' >&2
  exit 2
}

case ${1:-} in
  archive)
    [[ $# == 2 ]] || usage
    mkdir -p -- "$2"
    [[ -z $(ls -A -- "$2") ]] || { echo 'Archive target is not empty' >&2; exit 1; }
    git -C "$repo" archive "$head" | tar -x -C "$2"
    ;;
  build)
    [[ $# == 4 ]] || usage
    variant=$2
    source_dir=$(cd -- "$3" && pwd)
    binary=$(realpath -m -- "$4")
    scratch=$(mktemp -d "${TMPDIR:-/tmp}/axonhub-cdc-overlay.XXXXXX")
    trap 'rm -rf -- "$scratch"' EXIT
    biz="$source_dir/internal/server/biz"
    overlay="$scratch/overlay.json"
    add_overlay() {
      printf '%s"%s":"%s"' "$mapping_comma" "$1" "$2" >> "$overlay"
      mapping_comma=,
    }
    printf '{"Replace":{' > "$overlay"
    mapping_comma=
    add_overlay "$biz/zz_cdc_bench_test.go" "$here/biz_cdc_bench_test.go"
    add_overlay "$biz/zz_cdc_upgrade_test.go" "$here/upgrade_test.go"
    if [[ $variant == prototype ]]; then
      awk '
        /creates := make\(\[\]\*ent.RequestBodyChunkCreate, len\(keys\)\)/ {
          print "\t\t\thits, err := cdcPrototypeLookup(hostCtx, client, projectID, keys)"
          print "\t\t\tif err != nil { return struct{}{}, err }"
          saves++
        }
        /SetData\(byHash\[hash\]\)/ {
          print "\t\t\t\t_, hit := hits[hash]"
          sub(/SetData\(byHash\[hash\]\)/, "SetData(cdcPrototypeEncode(byHash[hash], hit))")
          builds++
        }
        /err := client.RequestBodyChunk.CreateBulk\(creates/ { sub(/err :=/, "err ="); upserts++ }
        /if ref.Position != i \|\| chunk == nil/ {
          print "\t\t\tif ref.Position != i || chunk == nil { return nil, errors.New(\"request body chunk is missing or corrupt\") }"
          print "\t\t\tdecoded, err := cdcPrototypeDecode(chunk.Data)"
          print "\t\t\tif err != nil || len(decoded) == 0 || len(decoded) > requestBodyChunkMax || requestBodyHash(decoded) != chunk.Hash {"
          loads++
          next
        }
        /body = append\(body, chunk.Data\.\.\.\)/ { sub(/chunk.Data/, "decoded"); appends++ }
        { print }
        END { if (saves != 1 || builds != 1 || upserts != 1 || loads != 1 || appends != 1) exit 1 }
      ' "$biz/request_body_chunks.go" > "$scratch/request_body_chunks.go"
      add_overlay "$biz/request_body_chunks.go" "$scratch/request_body_chunks.go"
      add_overlay "$biz/zz_cdc_prototype.go" "$here/prototype_codec.go"
    elif [[ $variant == raw || $variant == candidate ]]; then
      cat > "$scratch/mode_test.go" <<'GO'
// 职责: 为业务基准测试选择准备好的正文是否编码。
// 关联文件:
//   internal/server/biz/request_body_chunks.go
package biz

func cdcBenchSelectMode(_ string) {}
GO
      if [[ $variant == raw ]]; then
        cat >> "$scratch/mode_test.go" <<'GO'
var cdcBenchSupportedModes = []string{"raw"}
func cdcBenchEnable(_ *ChunkedRequestBody, _ string) {}
func cdcBenchEncodeCounters() (int64, int64) { return 0, 0 }
GO
      else
        codec="$biz/request_body_chunk_codec.go"
        add_overlay "$biz/zz_cdc_cpu_test.go" "$here/cpu_test.go"
        awk '
          /data = requestBodyChunkEncoder\(\).EncodeAll\(raw, nil\)/ {
            print "\tcdcCandidateEncodeCalls++"
            print "\tcdcCandidateEncodeBytes += int64(len(raw))"
            matches++
          }
          { print }
          END {
            if (matches != 1) exit 1
            print "\nvar cdcCandidateEncodeCalls, cdcCandidateEncodeBytes int64"
          }
        ' "$codec" > "$scratch/request_body_chunk_codec.go"
        add_overlay "$codec" "$scratch/request_body_chunk_codec.go"
        cat >> "$scratch/mode_test.go" <<'GO'
var cdcBenchSupportedModes = []string{"raw", "candidate"}
func cdcBenchEnable(prepared *ChunkedRequestBody, mode string) { prepared.compress = mode == "candidate" }
func cdcBenchEncodeCounters() (int64, int64) { return cdcCandidateEncodeCalls, cdcCandidateEncodeBytes }
GO
      fi
      add_overlay "$biz/zz_cdc_bench_mode_test.go" "$scratch/mode_test.go"
    else
      usage
    fi
    printf '}}\n' >> "$overlay"
    mkdir -p -- "$(dirname -- "$binary")"
    (cd -- "$source_dir"; GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=0 go test -c -p 1 -overlay "$overlay" -o "$binary" ./internal/server/biz)
    printf '%s\n' "$binary"
    ;;
  run)
    [[ $# -ge 2 && -n ${CDC_BENCH_PG_DSN:-} ]] || usage
    binary=$2
    shift 2
    exec "$binary" -test.run '^TestCDCBizMatrix$' -test.v "$@"
    ;;
  *) usage ;;
esac
