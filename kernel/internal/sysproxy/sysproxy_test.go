package sysproxy

import (
	"context"
	"strings"
	"sync"
	"testing"
)

type fakeRunner struct {
	mu      sync.Mutex
	calls   []string
	handler func(name string, args []string) (string, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(name, args)
	}
	return "", nil
}

func TestHasSetSystemProxy(t *testing.T) {
	if HasSetSystemProxy(`{"inbounds":[{"type":"mixed","tag":"mixed-in","listen":"127.0.0.1","listen_port":2080}]}`) {
		t.Fatal("expected false when set_system_proxy absent")
	}
	if !HasSetSystemProxy(`{"inbounds":[{"type":"mixed","tag":"mixed-in","listen":"127.0.0.1","listen_port":2080,"set_system_proxy":true}]}`) {
		t.Fatal("expected true when set_system_proxy=true")
	}
	if HasSetSystemProxy("invalid-json") {
		t.Fatal("expected false on invalid json")
	}
}

func TestDarwinDirectToStopRestoresDirect(t *testing.T) {
	state := map[string]map[string]string{
		"Wi-Fi": {
			"web":    "Enabled: No\nServer: \nPort: 0\nAuthenticated Proxy Enabled: 0\n",
			"secure": "Enabled: No\nServer: \nPort: 0\nAuthenticated Proxy Enabled: 0\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\nAuthenticated Proxy Enabled: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
	}
	r := &fakeRunner{
		handler: func(_ string, args []string) (string, error) {
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n*Disabled LAN\n", nil
			case "-getwebproxy":
				return state[args[1]]["web"], nil
			case "-getsecurewebproxy":
				return state[args[1]]["secure"], nil
			case "-getsocksfirewallproxy":
				return state[args[1]]["socks"], nil
			case "-getautoproxyurl":
				return state[args[1]]["auto"], nil
			}
			return "", nil
		},
	}

	g := NewGuard("darwin", r)
	if err := g.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop: %v", err)
	}
	// 第二次调用必须是幂等 no-op
	beforeSecond := len(r.calls)
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("second RestoreOnStop: %v", err)
	}
	if len(r.calls) != beforeSecond {
		t.Fatalf("expected idempotent RestoreOnStop, got extra calls: %v", r.calls[beforeSecond:])
	}

	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"networksetup -setwebproxystate Wi-Fi off",
		"networksetup -setsecurewebproxystate Wi-Fi off",
		"networksetup -setsocksfirewallproxystate Wi-Fi off",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "Disabled LAN") {
		t.Errorf("must ignore disabled network service:\n%s", joined)
	}
}

func TestDarwinPreExistingProxyAndRestartPreservesOriginal(t *testing.T) {
	// 启动前用户已有 HTTP/HTTPS 7890 + PAC；中途 sing-box 改成 2080 并重启，最终 Stop 仍须恢复回 7890 + PAC
	currentHost, currentPort, currentState := "127.0.0.1", "7890", "Yes"
	r := &fakeRunner{
		handler: func(_ string, args []string) (string, error) {
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n", nil
			case "-getwebproxy":
				return "Enabled: " + currentState + "\nServer: " + currentHost + "\nPort: " + currentPort + "\n", nil
			case "-getsecurewebproxy":
				return "Enabled: " + currentState + "\nServer: " + currentHost + "\nPort: " + currentPort + "\n", nil
			case "-getsocksfirewallproxy":
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case "-getautoproxyurl":
				return "URL: http://127.0.0.1:9090/pac.js\nEnabled: Yes\n", nil
			}
			return "", nil
		},
	}

	g := NewGuard("darwin", r)
	if err := g.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart #1: %v", err)
	}
	// 模拟内核运行期间已经改写为 2080 端口，然后调用 Restart 前再次调 BeforeStart
	currentPort = "2080"
	if err := g.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart #2 (restart): %v", err)
	}
	// 模拟 sing-box Stop() 先将其禁用
	currentState, currentHost, currentPort = "No", "", "0"
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop: %v", err)
	}

	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"networksetup -setwebproxy Wi-Fi 127.0.0.1 7890",
		"networksetup -setwebproxystate Wi-Fi on",
		"networksetup -setsecurewebproxy Wi-Fi 127.0.0.1 7890",
		"networksetup -setsecurewebproxystate Wi-Fi on",
		"networksetup -setsocksfirewallproxystate Wi-Fi off",
		"networksetup -setautoproxyurl Wi-Fi http://127.0.0.1:9090/pac.js",
		"networksetup -setautoproxystate Wi-Fi on",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "2080") {
		t.Errorf("Restart leaked overwritten port 2080 into restore:\n%s", joined)
	}
}

func TestLinuxPreExistingGnomeProxyRestored(t *testing.T) {
	gnome := map[string]string{
		"org.gnome.system.proxy mode":           "'manual'",
		"org.gnome.system.proxy use-same-proxy": "false",
		"org.gnome.system.proxy autoconfig-url": "''",
		"org.gnome.system.proxy.http enabled":   "true",
		"org.gnome.system.proxy.http host":      "'127.0.0.1'",
		"org.gnome.system.proxy.http port":      "7890",
		"org.gnome.system.proxy.https host":     "'127.0.0.1'",
		"org.gnome.system.proxy.https port":     "7890",
		"org.gnome.system.proxy.socks host":     "'127.0.0.1'",
		"org.gnome.system.proxy.socks port":     "7891",
	}
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "gsettings" && args[0] == "get" {
				return gnome[args[1]+" "+args[2]], nil
			}
			if name == "kreadconfig6" || name == "kreadconfig5" {
				return "", context.Canceled
			}
			return "", nil
		},
	}

	g := NewGuard("linux", r)
	if err := g.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop: %v", err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"gsettings set org.gnome.system.proxy.http host 127.0.0.1",
		"gsettings set org.gnome.system.proxy.http port 7890",
		"gsettings set org.gnome.system.proxy.socks port 7891",
		"gsettings set org.gnome.system.proxy mode manual",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}
}

func TestWindowsPreExistingAndDirectRestore(t *testing.T) {
	// 场景 1：已有代理 + Override + PAC
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "reg" && args[0] == "query" {
				return `
HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Internet Settings
    ProxyEnable    REG_DWORD    0x1
    ProxyServer    REG_SZ    127.0.0.1:7890
    ProxyOverride    REG_SZ    localhost;127.*;<local>
`, nil
			}
			return "", nil
		},
	}
	g := NewGuard("windows", r)
	if err := g.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart: %v", err)
	}
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop: %v", err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		`reg add HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings /v ProxyEnable /t REG_DWORD /d 1 /f`,
		`reg add HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings /v ProxyServer /t REG_SZ /d 127.0.0.1:7890 /f`,
		`reg add HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings /v ProxyOverride /t REG_SZ /d localhost;127.*;<local> /f`,
		`reg delete HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings /v AutoConfigURL /f`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}

	// 场景 2：启动前直连 -> ProxyEnable=0，原本没有 ProxyServer 恢复时应尝试清理
	r2 := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "reg" && args[0] == "query" {
				return "    ProxyEnable    REG_DWORD    0x0\n", nil
			}
			return "", nil
		},
	}
	g2 := NewGuard("windows", r2)
	if err := g2.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart direct: %v", err)
	}
	if err := g2.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop direct: %v", err)
	}
	joined2 := strings.Join(r2.calls, "\n")
	if !strings.Contains(joined2, `/v ProxyEnable /t REG_DWORD /d 0 /f`) {
		t.Errorf("expected ProxyEnable=0 restore, got:\n%s", joined2)
	}
}
