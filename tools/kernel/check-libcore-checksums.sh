#!/usr/bin/env bash
# check-libcore-checksums.sh — 保证 libcore 校验和文件覆盖了实际在用的每个 tag。
#
# 1) 扫描 ci.yml、release.yml、bin/fetch-libcore.sh，凡是字面出现的 libcore-v<数字开头> tag
#    （不论写在变量、默认值、命令还是注释里）都必须在 tools/kernel/libcore-checksums.txt 里
#    至少有一条；
# 2) 对单一 LIBCORE_TAG 指向的 tag，要求 5 端全部资产都在校验和文件里：
#      libcore.aar / Libcore.xcframework.zip / libcore.dylib / libcore.dll / libcore.so
# 同时检查校验和文件本身的格式（64 位十六进制 + 两个空格 + <tag>/<asset>）与重复条目。
#
# 用法：tools/kernel/check-libcore-checksums.sh [仓库根目录]
# 只用 grep/sed/awk 的 POSIX 子集，macOS（bash 3.2）与 Ubuntu 通用。
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "$0")/../.." && pwd)}"
SUMS="${LIBCORE_CHECKSUMS:-$ROOT/tools/kernel/libcore-checksums.txt}"
FETCH="$ROOT/bin/fetch-libcore.sh"

bad=0
fail() { echo "check-libcore-checksums: $*" >&2; bad=1; }

[ -f "$SUMS" ]  || { echo "check-libcore-checksums: 缺少 ${SUMS}" >&2; exit 1; }
[ -f "$FETCH" ] || { echo "check-libcore-checksums: 缺少 ${FETCH}" >&2; exit 1; }

# 格式
if grep -vE '^[0-9a-f]{64}  [A-Za-z0-9._-]+/[A-Za-z0-9._-]+$|^#|^$' "$SUMS" >/dev/null; then
  fail "校验和文件有格式不对的行："
  grep -nvE '^[0-9a-f]{64}  [A-Za-z0-9._-]+/[A-Za-z0-9._-]+$|^#|^$' "$SUMS" >&2 || true
fi
dups="$(grep -vE '^#|^$' "$SUMS" | awk '{print $2}' | sort | uniq -d)"
[ -z "$dups" ] || fail "校验和文件有重复条目：$(echo "$dups" | tr '\n' ' ')"

# 从 workflow 的 env 行取值：`  LIBCORE_TAG: libcore-v1.14.8-r1`
tags_from() { # <var> <file...>
  local var="$1"; shift
  grep -hE "^[[:space:]]*${var}:[[:space:]]*[^[:space:]]+" "$@" 2>/dev/null \
    | sed -E "s/^[[:space:]]*${var}:[[:space:]]*([^[:space:]#]+).*/\1/"
}
# 从脚本里取默认值：`TAG="${LIBCORE_TAG:-libcore-v1.14.8-r1}"`
default_from() { # <var>
  grep -hE "\\\$\{${1}:-[^}]+\}" "$FETCH" | sed -E "s/.*\\\$\{${1}:-([^}]+)\}.*/\1/"
}

wf="$ROOT/.github/workflows/ci.yml $ROOT/.github/workflows/release.yml"
ci_tags="$(tags_from LIBCORE_TAG "$ROOT/.github/workflows/ci.yml" | sort -u)"
rel_tags="$(tags_from LIBCORE_TAG "$ROOT/.github/workflows/release.yml" | sort -u)"
fetch_tags="$(default_from LIBCORE_TAG | sort -u)"

for src in "ci.yml:$ci_tags" "release.yml:$rel_tags" "fetch-libcore.sh:$fetch_tags"; do
  src_name="${src%%:*}"
  src_vals="${src#*:}"
  cnt="$(printf '%s\n' "$src_vals" | grep -c . || true)"
  if [ "$cnt" -ne 1 ]; then
    fail "${src_name} 必须恰好定义 1 个 LIBCORE_TAG（当前：${cnt}）"
  fi
done

main_tags="$( { printf '%s\n' "$ci_tags"; printf '%s\n' "$rel_tags"; printf '%s\n' "$fetch_tags"; } | grep -v '^$' | sort -u )"

# 所有字面出现的 tag（grep -o，去重；去掉行尾可能粘上的 . 与 -）
# shellcheck disable=SC2086
all_tags="$( grep -ohE 'libcore-v[0-9][0-9A-Za-z._-]*' $wf "$FETCH" 2>/dev/null \
  | sed -E 's/[._-]+$//' | sort -u )"
[ -n "$all_tags" ] || fail "在 ci.yml / release.yml / fetch-libcore.sh 里一个 libcore tag 都没找到"
for t in $all_tags; do
  if ! awk -v p="$t/" '$1 !~ /^#/ && index($2, p) == 1 { f = 1 } END { exit f ? 0 : 1 }' "$SUMS"; then
    fail "缺少校验和：tag ${t} 在校验和文件里一条都没有"
  fi
done

[ -n "$main_tags" ] || fail "没有找到 LIBCORE_TAG（ci.yml / release.yml / fetch-libcore.sh）"
if [ "$(printf '%s\n' "$main_tags" | grep -c .)" -ne 1 ]; then
  fail "ci.yml / release.yml / fetch-libcore.sh 的 LIBCORE_TAG 不一致：$(echo "$main_tags" | tr '\n' ' ')"
fi

need() { # <tag> <asset>
  if ! awk -v k="$1/$2" '$1 !~ /^#/ && $2 == k { f = 1 } END { exit f ? 0 : 1 }' "$SUMS"; then
    fail "缺少校验和：${1}/${2}"
  fi
}
for t in $main_tags; do
  for a in libcore.aar Libcore.xcframework.zip libcore.dylib libcore.dll libcore.so; do
    need "$t" "$a"
  done
done

[ "$bad" = 0 ] || exit 1
echo "check-libcore-checksums: OK（$(echo $all_tags | tr '\n' ' ')）"
