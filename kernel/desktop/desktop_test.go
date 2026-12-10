package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockSysProxyRunner struct {
	mu      sync.Mutex
	calls   []string
	handler func(name string, args []string) (string, error)
}

func (m *mockSysProxyRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	m.mu.Lock()
	m.calls = append(m.calls, cmd)
	h := m.handler
	m.mu.Unlock()
	if h != nil {
		return h(name, args)
	}
	return "", nil
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func TestDesktopRuntimeLifecycleAndSysproxyRestore(t *testing.T) {
	dir := t.TempDir()
	baseDir := filepath.Join(dir, "base")
	workDir := filepath.Join(dir, "work")
	tempDir := filepath.Join(dir, "temp")

	var (
		mu       sync.Mutex
		statuses []string
		statsCh  = make(chan string, 16)
		groupsCh = make(chan string, 16)
	)
	post := func(port int64, msg string) {
		switch port {
		case 100:
			var s struct {
				Status string `json:"status"`
			}
			if json.Unmarshal([]byte(msg), &s) == nil {
				mu.Lock()
				statuses = append(statuses, s.Status)
				mu.Unlock()
			}
		case 101:
			select {
			case statsCh <- msg:
			default:
			}
		case 102:
			select {
			case groupsCh <- msg:
			default:
			}
		}
	}

	runner := &mockSysProxyRunner{
		handler: func(_ string, args []string) (string, error) {
			if args[0] == "-listallnetworkservices" {
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n", nil
			}
			if args[0] == "-getwebproxy" {
				return "Enabled: Yes\nServer: 127.0.0.1\nPort: 7890\n", nil
			}
			if args[0] == "-getsecurewebproxy" {
				return "Enabled: No\nServer: \nPort: 0\n", nil
			}
			if args[0] == "-getsocksfirewallproxy" {
				return "Enabled: No\nServer: \nPort: 0\n", nil
			}
			if args[0] == "-getautoproxyurl" {
				return "URL: (null)\nEnabled: No\n", nil
			}
			return "", nil
		},
	}

	r := newDesktopRuntime("darwin", runner, post)
	if err := r.Setup(baseDir, workDir, tempDir, 100, false); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	// 准备最小订阅与选项（注意测试中混合入站不要真正调 OS SetSystemProxy，仅测 GenerateConfig 下是否开启；
	// 然后把 Start 的 mock runner + 非 set_system_proxy 或 BeforeStart/Restore 验证串联）
	rawSub := filepath.Join(dir, "sub.json")
	profilePath := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(rawSub, []byte(`{"outbounds":[{"type":"shadowsocks","tag":"node-1","server":"127.0.0.1","server_port":8388,"method":"aes-128-gcm","password":"x"},{"type":"shadowsocks","tag":"node-2","server":"127.0.0.1","server_port":8389,"method":"aes-128-gcm","password":"y"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Parse(profilePath, rawSub, false); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	p1 := freeLoopbackPort(t)
	optsWithSysProxy := `{"mixed-port":` + itoa(p1) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":true}`
	if err := r.ChangeConfigOptions(optsWithSysProxy); err != nil {
		t.Fatalf("ChangeConfigOptions(sysproxy): %v", err)
	}
	gen, err := r.GenerateConfig(profilePath)
	if err != nil {
		t.Fatalf("GenerateConfig: %v", err)
	}
	if !strings.Contains(gen, `"set_system_proxy": true`) || !strings.Contains(gen, "box.log") || strings.Contains(gen, "override_android_vpn") {
		t.Fatalf("GenerateConfig desktop fields mismatch:\n%s", gen)
	}

	// 真实启动测试不在单测里改宿主真实 OS 代理：关闭 SetSystemProxy 起服务，另外测 proxyGuard 独立快照恢复
	p2 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p2) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatalf("ChangeConfigOptions: %v", err)
	}
	// 先模拟启动前有代理 7890
	if err := r.proxyGuard.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}

	if err := r.Start(profilePath, false); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Start(profilePath, false); err == nil || !strings.Contains(err.Error(), "instance not stopped") {
		t.Fatalf("second Start = %v, want 'instance not stopped'", err)
	}

	// 确认 clashmiao-logs/box.log 已生成（桌面专属 log.output 生效）
	if _, err := os.Stat(filepath.Join(workDir, "clashmiao-logs", "box.log")); err != nil {
		t.Fatalf("expected clashmiao-logs/box.log to exist in workingDir: %v", err)
	}

	if err := r.StartCommandClient(cmdStats, 101); err != nil {
		t.Fatalf("StartCommandClient(stats): %v", err)
	}
	if err := r.StartCommandClient(cmdGroups, 102); err != nil {
		t.Fatalf("StartCommandClient(groups): %v", err)
	}

	select {
	case msg := <-statsCh:
		var m map[string]any
		if err := json.Unmarshal([]byte(msg), &m); err != nil {
			t.Fatalf("invalid stats json %q: %v", msg, err)
		}
		for _, k := range []string{"connections-in", "connections-out", "uplink", "downlink", "uplink-total", "downlink-total"} {
			if _, ok := m[k]; !ok {
				t.Errorf("stats json missing key %q: %s", k, msg)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for stats frame")
	}

	select {
	case msg := <-groupsCh:
		var gs []desktopGroupWire
		if err := json.Unmarshal([]byte(msg), &gs); err != nil || len(gs) == 0 {
			t.Fatalf("invalid groups json %q: %v", msg, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for groups frame")
	}

	if err := r.SelectOutbound("select", "node-2"); err != nil {
		t.Fatalf("SelectOutbound: %v", err)
	}

	// Restart 到新端口：不能破坏之前快照 7890
	p3 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p3) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatalf("ChangeConfigOptions restart: %v", err)
	}
	if err := r.Restart(profilePath, false); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	if err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	runner.mu.Lock()
	cmds := strings.Join(runner.calls, "\n")
	runner.mu.Unlock()
	if !strings.Contains(cmds, "networksetup -setwebproxy Wi-Fi 127.0.0.1 7890") {
		t.Errorf("expected Stop to restore pre-existing proxy 7890, got:\n%s", cmds)
	}

	mu.Lock()
	gotStatuses := strings.Join(statuses, ",")
	mu.Unlock()
	for _, want := range []string{"Starting", "Started", "Stopping", "Stopped"} {
		if !strings.Contains(gotStatuses, want) {
			t.Errorf("status sequence %q missing %q", gotStatuses, want)
		}
	}

	// 仅抑制未使用 import runtime 告警（保留给实际 c-shared goos 传参）
	_ = runtime.GOOS
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestDesktopRuntimeAnyTLSAndEndpointsOfflineCompile(t *testing.T) {
	dir := t.TempDir()
	r := newDesktopRuntime("darwin", nil, nil)
	if err := r.Setup(filepath.Join(dir, "base"), filepath.Join(dir, "work"), filepath.Join(dir, "temp"), 0, false); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	rawSub := filepath.Join(dir, "sub.json")
	profilePath := filepath.Join(dir, "profile.json")
	// 覆盖 sing-box 1.14.8 的 anytls 出站与 WireGuard endpoints 联合订阅离线解析。
	subJSON := `{
	  "outbounds": [
	    {"type": "anytls", "tag": "any-jp", "server": "jp.example.com", "server_port": 443, "password": "pw", "tls": {"enabled": true, "server_name": "jp.example.com"}}
	  ],
	  "endpoints": [
	    {"type": "wireguard", "tag": "wg-hk", "address": ["10.0.0.2/32"], "private_key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "peers": [{"address": "hk.example.com", "port": 51820, "public_key": "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=", "allowed_ips": ["0.0.0.0/0"]}]}
	  ]
	}`
	if err := os.WriteFile(rawSub, []byte(subJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Parse(profilePath, rawSub, false); err != nil {
		t.Fatalf("Parse(anytls+endpoints): %v", err)
	}
	gen, err := r.GenerateConfig(profilePath)
	if err != nil {
		t.Fatalf("GenerateConfig(anytls+endpoints): %v", err)
	}
	for _, want := range []string{`"any-jp"`, `"wg-hk"`, `"select"`, `"auto"`, `"anytls"`, `"wireguard"`} {
		if !strings.Contains(gen, want) {
			t.Errorf("GenerateConfig missing %s:\n%s", want, gen)
		}
	}
}

func TestDesktopRuntimeRestartFailNoDeadlockAndModeSwitchRestoresProxy(t *testing.T) {
	dir := t.TempDir()
	runner := &mockSysProxyRunner{
		handler: func(_ string, args []string) (string, error) {
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n", nil
			case "-getwebproxy":
				return "Enabled: Yes\nServer: 127.0.0.1\nPort: 7890\n", nil
			case "-getsecurewebproxy", "-getsocksfirewallproxy":
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case "-getautoproxyurl":
				return "URL: (null)\nEnabled: No\n", nil
			}
			return "", nil
		},
	}

	r := newDesktopRuntime("darwin", runner, nil)
	if err := r.Setup(filepath.Join(dir, "base"), filepath.Join(dir, "work"), filepath.Join(dir, "temp"), 0, false); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	rawSub := filepath.Join(dir, "sub.json")
	profilePath := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(rawSub, []byte(`{"outbounds":[{"type":"shadowsocks","tag":"node-1","server":"127.0.0.1","server_port":8388,"method":"aes-128-gcm","password":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Parse(profilePath, rawSub, false); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	// 1) 从 set-system-proxy:true 热切到 false 时，必须立即归还原代理（7890）
	if err := r.proxyGuard.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	p1 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p1) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatalf("ChangeConfigOptions(1): %v", err)
	}
	if err := r.Start(profilePath, false); err != nil {
		t.Fatalf("Start: %v", err)
	}
	p2 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p2) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatalf("ChangeConfigOptions(2): %v", err)
	}
	if err := r.Restart(profilePath, false); err != nil {
		t.Fatalf("Restart(mode switch): %v", err)
	}
	runner.mu.Lock()
	cmds := strings.Join(runner.calls, "\n")
	runner.mu.Unlock()
	if !strings.Contains(cmds, "networksetup -setwebproxy Wi-Fi 127.0.0.1 7890") {
		t.Fatalf("expected Restart mode switch to restore 7890 immediately, got:\n%s", cmds)
	}

	// 2) 并发 StartCommandClient 与必然在 StartOrReloadService 失败的 Restart，不得死锁
	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer busyLn.Close()
	busyPort := busyLn.Addr().(*net.TCPAddr).Port
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(busyPort) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatalf("ChangeConfigOptions(busy): %v", err)
	}

	doneStop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-doneStop:
				return
			default:
				_ = r.StartCommandClient(cmdStats, 201)
			}
		}
	}()

	restartDone := make(chan error, 1)
	go func() {
		restartDone <- r.Restart(profilePath, false)
	}()
	select {
	case err := <-restartDone:
		if err == nil {
			close(doneStop)
			wg.Wait()
			t.Fatal("expected Restart on occupied mixed-port to fail")
		}
	case <-time.After(5 * time.Second):
		close(doneStop)
		wg.Wait()
		t.Fatal("Restart deadlocked with concurrent StartCommandClient")
	}
	close(doneStop)
	wg.Wait()
	_ = r.Stop()
}

func TestDesktopRuntimeConcurrentSameCommandModeSwitchErrAndLogTruncate(t *testing.T) {
	dir := t.TempDir()
	workDir := filepath.Join(dir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(workDir, "clashmiao-logs", "box.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, make([]byte, maxDesktopLogBytes+64), 0o600); err != nil {
		t.Fatal(err)
	}
	// 用户 Documents 根目录下的同名文件绝不能被应用启动截断。
	userDocLog := filepath.Join(workDir, "box.log")
	if err := os.WriteFile(userDocLog, make([]byte, maxDesktopLogBytes+128), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	failRestore := true
	runner := &mockSysProxyRunner{
		handler: func(_ string, args []string) (string, error) {
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n", nil
			case "-getwebproxy":
				return "Enabled: Yes\nServer: 127.0.0.1\nPort: 7890\n", nil
			case "-getsecurewebproxy", "-getsocksfirewallproxy":
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case "-getautoproxyurl":
				return "URL: (null)\nEnabled: No\n", nil
			case "-setwebproxy", "-setwebproxystate":
				mu.Lock()
				shouldFail := failRestore
				mu.Unlock()
				if shouldFail {
					return "", errors.New("restore locked")
				}
			}
			return "", nil
		},
	}

	r := newDesktopRuntime("darwin", runner, nil)
	if err := r.Setup(filepath.Join(dir, "base"), workDir, filepath.Join(dir, "temp"), 0, false); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	rawSub := filepath.Join(dir, "sub.json")
	profilePath := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(rawSub, []byte(`{"outbounds":[{"type":"shadowsocks","tag":"node-1","server":"127.0.0.1","server_port":8388,"method":"aes-128-gcm","password":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Parse(profilePath, rawSub, false); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	// 必须先通过 BeforeStart 注入快照，配置内 keep set-system-proxy:false，避免单测修改宿主机真实系统代理。
	if err := r.proxyGuard.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	p1 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p1) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(profilePath, false); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// 启动前超过 2 MiB 的专属日志 clashmiao-logs/box.log 应被截断，根目录用户文件保持原大小。
	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("Stat box.log: %v", err)
	}
	if fi.Size() >= maxDesktopLogBytes {
		t.Fatalf("expected oversized box.log truncated, got size %d", fi.Size())
	}
	ufi, err := os.Stat(userDocLog)
	if err != nil || ufi.Size() != maxDesktopLogBytes+128 {
		t.Fatalf("expected user Documents/box.log untouched, got fi=%v err=%v", ufi, err)
	}

	// 两个协程并发启动相同 command=cmdStats 时，Stop() 仍须干净退出不阻塞。
	var workers sync.WaitGroup
	stopConc := make(chan struct{})
	for i := 0; i < 2; i++ {
		port := int64(301 + i)
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				select {
				case <-stopConc:
					return
				default:
					_ = r.StartCommandClient(cmdStats, port)
				}
			}
		}()
	}

	// 热切到 set-system-proxy:false 且恢复报错时，Restart 必须报错而非吞错。
	p2 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p2) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatal(err)
	}
	if err := r.Restart(profilePath, false); err == nil {
		close(stopConc)
		workers.Wait()
		t.Fatal("expected Restart to return error when sysproxy restore fails on mode switch")
	}

	close(stopConc)
	workers.Wait()

	mu.Lock()
	failRestore = false
	mu.Unlock()
	if err := r.Stop(); err != nil {
		t.Fatalf("expected Stop retry to restore sysproxy cleanly, got: %v", err)
	}
}

func TestDesktopRuntimeRollbackFailureSurfacesRestoreErrorForRetry(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	failRestore := true
	runner := &mockSysProxyRunner{
		handler: func(_ string, args []string) (string, error) {
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n", nil
			case "-getwebproxy":
				return "Enabled: Yes\nServer: 127.0.0.1\nPort: 7890\n", nil
			case "-getsecurewebproxy", "-getsocksfirewallproxy":
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case "-getautoproxyurl":
				return "URL: (null)\nEnabled: No\n", nil
			case "-setwebproxy", "-setwebproxystate":
				mu.Lock()
				shouldFail := failRestore
				mu.Unlock()
				if shouldFail {
					return "", errors.New("rollback write locked")
				}
			}
			return "", nil
		},
	}

	r := newDesktopRuntime("darwin", runner, nil)
	if err := r.Setup(filepath.Join(dir, "base"), filepath.Join(dir, "work"), filepath.Join(dir, "temp"), 0, false); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	rawSub := filepath.Join(dir, "sub.json")
	profilePath := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(rawSub, []byte(`{"outbounds":[{"type":"shadowsocks","tag":"node-1","server":"127.0.0.1","server_port":8388,"method":"aes-128-gcm","password":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Parse(profilePath, rawSub, false); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := r.proxyGuard.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	p1 := freeLoopbackPort(t)
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(p1) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(profilePath, false); err != nil {
		t.Fatalf("Start: %v", err)
	}

	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyLn.Close()
	busyPort := busyLn.Addr().(*net.TCPAddr).Port
	if err := r.ChangeConfigOptions(`{"mixed-port":` + itoa(busyPort) + `,"local-dns-port":0,"enable-tun":false,"set-system-proxy":false}`); err != nil {
		t.Fatal(err)
	}

	err = r.Restart(profilePath, false)
	if err == nil || !strings.Contains(err.Error(), "restore sysproxy") {
		t.Fatalf("expected Restart error containing 'restore sysproxy', got: %v", err)
	}

	mu.Lock()
	failRestore = false
	mu.Unlock()
	if err := r.Stop(); err != nil {
		t.Fatalf("expected Stop retry to restore sysproxy after rollback failure, got: %v", err)
	}
}
