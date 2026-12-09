#!/usr/bin/env bash
# collect-release-assets.sh — 把各平台 job 上传的 artifact 收集到一个暂存目录，
# 供 SHA256SUMS 生成和 `gh release upload` 使用。
#
#   bin/collect-release-assets.sh <artifacts-dir> <staging-dir>
#   bin/collect-release-assets.sh --verify-sums <staging-dir>
#
# 只收 `release-*` 前缀的 artifact。`store-android-aab` 故意排除：AAB 是
# Play Store 的上传格式，终端用户下载了装不上，放进公开下载列表只会造成困惑。
# 收集后按文件名强校验四平台主包全部在列，防止任一端静默缺包。
set -euo pipefail

log() { printf '\033[0;32m[collect]\033[0m %s\n' "$*" >&2; }
die() { printf '\033[0;31m[collect]\033[0m %s\n' "$*" >&2; exit 1; }

REQUIRED_PATTERNS=(
  'ClashMiao-Android-arm64-v8a-*.apk'
  'ClashMiao-macOS-universal-*.dmg'
  'ClashMiao-Windows-x64-*-Setup.exe'
  'clashmiao_*_amd64.deb'
)

verify_sums() {
  local staging="$1" sums_file pat line_ok
  [ -d "$staging" ] || die "找不到暂存目录：$staging"
  sums_file="$staging/SHA256SUMS.txt"
  [ -s "$sums_file" ] || die "缺少或空的 SHA256SUMS.txt：$sums_file"

  (
    cd "$staging"
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum -c SHA256SUMS.txt
    else
      shasum -a 256 -c SHA256SUMS.txt
    fi
  ) >&2 || die "SHA256SUMS.txt 哈希校验失败"

  for pat in "${REQUIRED_PATTERNS[@]}"; do
    # shellcheck disable=SC2001
    local regex
    regex="$(printf '%s' "$pat" | sed 's/[.[\^$+?(){}|]/\\&/g; s/\*/.*/g')"
    line_ok="$(awk '{print $2}' "$sums_file" | grep -E "^${regex}$" || true)"
    [ -n "$line_ok" ] || die "SHA256SUMS.txt 缺少主包条目：${pat}"
  done
  log "SHA256SUMS.txt 四平台主包哈希核验通过"
}

if [ "${1:-}" = "--verify-sums" ]; then
  [ $# -eq 2 ] || die "用法: bin/collect-release-assets.sh --verify-sums <staging-dir>"
  verify_sums "$2"
  exit 0
fi

ARTIFACTS="${1:?用法: bin/collect-release-assets.sh <artifacts-dir> <staging-dir>}"
STAGING="${2:?用法: bin/collect-release-assets.sh <artifacts-dir> <staging-dir>}"

[ -d "$ARTIFACTS" ] || die "找不到 artifact 目录：$ARTIFACTS"

# 暂存目录必须是空的或不存在。非空说明它撞上了别的东西（仓库目录、上次运行
# 的残留），继续下去会把无关文件当成发布产物。
if [ -e "$STAGING" ]; then
  [ -d "$STAGING" ] || die "$STAGING 已存在且不是目录"
  if [ -n "$(ls -A "$STAGING" 2>/dev/null)" ]; then
    die "暂存目录 $STAGING 非空——它可能撞上了仓库里的同名目录。换一个路径（建议 \$RUNNER_TEMP 下）"
  fi
fi
mkdir -p "$STAGING"

# 递归找文件，**不要**只扫 release-*/ 的第一层。upload-artifact 会保留所传
# 路径的「最近公共祖先」目录结构：一个 job 如果传了 build/installer/x.exe 和
# build/release/y.zip，公共祖先是 build/，artifact 里就带着 installer/ 和
# release/ 两层子目录；而所有文件都在同一个目录下的 job，落下来就是平的。
# 只扫一层的话，前者的文件会被**静默跳过**——排练时 windows job 明明成功，
# release 里却一个 Windows 包都没有，就是这么来的。
shopt -s nullglob
for dir in "$ARTIFACTS"/release-*/; do
  while IFS= read -r -d '' f; do
    base="$(basename "$f")"
    # 重名会让后一个悄悄盖掉前一个，发出去的包少一个而没有任何提示。
    [ -e "$STAGING/$base" ] && die "两个 artifact 里都有 ${base}，重名会互相覆盖"
    cp "$f" "$STAGING/$base"
  done < <(find "$dir" -type f -print0)
done

# -maxdepth 1：只数暂存目录顶层。产物都是单个文件，出现子目录就是收错了东西。
COUNT="$(find "$STAGING" -maxdepth 1 -type f | wc -l | tr -d ' ')"
[ "$COUNT" -gt 0 ] || die "一个平台的产物都没有，不发布空 release"

for pat in "${REQUIRED_PATTERNS[@]}"; do
  found="$(find "$STAGING" -maxdepth 1 -type f -name "$pat" -print -quit)"
  [ -n "$found" ] || die "缺少必需的平台主包：${pat}"
done

log "收到 $COUNT 个文件（四平台主包齐全）："
find "$STAGING" -maxdepth 1 -type f | sort | while IFS= read -r p; do
  printf '  %s (%s bytes)\n' "$(basename "$p")" "$(wc -c < "$p" | tr -d ' ')" >&2
done

# 只有这一行走 stdout，方便调用方 `COUNT=$(...)`。
echo "$COUNT"
