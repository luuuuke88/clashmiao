#!/usr/bin/env bash
# fetch-libcore.test.sh — bin/fetch-libcore.sh 与 tools/kernel/check-libcore-checksums.sh 的单元测试
#
# 用法：bash bin/fetch-libcore.test.sh
# 把脚本拷进临时目录当作"仓库根"，PATH 最前面放一个假的 gh（把 FAKE_GH_CONTENT 写到 -O 指定的路径），
# 全程不联网、不碰真实仓库里的文件。断言：
#   1 内容与校验和一致 → 退出 0，文件保留
#   2 下载内容被篡改   → 非 0，文件被删除
#   2b 哈希工具不可用 → 非 0，刚下载的文件被删除
#   3 已存在的文件被篡改且没设 FORCE → 非 0，不能直接跳过，文件**保留**（可能是本地自编产物），
#     打印期望/实际值和 `FORCE=1 bin/fetch-libcore.sh android` 提示，也没有发起下载
#   4 tag 不在校验和文件里 → 非 0，提示「缺少校验和」，文件被删除
#   5 ios 缓存 zip 被篡改 → 非 0，ios/Frameworks/ 里没有解压出的内容
#   5b 生产端已拍平 bundle → 解压成功，顶层二进制与 Info.plist 保留
#   5c 未拍平版本化 bundle（Versions/A）→ 下载端明确拒绝（退出非 0），不留在 Frameworks
#   6 check-libcore-checksums.sh：单一 LIBCORE_TAG 覆盖完整 5 份资产放行、缺 tag / 缺资产 / 格式错误 / 重复条目拒绝，
#     以及任何位置（命令、注释）字面引用了未登记 tag 都拒绝
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC_ROOT="$(cd "$HERE/.." && pwd)"
FETCH="$SRC_ROOT/bin/fetch-libcore.sh"
CHECKER="$SRC_ROOT/tools/kernel/check-libcore-checksums.sh"

PASS=0; FAIL=0
ok()  { PASS=$((PASS + 1)); printf '  PASS  %s\n' "$*"; }
bad() { FAIL=$((FAIL + 1)); printf '  FAIL  %s\n' "$*"; }
check() { # <描述> <命令...>
  local desc="$1"; shift
  if "$@"; then ok "$desc"; else bad "$desc"; fi
}

[ -f "$FETCH" ] || { echo "FAIL  脚本不存在：$FETCH"; exit 1; }

WORK="$(mktemp -d)" || { echo "FAIL  无法创建临时目录" >&2; exit 1; }
[ -n "$WORK" ] && [ -d "$WORK" ] || { echo "FAIL  临时目录无效：$WORK" >&2; exit 1; }
trap '[ -n "${WORK:-}" ] && rm -rf "$WORK"' EXIT

sha() {
  if command -v sha256sum >/dev/null; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'; fi
}

MAIN_TAG=libcore-v9.9.9-r1

# 新建一个"仓库根"：bin/fetch-libcore.sh 副本 + 假 gh + 校验和文件
new_root() {
  R="$WORK/root"; rm -rf "$R"; mkdir -p "$R/bin" "$R/fakebin" "$R/tools/kernel"
  cp "$FETCH" "$R/bin/fetch-libcore.sh"
  cat >"$R/fakebin/gh" <<'GH'
#!/usr/bin/env bash
# 假 gh：只认 `gh release download <tag> -p <asset> -O <dest> ...`
out=""
while [ $# -gt 0 ]; do
  case "$1" in -O) out="$2"; shift ;; esac
  shift
done
echo "download" >> "$FAKE_GH_LOG"
[ -n "$out" ] || exit 2
printf '%s' "$FAKE_GH_CONTENT" > "$out"
GH
  chmod +x "$R/fakebin/gh"
  : > "$R/gh.log"
  GOOD="good-aar-content"
  printf '%s' "$GOOD" > "$WORK/good"
  printf '%s  %s/libcore.aar\n' "$(sha "$WORK/good")" "$MAIN_TAG" > "$R/sums.txt"
}

# run_fetch <content> <args...>：在 $R 里跑；环境变量由调用方 export 补充
run_fetch() {
  local content="$1"; shift
  OUT="$(cd "$R" && env PATH="$R/fakebin:$PATH" FAKE_GH_CONTENT="$content" FAKE_GH_LOG="$R/gh.log" \
        LIBCORE_CHECKSUMS="$R/sums.txt" LIBCORE_TAG="${T_MAIN:-$MAIN_TAG}" \
        "$@" 2>&1)"
  RC=$?
}

AAR() { echo "$R/android/app/libs/libcore.aar"; }
downloads() { wc -l <"$R/gh.log" | tr -d ' '; }

echo "== fetch-libcore.sh"

# 1 内容一致
new_root
run_fetch "$GOOD" bash bin/fetch-libcore.sh android
check "1 内容一致：退出 0" test "$RC" -eq 0
check "1 内容一致：文件保留" test -s "$(AAR)"

# 2 下载内容被篡改
new_root
run_fetch "tampered" bash bin/fetch-libcore.sh android
check "2 下载被篡改：退出非 0" test "$RC" -ne 0
check "2 下载被篡改：文件被删除" test ! -e "$(AAR)"
case "$OUT" in *期望*实际*) ok "2 下载被篡改：打印期望值和实际值" ;; *) bad "2 输出里没有期望/实际值：$OUT" ;; esac

# 2b 哈希工具不可用：fakebin 里放两个都失败的哈希工具（盖住系统自带的）
new_root
for h in sha256sum shasum; do printf '#!/bin/sh\nexit 1\n' >"$R/fakebin/$h"; chmod +x "$R/fakebin/$h"; done
run_fetch "$GOOD" bash bin/fetch-libcore.sh android
check "2b 哈希失败：退出非 0" test "$RC" -ne 0
check "2b 哈希失败：刚下载的文件被删除" test ! -e "$(AAR)"
case "$OUT" in *无法计算*sha256*) ok "2b 哈希失败：有明确提示" ;; *) bad "2b 输出里没有明确提示：$OUT" ;; esac

# 3 已存在但被篡改，没有 FORCE：不删（可能是开发者自己编的 libcore）
new_root
mkdir -p "$R/android/app/libs"; printf '%s' "tampered-existing" > "$(AAR)"
run_fetch "$GOOD" bash bin/fetch-libcore.sh android
check "3 复用文件被篡改：退出非 0" test "$RC" -ne 0
check "3 复用文件被篡改：文件保留且内容未变" test "$(cat "$(AAR)")" = "tampered-existing"
case "$OUT" in *期望*实际*) ok "3 复用文件被篡改：打印期望值和实际值" ;; *) bad "3 输出里没有期望/实际值：$OUT" ;; esac
case "$OUT" in *"FORCE=1 bin/fetch-libcore.sh android"*) ok "3 复用文件被篡改：提示 FORCE=1 重新下载" ;; *) bad "3 输出里没有 FORCE 提示：$OUT" ;; esac
check "3 复用文件被篡改：没有直接跳过也没有静默重下" test "$(downloads)" -eq 0
# 3b 已存在且正确 → 跳过下载，仍然通过
new_root
mkdir -p "$R/android/app/libs"; printf '%s' "$GOOD" > "$(AAR)"
run_fetch "tampered" bash bin/fetch-libcore.sh android
check "3b 复用文件正确：退出 0" test "$RC" -eq 0
check "3b 复用文件正确：未发起下载" test "$(downloads)" -eq 0

# 4 tag 不在校验和文件里
new_root
T_MAIN=libcore-v0.0.0-unknown run_fetch "$GOOD" bash bin/fetch-libcore.sh android
check "4 缺条目：退出非 0" test "$RC" -ne 0
case "$OUT" in *缺少校验和*) ok "4 缺条目：提示「缺少校验和」" ;; *) bad "4 输出里没有「缺少校验和」：$OUT" ;; esac
check "4 缺条目：未校验的文件不留在原地" test ! -e "$(AAR)"
unset T_MAIN

# 5 ios：缓存 zip 被篡改
new_root
mkdir -p "$R/.cache"; printf '%s' "tampered-zip" > "$R/.cache/libcore-ios.zip"
printf '%s  %s/Libcore.xcframework.zip\n' "0000000000000000000000000000000000000000000000000000000000000000" "$MAIN_TAG" >> "$R/sums.txt"
run_fetch "unused" bash bin/fetch-libcore.sh ios
check "5 ios 缓存被篡改：退出非 0" test "$RC" -ne 0
check "5 ios 缓存被篡改：zip 被删除" test ! -e "$R/.cache/libcore-ios.zip"
check "5 ios 缓存被篡改：Frameworks 里没有解压内容" test -z "$(ls -A "$R/ios/Frameworks" 2>/dev/null)"

# 5b ios：生产端已拍平的浅层 bundle（含二进制与 Info.plist）→ 解压并保留
if command -v zip >/dev/null; then
  new_root
  F="$WORK/z/Libcore.xcframework/ios-arm64/Libcore.framework"
  mkdir -p "$F/Headers" "$F/Modules" "$R/.cache"
  printf 'bin' > "$F/Libcore"
  printf 'plist-content' > "$F/Info.plist"
  : > "$F/Headers/Core.objc.h"
  : > "$F/Modules/module.modulemap"
  (cd "$WORK/z" && zip -qr "$R/.cache/libcore-ios.zip" Libcore.xcframework)
  printf '%s  %s/Libcore.xcframework.zip\n' "$(sha "$R/.cache/libcore-ios.zip")" "$MAIN_TAG" >> "$R/sums.txt"
  run_fetch "unused" bash bin/fetch-libcore.sh ios
  G="$R/ios/Frameworks/Libcore.xcframework/ios-arm64/Libcore.framework"
  check "5b 生产端浅层 bundle：退出 0" test "$RC" -eq 0
  check "5b 生产端浅层 bundle：二进制保留" test "$(cat "$G/Libcore" 2>/dev/null)" = "bin"
  check "5b 生产端浅层 bundle：Info.plist 保留" test "$(cat "$G/Info.plist" 2>/dev/null)" = "plist-content"
  rm -rf "$WORK/z"

  # 5c 未拍平的版本化 bundle（Versions/A）→ 必须被拒绝
  new_root
  F="$WORK/z/Libcore.xcframework/ios-arm64/Libcore.framework"
  mkdir -p "$F/Versions/A/Headers" "$F/Versions/A/Modules" "$F/Versions/A/Resources" "$R/.cache"
  printf 'bin' > "$F/Versions/A/Libcore"; : > "$F/Versions/A/Headers/Core.objc.h"; : > "$F/Versions/A/Modules/module.modulemap"
  : > "$F/Versions/A/Resources/Info.plist"
  ln -s A "$F/Versions/Current"
  for i in Headers Modules Libcore Resources; do ln -s "Versions/Current/$i" "$F/$i"; done
  (cd "$WORK/z" && zip -qry "$R/.cache/libcore-ios.zip" Libcore.xcframework)
  printf '%s  %s/Libcore.xcframework.zip\n' "$(sha "$R/.cache/libcore-ios.zip")" "$MAIN_TAG" >> "$R/sums.txt"
  run_fetch "unused" bash bin/fetch-libcore.sh ios
  check "5c 未拍平版本化 bundle：退出非 0" test "$RC" -ne 0
  check "5c 未拍平版本化 bundle：不保留无效 Frameworks" test ! -e "$R/ios/Frameworks/Libcore.xcframework"
  rm -rf "$WORK/z"
else
  echo "  SKIP  5b 没有 zip 命令"
fi

echo "== check-libcore-checksums.sh"

# 构造一个最小仓库根：fetch-libcore.sh 默认值 + 两个 workflow + 校验和
new_tree() {
  T="$WORK/tree"; rm -rf "$T"; mkdir -p "$T/bin" "$T/.github/workflows" "$T/tools/kernel"
  cat >"$T/bin/fetch-libcore.sh" <<EOS
TAG="\${LIBCORE_TAG:-$MAIN_TAG}"
EOS
  for w in ci release; do
    printf 'env:\n  LIBCORE_TAG: %s\n' "$MAIN_TAG" >"$T/.github/workflows/$w.yml"
  done
  H=$(printf '%064d' 1)
  {
    for a in libcore.aar Libcore.xcframework.zip libcore.dylib libcore.dll libcore.so; do
      echo "$H  $MAIN_TAG/$a"
    done
  } >"$T/tools/kernel/libcore-checksums.txt"
}
run_checker() { OUT="$(env -u LIBCORE_CHECKSUMS bash "$CHECKER" "$T" 2>&1)"; RC=$?; }

new_tree; run_checker
check "6 完整覆盖（单 tag 五资产）：通过" test "$RC" -eq 0

new_tree
sed -i.bak "s/$MAIN_TAG/libcore-v7.7.7-y/" "$T/.github/workflows/release.yml"; run_checker
check "6 workflow 用了没登记的 tag：失败" test "$RC" -ne 0

new_tree
sed -i.bak "s/$MAIN_TAG/libcore-v7.7.7-y/" "$T/.github/workflows/release.yml"
H=$(printf '%064d' 1)
for a in libcore.aar Libcore.xcframework.zip libcore.dylib libcore.dll libcore.so; do
  echo "$H  libcore-v7.7.7-y/$a"
done >>"$T/tools/kernel/libcore-checksums.txt"
run_checker
check "6 ci.yml 与 release.yml 使用不同 tag：失败" test "$RC" -ne 0

new_tree
grep -v "libcore.so" "$T/tools/kernel/libcore-checksums.txt" >"$T/x" && mv "$T/x" "$T/tools/kernel/libcore-checksums.txt"; run_checker
check "6 缺资产（libcore.so）：失败" test "$RC" -ne 0

new_tree
grep -v "Libcore.xcframework.zip" "$T/tools/kernel/libcore-checksums.txt" >"$T/x" && mv "$T/x" "$T/tools/kernel/libcore-checksums.txt"; run_checker
check "6 缺资产（Libcore.xcframework.zip）：失败" test "$RC" -ne 0

new_tree
grep -v "libcore.aar" "$T/tools/kernel/libcore-checksums.txt" >"$T/x" && mv "$T/x" "$T/tools/kernel/libcore-checksums.txt"; run_checker
check "6 缺资产（libcore.aar）：失败" test "$RC" -ne 0

new_tree
echo "nothex  $MAIN_TAG/extra" >>"$T/tools/kernel/libcore-checksums.txt"; run_checker
check "6 格式错误：失败" test "$RC" -ne 0

new_tree
printf '      - run: gh release download libcore-v6.6.6-z -p x\n' >>"$T/.github/workflows/ci.yml"; run_checker
check "6 命令里字面引用了未登记 tag：失败" test "$RC" -ne 0
case "$OUT" in *libcore-v6.6.6-z*) ok "6 未登记 tag：报出具体 tag" ;; *) bad "6 输出里没有该 tag：$OUT" ;; esac

new_tree
printf '# 旧 tag libcore-v5.5.5 只是打包标签\n' >>"$T/bin/fetch-libcore.sh"; run_checker
check "6 注释里引用了未登记 tag：失败" test "$RC" -ne 0

new_tree
echo "$(printf '%064d' 2)  $MAIN_TAG/libcore.aar" >>"$T/tools/kernel/libcore-checksums.txt"; run_checker
check "6 重复条目：失败" test "$RC" -ne 0

new_tree
: >"$T/.github/workflows/ci.yml"; run_checker
check "6 ci.yml 缺少 LIBCORE_TAG：失败" test "$RC" -ne 0

echo "---"
printf 'PASS=%d FAIL=%d\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
