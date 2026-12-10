#!/usr/bin/env bash
# gotest.sh — 内核模块唯一合法的 Go 验证入口。
#
#   tools/kernel/gotest.sh                 # go vet + go test -race ./...
#   tools/kernel/gotest.sh ./internal/...  # 只跑指定包（参数原样追加在包路径位置）
#   GOTEST_RUN='TestA|TestB' GOTEST_ARGS="-count=1 -v" tools/kernel/gotest.sh ./engine
#
# tags 与链接参数一律来自 env.sh；裸 `go test ./...` 会让 QUIC / WireGuard 等变成桩实现，
# 不是合法的验证命令。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# shellcheck source=tools/kernel/env.sh
source "$ROOT/tools/kernel/env.sh"

cd "$ROOT/kernel"
pkgs=("$@")
[ "${#pkgs[@]}" -gt 0 ] || pkgs=(./...)

gofmt_out="$(gofmt -l . 2>&1 || true)"
if [ -n "$gofmt_out" ]; then
  echo "gofmt -l 有输出（需要格式化）：" >&2
  echo "$gofmt_out" >&2
  exit 1
fi

go vet -tags "$KERNEL_TAGS" "${pkgs[@]}"
run_args=()
[ -z "${GOTEST_RUN:-}" ] || run_args=(-run "$GOTEST_RUN")

# 全量包已去除 `//go:build !race` tag（sing-box v1.14.8 已修复上游 urltest data race）。
# 仅当运行环境为 arm64 且上游 github.com/sagernet/gvisor 仍含 race_arm64.s CAS 操作数 bug
# (`MOVD new+16(FP), R1`) 时，启动 WireGuard/gVisor netstack 的 3 个包在 -race 下会导致 200+ TCP 协程忙旋，
# 其余包（含 engine 全部并发/跨进程/订阅竞态与桌面端包）仍在 -race 下运行；amd64/CI 与后续带修复版 gVisor 环境均全量跑 -race。
gvisor_dir="$(go list -m -f '{{.Dir}}' github.com/sagernet/gvisor 2>/dev/null || true)"
arm64_gvisor_race_bug=0
if [ "$(go env GOARCH)" = "arm64" ] && [ -n "$gvisor_dir" ] \
  && grep -q 'MOVD new+16(FP), R1' "$gvisor_dir/pkg/sync/race_arm64.s" 2>/dev/null; then
  arm64_gvisor_race_bug=1
fi

if [ "$arm64_gvisor_race_bug" = 0 ]; then
  # shellcheck disable=SC2086  # GOTEST_ARGS 有意按空白拆分（带空格的 -run 模式请用 GOTEST_RUN）
  go test -race -tags "$KERNEL_TAGS" -ldflags "$KERNEL_LDFLAGS_LINK" ${GOTEST_ARGS:-} ${run_args[@]+"${run_args[@]}"} "${pkgs[@]}"

  # 第二遍（无 -race）：跑含 `//go:build !race` 的真实启动用例，避免遗漏真启动回归验证。
  norace_pkgs=()
  while read -r importpath dir; do
    [ -n "$importpath" ] || continue
    if grep -lqE '^//go:build .*!race' "$dir"/*_test.go 2>/dev/null; then
      norace_pkgs+=("$importpath")
    fi
  done < <(go list -tags "$KERNEL_TAGS" -f '{{.ImportPath}} {{.Dir}}' "${pkgs[@]}")
  if [ "${#norace_pkgs[@]}" -gt 0 ]; then
    echo "== 第二遍（无 -race）：${norace_pkgs[*]}"
    # shellcheck disable=SC2086
    go test -tags "$KERNEL_TAGS" -ldflags "$KERNEL_LDFLAGS_LINK" ${GOTEST_ARGS:-} ${run_args[@]+"${run_args[@]}"} "${norace_pkgs[@]}"
  fi
else
  race_pkgs=()
  gvisor_pkgs=()
  while read -r importpath; do
    [ -n "$importpath" ] || continue
    case "$importpath" in
      */kernel/core|*/kernel/internal/build|*/kernel/internal/build/gate)
        gvisor_pkgs+=("$importpath")
        ;;
      *)
        race_pkgs+=("$importpath")
        ;;
    esac
  done < <(go list -tags "$KERNEL_TAGS" -f '{{.ImportPath}}' "${pkgs[@]}")

  if [ "${#race_pkgs[@]}" -gt 0 ]; then
    # shellcheck disable=SC2086
    go test -race -tags "$KERNEL_TAGS" -ldflags "$KERNEL_LDFLAGS_LINK" ${GOTEST_ARGS:-} ${run_args[@]+"${run_args[@]}"} "${race_pkgs[@]}"
  fi
  if [ "${#gvisor_pkgs[@]}" -gt 0 ]; then
    echo "== arm64 gVisor race_arm64.s CAS bug 规避（无 -race，CI amd64 仍全量 -race）：${gvisor_pkgs[*]}"
    # shellcheck disable=SC2086
    go test -tags "$KERNEL_TAGS" -ldflags "$KERNEL_LDFLAGS_LINK" ${GOTEST_ARGS:-} ${run_args[@]+"${run_args[@]}"} "${gvisor_pkgs[@]}"
  fi
fi
