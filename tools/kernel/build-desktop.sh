#!/usr/bin/env bash
# build-desktop.sh — 从同一份 kernel/desktop 构建桌面端 libcore（macOS / Linux / Windows）。
#
# 用法：
#   tools/kernel/build-desktop.sh <macos|linux|windows>
#   tools/kernel/build-desktop.sh --check <macos|linux|windows> <库文件路径>
#
# 产物：<OUT_DIR>/<libcore.dylib|libcore.so|libcore.dll> 与对应 .sha256。
# 共享构建参数只来自 env.sh；Go 与 sing-box 固定参数只从 build-android.sh 读取。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=tools/kernel/env.sh
source "$SCRIPT_DIR/env.sh"

log()  { printf '\033[0;32m[kernel-desktop]\033[0m %s\n' "$*"; }
die()  { printf '\033[0;31m[kernel-desktop]\033[0m %s\n' "$*" >&2; exit 1; }
sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'; fi
}

pin() { sed -n "s/^$1=\"\\([^\"]*\\)\".*/\\1/p" "$SCRIPT_DIR/build-android.sh" | head -n 1; }
GO_VERSION="$(pin GO_VERSION)"
SINGBOX_MODULE="$(pin SINGBOX_MODULE)"
GODEBUG_DEFAULT="$(pin GODEBUG_DEFAULT)"
[ -n "$GO_VERSION" ] && [ -n "$SINGBOX_MODULE" ] && [ -n "$GODEBUG_DEFAULT" ] || die "读不到 build-android.sh 里的固定参数"

MACOS_MIN="13.0"
BUILD_PKG="./desktop"
REQUIRED_SYMBOLS="setupOnce setup start stop restart parse changeConfigOptions generateConfig generateWarpConfig selectOutbound urlTest startCommandClient stopCommandClient freeString"

ensure_go() {
  local want="go${GO_VERSION}"
  if command -v go >/dev/null 2>&1 && [ "$(go env GOVERSION 2>/dev/null || true)" = "$want" ]; then
    return 0
  fi

  local host_os host_arch go_platform go_sha256 go_tgz cache_dir
  host_os="$(uname -s)"
  host_arch="$(uname -m)"
  case "$host_os/$host_arch" in
    Darwin/arm64)  go_platform="darwin-arm64"; go_sha256="$(pin GO_SHA256_DARWIN_ARM64)" ;;
    Darwin/x86_64) go_platform="darwin-amd64"; go_sha256="$(pin GO_SHA256_DARWIN_AMD64)" ;;
    Linux/x86_64)  go_platform="linux-amd64";  go_sha256="$(pin GO_SHA256_LINUX_AMD64)" ;;
    *) die "当前主机 ${host_os}/${host_arch} 未预装 ${want}，请先安装对应 Go ${GO_VERSION}" ;;
  esac
  [ -n "$go_sha256" ] || die "读不到 ${go_platform} 的 Go sha256"

  cache_dir="${KERNEL_BUILD_CACHE:-$REPO_ROOT/build/kernel-cache}"
  mkdir -p "$cache_dir"
  go_tgz="go${GO_VERSION}.${go_platform}.tar.gz"
  if [ ! -f "$cache_dir/$go_tgz" ] || [ "$(sha256 "$cache_dir/$go_tgz")" != "$go_sha256" ]; then
    log "下载 Go ${GO_VERSION} (${go_platform})"
    curl -fsSL -o "$cache_dir/$go_tgz.part" "https://go.dev/dl/$go_tgz"
    mv "$cache_dir/$go_tgz.part" "$cache_dir/$go_tgz"
  fi
  [ "$(sha256 "$cache_dir/$go_tgz")" = "$go_sha256" ] || die "Go 压缩包 sha256 不匹配"

  WORK_GO="$(mktemp -d "${TMPDIR:-/tmp}/clashmiao-go-desktop.XXXXXX")"
  tar -xzf "$cache_dir/$go_tgz" -C "$WORK_GO"
  export GOROOT="$WORK_GO/go"
  export PATH="$GOROOT/bin:$PATH"
  [ "$(go env GOVERSION)" = "$want" ] || die "Go 版本不对：$(go env GOVERSION)"
}

singbox_version() {
  local v
  v="$(awk -v m="$SINGBOX_MODULE" '$1 == m { print $2; exit }' "$REPO_ROOT/kernel/go.mod")"
  case "$v" in
    v[0-9]*.[0-9]*.[0-9]*) printf '%s\n' "$v" ;;
    *) die "kernel/go.mod 里的 ${SINGBOX_MODULE} 不是正式 tag：${v}" ;;
  esac
}

check_buildinfo_raw() {
  local bin="$1" label="$2" sv="$3"
  local got_tags v
  raw() { LC_ALL=C grep -aoE "$1" "$bin" | head -n 1; }
  [ -n "$(raw "go${GO_VERSION//./\.}([^0-9]|\$)")" ] || die "${label}：Go 版本串不是 go${GO_VERSION}"
  [ -n "$(raw "dep	${SINGBOX_MODULE}	${sv//./\.}([^0-9.]|\$)")" ] || die "${label}：buildinfo 缺少 ${SINGBOX_MODULE} ${sv}"
  got_tags="$(raw "build	-tags=[A-Za-z0-9_,]+" | sed 's/^build	-tags=//')"
  [ "$(tr ',' '\n' <<<"$got_tags" | sort | tr '\n' ',')" = "$(tr ',' '\n' <<<"${KERNEL_TAGS}" | sort | tr '\n' ',')" ] \
    || die "${label}：build tags 与 env.sh 不一致（得到 ${got_tags}）"
  v="${sv#v}"
  LC_ALL=C grep -aqE "(^|[^0-9A-Za-z.])${v//./\.}(\$|[^0-9A-Za-z.])" "$bin" \
    || die "${label}：找不到独立版本串 ${v}"
  [ -n "$(raw "$(sed 's/[.]/\\./g' <<<"$GODEBUG_DEFAULT")")" ] || die "${label}：缺少 GODEBUG 默认值 ${GODEBUG_DEFAULT}"
}

check_macos_lib() {
  local lib="$1" sv="$2" archs id_out tmpd arch thin_bin minos_list m sym syms
  [ -f "$lib" ] || die "缺少产物：${lib}"
  archs="$(lipo -archs "$lib")" || die "lipo 读取架构失败：${lib}"
  case " $archs " in
    *" arm64 "*) ;;
    *) die "macOS libcore.dylib 缺 arm64（实际：${archs}）" ;;
  esac
  case " $archs " in
    *" x86_64 "*) ;;
    *) die "macOS libcore.dylib 缺 x86_64（实际：${archs}）" ;;
  esac

  tmpd="$(mktemp -d "${TMPDIR:-/tmp}/clashmiao-macos-check.XXXXXX")"
  for arch in arm64 x86_64; do
    thin_bin="$tmpd/libcore.${arch}.dylib"
    lipo -thin "$arch" "$lib" -output "$thin_bin" || die "提取切片失败：${arch}"

    id_out="$(otool -D "$thin_bin" | tail -n +2 | tr -d '[:space:]')"
    [ "$id_out" = "@rpath/libcore.dylib" ] || die "macos/${arch}：install_name 应为 @rpath/libcore.dylib，实际：${id_out}"

    minos_list="$(otool -l "$thin_bin" | awk '
      /cmd LC_BUILD_VERSION/ { in_bv = 1; plat = ""; next }
      in_bv && $1 == "platform" { plat = $2; next }
      in_bv && $1 == "minos" { print plat "=" $2; in_bv = 0; next }
    ')"
    [ -n "$minos_list" ] || die "macos/${arch}：缺少 LC_BUILD_VERSION minos"
    for m in $minos_list; do
      case "$m" in
        MACOS=*|1=*) ;;
        *) die "macos/${arch}：平台不是 macOS（${m}）" ;;
      esac
      local ver="${m#*=}"
      local major="${ver%%.*}"
      local minor="${ver#*.}"; minor="${minor%%.*}"
      if [ "$major" -gt 13 ] || { [ "$major" -eq 13 ] && [ "${minor:-0}" -gt 0 ]; }; then
        die "macos/${arch}：minos=${ver} 高于 ${MACOS_MIN}"
      fi
    done

    syms="$(nm -gU "$thin_bin")" || die "macos/${arch}：nm 读取失败"
    for sym in $REQUIRED_SYMBOLS; do
      grep -qE "(^|[[:space:]])_${sym}$" <<<"$syms" || die "macos/${arch}：缺少导出符号 ${sym}"
    done
    check_buildinfo_raw "$thin_bin" "macos/${arch}" "$sv"
  done
  rm -rf "$tmpd"
  log "macOS libcore.dylib 放行门通过（universal, @rpath/libcore.dylib, minos <= ${MACOS_MIN}, 14 符号 ✓）"
}

check_linux_lib() {
  local lib="$1" sv="$2" syms sym
  [ -f "$lib" ] || die "缺少产物：${lib}"
  syms="$(nm -D --defined-only "$lib")" || die "linux：nm 读取失败"
  for sym in $REQUIRED_SYMBOLS; do
    grep -qE "[[:space:]]${sym}$" <<<"$syms" || die "linux：缺少导出符号 ${sym}"
  done
  check_buildinfo_raw "$lib" "linux/amd64" "$sv"
  log "Linux libcore.so 放行门通过（amd64, 14 符号 ✓）"
}

check_windows_lib() {
  local lib="$1" sv="$2" exports sym
  [ -f "$lib" ] || die "缺少产物：${lib}"
  if command -v objdump >/dev/null 2>&1; then
    exports="$(objdump -p "$lib")" || die "windows：objdump 读取失败"
  elif command -v llvm-objdump >/dev/null 2>&1; then
    exports="$(llvm-objdump -p "$lib")" || die "windows：llvm-objdump 读取失败"
  else
    die "windows：需要 objdump 或 llvm-objdump 检查导出表"
  fi
  for sym in $REQUIRED_SYMBOLS; do
    grep -qE "[[:space:]]${sym}$" <<<"$exports" || die "windows：缺少导出符号 ${sym}"
  done
  check_buildinfo_raw "$lib" "windows/amd64" "$sv"
  log "Windows libcore.dll 放行门通过（amd64, 14 符号 ✓）"
}

check_target() {
  local target="$1" file="$2" sv
  sv="$(singbox_version)"
  case "$target" in
    macos)   check_macos_lib "$file" "$sv" ;;
    linux)   check_linux_lib "$file" "$sv" ;;
    windows) check_windows_lib "$file" "$sv" ;;
    *) die "未知桌面目标：${target}" ;;
  esac
}

WORK_GO=""
WORK_BUILD=""
cleanup() {
  [ -n "$WORK_GO" ] && rm -rf "$WORK_GO" || true
  [ -n "$WORK_BUILD" ] && rm -rf "$WORK_BUILD" || true
}
trap cleanup EXIT

if [ "${1:-}" = "--check" ]; then
  [ $# -eq 3 ] || die "用法：$0 --check <macos|linux|windows> <库文件路径>"
  check_target "$2" "$3"
  exit 0
fi

[ $# -eq 1 ] || die "用法：$0 <macos|linux|windows>"
TARGET="$1"

ensure_go
export GOTOOLCHAIN=local
export GOFLAGS="-mod=readonly"
export CGO_ENABLED=1

cd "$REPO_ROOT/kernel"
SV="$(go list -m -f '{{.Version}}' "$SINGBOX_MODULE")"
case "$SV" in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) die "go.mod 里的 ${SINGBOX_MODULE} 版本不是正式 tag：${SV}" ;;
esac

OUT_DIR="${OUT_DIR:-$REPO_ROOT/build/kernel}"
mkdir -p "$OUT_DIR"
WORK_BUILD="$(mktemp -d "${TMPDIR:-/tmp}/clashmiao-desktop-build.XXXXXX")"
LDFLAGS_ALL="${KERNEL_LDFLAGS_LINK} -X ${SINGBOX_MODULE}/constant.Version=${SV#v} -X runtime.godebugDefault=${GODEBUG_DEFAULT} -s -w -buildid="

case "$TARGET" in
  macos)
    [ "$(uname -s)" = Darwin ] || die "macos 目标只能在 macOS 主机上构建"
    for tool in lipo otool install_name_tool nm clang; do
      command -v "$tool" >/dev/null 2>&1 || die "缺少 ${tool}"
    done
    log "构建 macOS universal libcore.dylib（${SV}，minos ${MACOS_MIN}）"
    for arch in arm64 amd64; do
      GOOS=darwin GOARCH="$arch" \
        CGO_CFLAGS="-mmacosx-version-min=${MACOS_MIN}" \
        CGO_LDFLAGS="-mmacosx-version-min=${MACOS_MIN}" \
        go build -buildmode=c-shared -trimpath -buildvcs=false \
          -tags "$KERNEL_TAGS" -ldflags "$LDFLAGS_ALL" \
          -o "$WORK_BUILD/libcore.${arch}.dylib" "$BUILD_PKG"
    done
    OUT_FILE="$OUT_DIR/libcore.dylib"
    lipo -create "$WORK_BUILD/libcore.arm64.dylib" "$WORK_BUILD/libcore.amd64.dylib" -output "$OUT_FILE"
    install_name_tool -id "@rpath/libcore.dylib" "$OUT_FILE"
    check_macos_lib "$OUT_FILE" "$SV"
    ;;
  linux)
    [ "$(uname -s)" = Linux ] || die "linux 目标建议在 Linux 主机上使用本地 gcc 构建"
    log "构建 Linux amd64 libcore.so（${SV}）"
    OUT_FILE="$OUT_DIR/libcore.so"
    GOOS=linux GOARCH=amd64 \
      go build -buildmode=c-shared -trimpath -buildvcs=false \
        -tags "$KERNEL_TAGS" -ldflags "$LDFLAGS_ALL" \
        -o "$OUT_FILE" "$BUILD_PKG"
    check_linux_lib "$OUT_FILE" "$SV"
    ;;
  windows)
    log "构建 Windows amd64 libcore.dll（${SV}）"
    OUT_FILE="$OUT_DIR/libcore.dll"
    GOOS=windows GOARCH=amd64 \
      go build -buildmode=c-shared -trimpath -buildvcs=false \
        -tags "$KERNEL_TAGS" -ldflags "$LDFLAGS_ALL" \
        -o "$OUT_FILE" "$BUILD_PKG"
    check_windows_lib "$OUT_FILE" "$SV"
    ;;
  *)
    die "未知目标：${TARGET}（支持 macos | linux | windows）"
    ;;
esac

BASE_NAME="$(basename "$OUT_FILE")"
(cd "$OUT_DIR" && sha256 "$BASE_NAME" | sed "s/\$/  ${BASE_NAME}/" > "${BASE_NAME}.sha256")
log "完成：${OUT_FILE}（$(wc -c < "$OUT_FILE" | tr -d ' ') 字节）"
log "sha256：$(cut -d' ' -f1 "${OUT_FILE}.sha256")"
