#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
OUT=${OUT_DIR:-$ROOT/.perf}
DURATION=${DURATION:-10s}
CONCURRENCY=${CONCURRENCY:-16}
BASELINE="$OUT/fast-https-baseline"
CANDIDATE="$OUT/fast-https-pgo"
PROFILE="$OUT/request-cpu.pprof"
MEM_PROFILE="$OUT/request-mem.pprof"
BASELINE_REPORT="$OUT/baseline.json"
CANDIDATE_REPORT="$OUT/pgo.json"
COMPARISON_REPORT="$OUT/comparison.json"

mkdir -p "$OUT"
cd "$ROOT"

printf '%s\n' '==> 构建普通二进制'
go build -o "$BASELINE" .

printf '%s\n' '==> 生成解析器基准与 CPU profile'
go test ./runtime/request -run '^$' -bench . -benchmem -benchtime=2s \
  -cpuprofile "$PROFILE" -memprofile "$MEM_PROFILE" | tee "$OUT/request-bench.txt"

printf '%s\n' '==> 使用同一份 profile 构建 PGO 二进制'
go build "-pgo=$PROFILE" -o "$CANDIDATE" .

printf '%s\n' '==> 测量普通二进制'
go run ./tests/perf -binary "$BASELINE" -scenario all -duration "$DURATION" \
  -warmup 1s -concurrency "$CONCURRENCY" -out "$BASELINE_REPORT"

printf '%s\n' '==> 测量 PGO 二进制'
go run ./tests/perf -binary "$CANDIDATE" -scenario all -duration "$DURATION" \
  -warmup 1s -concurrency "$CONCURRENCY" -out "$CANDIDATE_REPORT"

printf '%s\n' '==> 按 QPS 收益 >=3% 且二进制增幅 <=5% 判断是否建议采用'
go run ./tests/perf -compare -baseline-report "$BASELINE_REPORT" \
  -candidate-report "$CANDIDATE_REPORT" -out "$COMPARISON_REPORT"

printf '完成。profile 保留在 %s；是否提交 default.pgo 由实测结果决定。\n' "$PROFILE"
