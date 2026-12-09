package build_test

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/luuuuke88/clashmiao/kernel/internal/build"
	"github.com/luuuuke88/clashmiao/kernel/internal/build/gate"
	"github.com/luuuuke88/clashmiao/kernel/internal/options"
)

func profile(t *testing.T) build.Profile {
	t.Helper()
	p, err := build.ParseProfile([]byte(`{"outbounds":[{"type":"shadowsocks","tag":"n1","server":"example.net","server_port":8388,"method":"aes-128-gcm","password":"x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// enable-clash-api 加非空 web-secret：产出里没有 clash_api，且带 warning。
func TestClashAPIOptionsProduceWarningNotConfig(t *testing.T) {
	o := options.Default()
	o.EnableClashAPI, o.WebSecret = true, "synthetic-secret"
	raw, warnings, err := build.Build(profile(t), o, build.AndroidEnv())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("clash_api")) || bytes.Contains(raw, []byte("synthetic-secret")) {
		t.Fatalf("配置里不该有 clash_api 与它的密钥:\n%s", raw)
	}
	found := false
	for _, w := range warnings {
		if strings.HasPrefix(w, options.WarnClashAPI+":") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应带 %s 警告，实际 %v", options.WarnClashAPI, warnings)
	}
}

// 默认选项不动 clash 相关键时，不产生多余警告。
func TestDefaultOptionsProduceNoWarnings(t *testing.T) {
	_, warnings, err := build.Build(profile(t), options.Default(), build.AndroidEnv())
	if err != nil || len(warnings) != 0 {
		t.Fatalf("err=%v warnings=%v", err, warnings)
	}
}

func TestBuildRejectsNilOptions(t *testing.T) {
	_, _, err := build.Build(profile(t), nil, build.AndroidEnv())
	if err == nil || !strings.HasPrefix(err.Error(), build.PrefixBuildFailed) {
		t.Fatalf("err = %v", err)
	}
}

// IPv6 开关控制 TUN 地址族；平台不支持 v6 时即使用户选了 v6 也不带 v6 地址。
func TestIPv6ControlsTunAddress(t *testing.T) {
	has := func(o *options.Options, env build.Env) bool {
		raw, _, err := build.Build(profile(t), o, env)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(raw, []byte("fdfe:dcba:9876::1/126"))
	}
	o := options.Default()
	if has(o, build.AndroidEnv()) {
		t.Error("ipv4_only 不该有 v6 地址")
	}
	o.IPv6Mode = "prefer_ipv6"
	if !has(o, build.AndroidEnv()) {
		t.Error("prefer_ipv6 应有 v6 地址")
	}
	if has(o, build.Env{GOOS: "android", IPv6Supported: false}) {
		t.Error("平台不支持 v6 时不该有 v6 地址")
	}
}

// 允许局域网时 mixed-in / dns-in 监听所有地址，否则只监听回环。
func TestAllowLANControlsListen(t *testing.T) {
	o := options.Default()
	raw, _, _ := build.Build(profile(t), o, build.AndroidEnv())
	if bytes.Contains(raw, []byte(`"listen": "0.0.0.0"`)) {
		t.Error("默认不该监听 0.0.0.0")
	}
	o.AllowConnectionFromLAN = true
	raw, _, _ = build.Build(profile(t), o, build.AndroidEnv())
	if !bytes.Contains(raw, []byte(`"listen": "0.0.0.0"`)) {
		t.Error("允许局域网应监听 0.0.0.0")
	}
}

func TestParseProfileRejectsGarbage(t *testing.T) {
	if _, err := build.ParseProfile([]byte("not json")); err == nil || !strings.HasPrefix(err.Error(), build.PrefixBuildFailed) {
		t.Fatalf("err = %v", err)
	}
}

// iOS 环境：不生成 Android 专用的 override_android_vpn，其余与 Android 相同；产物要能过内核的 CheckConfig。
func TestIOSEnvOmitsAndroidOnlyKeys(t *testing.T) {
	o := options.Default()
	o.IPv6Mode = "prefer_ipv6"
	android, _, err := build.Build(profile(t), o, build.AndroidEnv())
	if err != nil {
		t.Fatal(err)
	}
	ios, _, err := build.Build(profile(t), o, build.IOSEnv())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(android, []byte("override_android_vpn")) {
		t.Fatal("Android 环境应带 override_android_vpn（对照组失效）")
	}
	if bytes.Contains(ios, []byte("override_android_vpn")) {
		t.Fatalf("iOS 环境不该带 override_android_vpn:\n%s", ios)
	}
	if !bytes.Contains(ios, []byte("fdfe:dcba:9876::1/126")) {
		t.Error("iOS 支持 IPv6：prefer_ipv6 时 TUN 应带 v6 地址")
	}
	stripped := bytes.ReplaceAll(android, []byte(`"override_android_vpn": true,`), nil)
	if !bytes.Equal(bytes.Join(bytes.Fields(stripped), nil), bytes.Join(bytes.Fields(ios), nil)) {
		t.Fatalf("除 override_android_vpn 外两个环境的产物应一致\nandroid:\n%s\nios:\n%s", android, ios)
	}
	if err := gate.CheckConfig(ios); err != nil {
		t.Fatalf("iOS 产物过不了 CheckConfig: %v", err)
	}
}

func TestDesktopEnv(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "box.log")
	env := build.DesktopEnv("darwin", logFile)
	if env.GOOS != "darwin" || !env.IPv6Supported || env.LogOutput != logFile {
		t.Fatalf("DesktopEnv = %+v, want GOOS=darwin IPv6Supported=true LogOutput=%q", env, logFile)
	}
	for _, mobile := range []build.Env{build.AndroidEnv(), build.IOSEnv()} {
		if mobile.LogOutput != "" {
			t.Fatalf("mobile env should not set LogOutput: %+v", mobile)
		}
	}
}

func TestMixedInboundSystemProxy(t *testing.T) {
	hasSystemProxy := func(raw []byte) bool {
		var c struct {
			Inbounds []map[string]any `json:"inbounds"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		for _, inb := range c.Inbounds {
			if inb["tag"] == build.TagMixedIn {
				v, _ := inb["set_system_proxy"].(bool)
				return v
			}
		}
		t.Fatalf("missing %s inbound", build.TagMixedIn)
		return false
	}

	o := options.Default()
	o.SetSystemProxy = true
	for _, desktopOS := range []string{"darwin", "windows", "linux"} {
		raw, _, err := build.Build(profile(t), o, build.DesktopEnv(desktopOS, ""))
		if err != nil {
			t.Fatal(err)
		}
		if !hasSystemProxy(raw) {
			t.Errorf("%s desktop with SetSystemProxy=true must set mixed-in set_system_proxy=true", desktopOS)
		}
	}
	for _, mobileEnv := range []build.Env{build.AndroidEnv(), build.IOSEnv()} {
		raw, _, err := build.Build(profile(t), o, mobileEnv)
		if err != nil {
			t.Fatal(err)
		}
		if hasSystemProxy(raw) {
			t.Errorf("mobile env %q must never emit set_system_proxy", mobileEnv.GOOS)
		}
	}

	o.SetSystemProxy = false
	raw, _, err := build.Build(profile(t), o, build.DesktopEnv(runtime.GOOS, ""))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("set_system_proxy")) {
		t.Errorf("SetSystemProxy=false must omit set_system_proxy:\n%s", raw)
	}
}

func TestDesktopBuildConfig(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "box.log")
	o := options.Default()
	o.IPv6Mode = "prefer_ipv6"
	o.SetSystemProxy = true
	raw, _, err := build.Build(profile(t), o, build.DesktopEnv(runtime.GOOS, logFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("override_android_vpn")) {
		t.Fatalf("desktop config must not contain override_android_vpn:\n%s", raw)
	}
	var c struct {
		Log struct {
			Output string `json:"output"`
		} `json:"log"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Log.Output != logFile {
		t.Fatalf("log.output = %q, want %q", c.Log.Output, logFile)
	}
	if vs := gate.CheckInvariants(raw, o, build.DesktopEnv(runtime.GOOS, logFile)); len(vs) != 0 {
		t.Fatalf("desktop config invariant violations: %v", vs)
	}
	if err := gate.CheckConfig(raw); err != nil {
		t.Fatalf("desktop config failed CheckConfig: %v", err)
	}
}
