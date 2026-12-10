# Release

## 正式发版

打一个 `v*` 的 tag 即可：

```bash
git tag v0.1.0
git push origin v0.1.0
```

## 先排练一次（强烈建议首次发版前做）

这条流水线的每一步都单独验证过，但**首次真实发版是它的第一次端到端运行**。
手动触发 `Release` 时请使用 `*-rehearsal*` 排练 tag（例如 `v0.3.0-rehearsal-1`，会强制生成 **draft** 且不触发官网同步）：

- 排练 tag 强制携带 `--draft --prerelease` 且校验同 SHA，未配 Apple 签名/公证凭据时允许跳过公证并给出 warning，核验产物后请直接删除、勿点 Publish；
- **正式版本号**（非 `*-rehearsal*`）即便在手动触发时勾选 `draft=true`，也会**强制执行 Apple 签名与公证**，同时将远端 tag 锁定推送到构建提交后带 `--verify-tag` 创建草稿（建议仓库同时开启 GitHub tag protection 规则防止 tag 移动或删除）；待人工点 Publish 公开后，`.github/workflows/notify-website.yml` 会自动核验状态并触发官网同步（也可按 tag 手动 `workflow_dispatch` 补发）；
- **预发布后缀**（如 `v2.0.0-beta.1` / `v0.3.0-rc.1`）自动标为 `--prerelease`，不会触发官网正式版通知或客户端 `releases/latest` 升级提醒。

## 发布产物

打 tag 后会构建并发布这些文件（四个平台）：

| 平台 | 文件 |
|---|---|
| Android | `ClashMiao-Android-arm64-v8a-<ver>.apk`（**仅此一个**，只支持 64 位设备） |
| macOS | `ClashMiao-macOS-universal-<ver>.dmg` / `-<ver>.zip`（Intel + Apple Silicon） |
| Windows | `ClashMiao-Windows-x64-<ver>-Setup.exe`（安装版）/ `ClashMiao-Windows-x64-<ver>.zip`（免安装） |
| Linux | `clashmiao_<ver>_amd64.deb` / `ClashMiao-Linux-x86_64-<ver>.tar.gz` |
| 全部 | `SHA256SUMS.txt` |

### Android 只出 arm64-v8a

`minSdk` 是 26（Android 8.0，2017 年），能跑本应用的设备基本都是 64 位；32 位
包在新的 ARMv9 芯片上反而无法执行。armeabi-v7a、x86_64 和通用包都不再产出，
包体从 219MB 降到 73.7MB。代价是 32 位设备和 x86_64 模拟器没有可用的发布包。

**要维持这个状态需要两处配合，缺一不可**：

1. `android/gradle.properties` 里的 `disable-abi-filtering=true`
2. 构建命令上的 `--target-platform android-arm64`

只做第 1 步不行：Flutter 的 gradle 插件会 `abiFilters.clear()` 再塞回它自己的
全量列表，把 `app/build.gradle.kts` 里写的设置整个抹掉（它源码注释声称"用户
自己配的优先"，但代码是无条件覆盖的）。

只做第 2 步更容易骗人：那只管住 Flutter 自己的 `libapp.so` / `libflutter.so`，
第三方 AAR 带来的 `libbox.so`（40MB+/架构）、`libsentry.so` 仍然三份全打进去。
包会从 219MB 掉到 176MB——**看着像改好了，其实一个 32 位库都没少**。只看体积
判断会被骗过去，要解包看 `lib/` 下有哪些目录。

`release.yml` 里有一道断言守着这件事：解包检查 `lib/` 下必须恰好只有
`arm64-v8a`。`abiFilters` 是并集语义，任何 buildType 加一项都会漏进产物，而多
出来的 `.so` 不会让构建失败，只会让包变大、并把"仅支持 64 位"变成一句假话。

debug 构建仍带 x86_64，供 CI 的 `smoke-android` 在 ubuntu runner 的 x86_64
模拟器上跑；这一项不影响发布产物。

**AAB 不在公开下载里**。`ClashMiao-Android-<ver>.aab` 在关闭应用内检查更新（`--dart-define=CLASHMIAO_DISABLE_UPDATE_CHECK=true`）后构建并作为单独的 workflow artifact（`store-android-aab`）上传，只用于上传 Play Store——终端用户下载 AAB 是装不上的，放在 release 资产里只会造成困惑。要上传商店时从 Actions 页面的 artifact 里下载。

发布前会跑格式化、静态分析、单测与内核放行门，然后逐平台校验产物存在、`libcore` 与导出符号完整、以及 macOS 13.0+（`minos <= 13.0`）双架构一致。

### 全端全绿硬门禁

`publish` 必须同时满足 `quality`、`kernel`、`android`、`macos`、`windows`、`linux` **全部 `success`** 才执行；`bin/collect-release-assets.sh` 显式核对四平台主包（Android APK、macOS DMG、Windows Setup.exe、Linux .deb）及 `SHA256SUMS.txt` 全部齐全。无论正式版本还是排练草稿，已存在的同名 Release 一律禁止覆盖（含 `--clobber`），且正式版本号发布及正式草稿都会先校验/锁定 tag SHA 并以 `--verify-tag` 创建，防止产物与 tag 来源不一致。

## 版本号来自 tag，不是 pubspec

`pubspec.yaml` 里的 `version:` **不参与**发布产物的版本号。CI 从 tag 推导：

- `--build-name` = tag 去掉 `v` 前缀和 prerelease 后缀（`v1.2.3` → `1.2.3`，
  `v2.0.0-beta.1` → `2.0.0`，因为 Flutter 的 `--build-name` 不接受 prerelease 段）
- `--build-number` = `github.run_number`（仓库级严格递增）

tag 推导不出合法的 `x.y.z` 时，`quality` job 直接失败——它是其它 job 的
`needs`，所以在这里 fail 比让三个 build job 并行跑一半再各炸一次好。

**为什么不能省这一步**：产物版本如果用 pubspec 里写死的 `0.1.0+1`，会有两个
硬性后果——① versionCode 恒为 1，Play Store 要求严格递增，第二个包直接被拒；
② App 里报的版本永远比 tag 旧，「检查更新」（比较 `PackageInfo.version` 与
最新 tag）会对所有用户**永久误报**有新版本，因为更新完新包报的还是老版本号。

---

## 构建期参数（`--dart-define`）

所有编译期参数集中声明在 `lib/core/env/build_config.dart`，由
`release.yml` 从仓库的 Secrets / Variables 注入。**没有配置的项不会让构建
失败，但对应功能在正式包里就是不可用的**，并且 UI 会隐藏该入口而不是显示
一个点了没反应的死链。

| 参数 | 来源 | 没配置的后果 |
|---|---|---|
| `SENTRY_DSN` | Secret `SENTRY_DSN` | **线上崩溃完全不可见**（Sentry SDK 永不初始化） |
| `GITHUB_REPO_SLUG` | Variable `REPO_SLUG` | "检查更新"永远回"已是最新" |
| `GITHUB_REPO_URL` | Variable `REPO_URL` | 有兜底默认值，跳项目主页 |
| `TELEGRAM_CHANNEL_URL` | Variable `TELEGRAM_CHANNEL_URL` | 关于页不显示这一项 |
| `PRIVACY_POLICY_URL` | Variable `PRIVACY_POLICY_URL` | 关于页不显示这一项 —— **上架必需** |
| `TERMS_AND_CONDITIONS_URL` | Variable `TERMS_AND_CONDITIONS_URL` | 引导页条款入口失效 —— **上架必需** |
| `GEOIP_CDN_URL` | Variable `GEOIP_CDN_URL` | Geo 资源下载失败 |
| `GEOSITE_CDN_URL` | Variable `GEOSITE_CDN_URL` | 同上 |

> 变量名不能以 `GITHUB_` 开头（GitHub Actions 保留前缀），所以仓库 Variable
> 叫 `REPO_SLUG` / `REPO_URL`，注入到 App 里的 dart-define 名字保持不变。

Secrets 在 `Settings → Secrets and variables → Actions → Secrets`，
Variables 在同一页的 `Variables` 标签下。

---

## Android 签名（必须先做，否则 release 构建会直接失败）

`release.yml` **不会**在缺少签名配置时回退到 debug 签名。这是有意的：
debug 签名的 AAB 无法上架 Google Play，而且签名 key 一旦确定就不能更换——
产出一个"构建成功"的废包，比构建直接失败糟糕得多。

本地构建同理：没有 `android/key.properties` 时，`flutter build apk --release`、
`flutter build appbundle --release` 这类 release 构建会直接失败（debug 构建不受影响）。
只想本地试包、不打算分发时，显式加开关才会回退 debug 签名：

```bash
ORG_GRADLE_PROJECT_allowDebugSigning=true flutter build apk --release --target-platform android-arm64
```

CI 的 `build-android` 因为没有密钥，只验证 release 能构建，所以带着这个开关；
`release.yml` 不带，缺 Secret 就失败。

需要配置这四个 Secret：

- `ANDROID_KEYSTORE_BASE64`
- `ANDROID_KEY_ALIAS`
- `ANDROID_KEY_PASSWORD`
- `ANDROID_STORE_PASSWORD`

### 一条命令搞定

```bash
bash bin/setup-android-signing.sh
```

**零交互**，不问密码也不问证书信息。它会：用 `openssl rand` 生成 32 字符随机
密码 → 生成密钥 → 校验密码真能打开这个 keystore → base64 编码上传四个 Secret
→ 复查 Secret 是否齐。

密码写进 `~/clashmiao-signing-password.txt`（权限 600），全程不打印到屏幕、不
进命令历史。证书里的姓名/组织/城市那六项用 `-dname` 一次性写死——Android 只
校验密钥本身、不校验证书里的身份信息（不像 HTTPS 证书有 CA 验证），而 keytool
那段问答的最后一句"是否正确?"默认是"否"，回车会让它重问一轮，很容易卡住。

密码不匹配、keystore 残缺这些情况会**当场**报错中止，而不是等到 CI 构建时
才失败。上一次跑到一半留下的残缺 keystore 会被自动移到 `.broken.<时间戳>`
再重新生成。

### 为什么这一步必须你自己跑

这把密钥决定"谁能发布用户设备和 Google Play 认可为正版 ClashMiao 的更新"。
它必须只有你知道密码、由你离线备份。别人（包括 AI 助手）代跑的话，密码会
经过对方的上下文和 shell 历史，而你手上反而没有独立备份。

> ⚠️ **把 `~/clashmiao-upload-keystore.jks` 和密码离线备份好。** 丢了就再也
> 无法给已上架的应用发布更新——Google Play 不接受换签名 key 的新版本。

---

## macOS 签名与公证

现状：`release.yml` 里的签名/公证步骤要求 Apple 开发者账号（`MACOS_CERTIFICATE_*` 与 `MACOS_NOTARY_*`）才能生效。**所有正式版本号（非 `*-rehearsal*`）即使在手动触发勾选 `draft` 时也会强制要求签名与公证**，防止未公证正式 dmg 通过 Releases 页面一键 Publish 公开；仅 `*-rehearsal*` 排练 tag 允许缺凭据时给出 warning 并跳过公证。系统最低版本要求为 **macOS 13.0+**，`release.yml` 与 `tools/kernel/build-desktop.sh` 会通过 `otool -l` 强校验主程序与 `libcore.dylib` 两个架构切片 `minos <= 13.0`。

未签名 dmg 的用户体验：首次打开会被 Gatekeeper 拦住（提示"无法验证开发者"），
需要**右键点击 App → 选择"打开" → 再次确认**。下载页务必写清这一步，否则
用户会以为软件坏了。

账号到位后配置：

- `MACOS_CERTIFICATE_P12_BASE64` — Developer ID Application 证书（.p12）的 base64
- `MACOS_CERTIFICATE_PASSWORD` — 该 .p12 的密码
- `MACOS_SIGNING_IDENTITY` — 形如 `Developer ID Application: Your Name (TEAMID)`
- `MACOS_NOTARY_APPLE_ID` — Apple ID
- `MACOS_NOTARY_PASSWORD` — App-specific password
- `MACOS_NOTARY_TEAM_ID` — Team ID

### 架构

macOS 产物是 **universal**（`x86_64` + `arm64`），Intel Mac 和 Apple Silicon
都能原生运行。CI 会显式校验最终 `.app` 的可执行文件和 `libcore.dylib` 两者
都包含这两个架构——只出 arm64 的话 Intel 用户装了也跑不起来
（Rosetta 只能 x86→arm，反向不行）。

重建桌面 libcore 时必须分别编 amd64/arm64，再用
`lipo -create` 合成。上传到 `libcore-v*` tag 的 dylib **必须是 universal**——
那个 tag 给所有人分发同一个文件，单架构等于直接砍掉一半用户。

`bin/fetch-libcore.sh macos` 下载完当场校验双架构，缺哪个报哪个。曾经它只
校验"宿主架构在不在"，于是一个纯 arm64 的资产在 Apple Silicon 开发机和 arm64
CI runner 上一路绿灯，直到 release 流水线跑完整个 macOS 构建才在最后一步炸。

### 手动发布 / 升级 libcore tag

libcore 的二进制不在仓库里，走 `libcore-v*` Release tag，由 `bin/fetch-libcore.sh`
拉取。脚本在下载之后、以及复用本地已有文件之前，都会对照
`tools/kernel/libcore-checksums.txt` 校验 sha256；不一致、或校验和文件里没有该
tag/资产，就失败：刚下载的文件和我们自己的缓存会被删掉；而跑之前就已经在
`android/app/libs/` 等构建读取路径上的文件**不会被删**（可能是本地自编的产物），
脚本会提示用 `FORCE=1 bin/fetch-libcore.sh <目标>` 重新下载并覆盖。所以新发（或换）一个 tag 的流程是：

1. 构建产物，上传到新 tag 的 Release。
2. 在产物目录生成校验和并**一并上传**，生成时排除已有的 `SHA256SUMS`（否则会把旧的
   一并算进去）：`ls | grep -vx SHA256SUMS | xargs shasum -a 256 > SHA256SUMS`。
3. 把该 tag 全部资产的校验值按 `<sha256>  <tag>/<asset>` 追加到
   `tools/kernel/libcore-checksums.txt`（两个空格，每行一条）；`SHA256SUMS` 自己的
   哈希不在它的内容里，另行 `shasum -a 256 SHA256SUMS` 算出后单独登记一条。
4. 更新 `ci.yml`、`release.yml` 与 `bin/fetch-libcore.sh` 里的 tag，然后跑
   `bash tools/kernel/check-libcore-checksums.sh`——它保证用到的每个 tag 都有
   条目，CI 的 `public-links` job 也会跑它。
5. `FORCE=1 bin/fetch-libcore.sh all` 真拉一遍，确认全部校验通过。

校验和只证明「拿到的就是登记时的那份」，不证明那份本身可信；登记前要自己核对产物。

---

## Windows 代码签名

**当前不签名。** SmartScreen 会对未签名的安装包弹"Windows 已保护你的电脑"，
用户需要点 **"更多信息" → "仍要运行"** 才能安装。下载页必须写清这一步。

`release.yml` 已预留签名位，购买 OV/EV 代码签名证书后配置：

- `WINDOWS_CERTIFICATE_PFX_BASE64`
- `WINDOWS_CERTIFICATE_PASSWORD`

---

## 发布前检查清单

- [ ] 四个 Android 签名 Secret 已配置（跑 `bin/setup-android-signing.sh`；否则 Android 包不产出）
- [ ] `SENTRY_DSN` 已配置（否则线上崩溃看不到）
- [ ] `PRIVACY_POLICY_URL` / `TERMS_AND_CONDITIONS_URL` 已配置（上架必需）
- [ ] `REPO_SLUG` 已配置（否则"检查更新"永远说已是最新）
- [ ] 下载页写清 macOS 首次打开需右键、Windows 需过 SmartScreen
- [ ] keystore 文件与密码已离线备份（**最重要的一条**）
- [ ] 先用手动触发 + `draft` 排练过一次，确认产物和正文都对
