package sysproxy

import (
	"context"
	"errors"
	"os/exec"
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
				return "", exec.ErrNotFound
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

func TestDarwinRouteDefaultOnlyTouchesDefaultService(t *testing.T) {
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "route" {
				return "   route to: default\n  interface: en0\n", nil
			}
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\n", nil
			case "-listallhardwareports":
				return "Hardware Port: Ethernet\nDevice: en1\n\nHardware Port: Wi-Fi\nDevice: en0\n", nil
			case "-getwebproxy", "-getsecurewebproxy", "-getsocksfirewallproxy":
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case "-getautoproxyurl":
				return "URL: (null)\nEnabled: No\n", nil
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
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "Wi-Fi") {
		t.Errorf("expected Wi-Fi restore, got:\n%s", joined)
	}
	if strings.Contains(joined, "networksetup -setwebproxystate Ethernet") {
		t.Errorf("must not touch non-default Ethernet service:\n%s", joined)
	}
}

func TestLinuxKDEPartialProxyClearsOtherFieldsAndGnomeFTP(t *testing.T) {
	kde := map[string]string{
		"ProxyType": "1",
		"httpProxy": "http://127.0.0.1:7890",
		// 原来未配置 https/socks/ftp，期望恢复时显式清空而非留下 sing-box 的端口
		"httpsProxy": "",
		"socksProxy": "",
		"ftpProxy":   "",
	}
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "gsettings" {
				return "", errors.New("no gnome")
			}
			if name == "kreadconfig6" && args[len(args)-2] == "--key" {
				return kde[args[len(args)-1]], nil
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
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key httpProxy http://127.0.0.1:7890",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key httpsProxy ",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key socksProxy ",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key ftpProxy ",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key ProxyType 1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}
}

type fakeWininet struct {
	state   wininetState
	applied []wininetState
	fail    bool
}

func (f *fakeWininet) Query() (wininetState, error) { return f.state, nil }
func (f *fakeWininet) Apply(st wininetState) error {
	if f.fail {
		return errors.New("wininet busy")
	}
	f.applied = append(f.applied, st)
	return nil
}

func TestWindowsWinINetCasesAndRetryOnFailure(t *testing.T) {
	cases := []struct {
		name string
		init wininetState
	}{
		{
			name: "直连且关闭自动检测",
			init: wininetState{Flags: 1},
		},
		{
			name: "仅 PAC",
			init: wininetState{Flags: 1 | 4, AutoConfigURL: "http://127.0.0.1:9090/pac.js"},
		},
		{
			name: "手动代理与 bypass",
			init: wininetState{Flags: 1 | 2, ProxyServer: "http://127.0.0.1:7890", ProxyBypass: "localhost;127.*"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeWininet{state: tc.init}
			g := NewGuard("windows", nil)
			g.wininet = store
			if err := g.BeforeStart(context.Background(), true); err != nil {
				t.Fatalf("BeforeStart: %v", err)
			}
			// 首次恢复失败：必须保留快照，允许第二次 RestoreOnStop 重试成功
			store.fail = true
			if err := g.RestoreOnStop(context.Background()); err == nil {
				t.Fatal("expected RestoreOnStop error when wininet Apply fails")
			}
			store.fail = false
			if err := g.RestoreOnStop(context.Background()); err != nil {
				t.Fatalf("retry RestoreOnStop: %v", err)
			}
			if len(store.applied) != 1 || store.applied[0] != tc.init {
				t.Fatalf("applied=%+v, want %+v", store.applied, tc.init)
			}
			// 再次调用应为幂等 no-op
			if err := g.RestoreOnStop(context.Background()); err != nil {
				t.Fatalf("idempotent RestoreOnStop: %v", err)
			}
			if len(store.applied) != 1 {
				t.Fatalf("expected no duplicate Apply, got %d", len(store.applied))
			}
		})
	}
}

func TestDarwinNetworkSwitchRestoresBothAndSkipsUntouched(t *testing.T) {
	// 初始：默认路由 Wi-Fi（直连），Ethernet 配有企业代理 10.0.0.5:8080，Thunderbolt 未改写
	defaultIface := "en0"
	state := map[string]map[string]string{
		"Wi-Fi": {
			"web":    "Enabled: No\nServer: \nPort: 0\n",
			"secure": "Enabled: No\nServer: \nPort: 0\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
		"Ethernet": {
			"web":    "Enabled: Yes\nServer: 10.0.0.5\nPort: 8080\n",
			"secure": "Enabled: Yes\nServer: 10.0.0.5\nPort: 8080\n",
			"socks":  "Enabled: No\nServer: corp-socks.local\nPort: 1080\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
		"Thunderbolt Bridge": {
			"web":    "Enabled: No\nServer: \nPort: 0\n",
			"secure": "Enabled: No\nServer: \nPort: 0\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
	}

	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "route" {
				return "   route to: default\n  interface: " + defaultIface + "\n", nil
			}
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\nThunderbolt Bridge\n", nil
			case "-listallhardwareports":
				return "Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: Ethernet\nDevice: en1\n\nHardware Port: Thunderbolt Bridge\nDevice: bridge0\n", nil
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
	if err := g.BeforeStartWithTarget(context.Background(), true, "127.0.0.1", 12080); err != nil {
		t.Fatalf("BeforeStartWithTarget: %v", err)
	}
	// 运行中切换到 Ethernet，然后 sing-box 在 Stop 前先禁用了代理但仍残余 Server/Port 127.0.0.1:12080，最后又切回 Wi-Fi
	state["Ethernet"]["web"] = "Enabled: No\nServer: 127.0.0.1\nPort: 12080\n"
	defaultIface = "en0"

	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop: %v", err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"networksetup -setwebproxystate Wi-Fi off",
		"networksetup -setwebproxy Ethernet 10.0.0.5 8080",
		"networksetup -setwebproxystate Ethernet on",
		"networksetup -setsocksfirewallproxy Ethernet corp-socks.local 1080",
		"networksetup -setsocksfirewallproxystate Ethernet off",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "setwebproxystate Thunderbolt Bridge") || strings.Contains(joined, "setsocksfirewallproxystate Thunderbolt Bridge") {
		t.Errorf("must not write untouched Thunderbolt Bridge:\n%s", joined)
	}
}

func TestDarwinCaptureErrorAbortsAndLinuxStrictCapture(t *testing.T) {
	// macOS: 任一端点读取报错必须阻断 Capture，不能返回空快照
	errRunner := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "route" {
				return "interface: en0\n", nil
			}
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n", nil
			case "-getwebproxy":
				return "Enabled: No\nServer: \nPort: 0\n", nil
			case "-getsecurewebproxy":
				return "", errors.New("networksetup timeout")
			}
			return "", nil
		},
	}
	if err := NewGuard("darwin", errRunner).BeforeStart(context.Background(), true); err == nil {
		t.Fatal("expected error when darwin endpoint read fails")
	}

	// Linux: gsettings 子键失败必须报错阻断；mode=none / ProxyType=0 时也保留原保存子键
	linuxErrRunner := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "gsettings" && args[2] == "mode" {
				return "'manual'", nil
			}
			if name == "gsettings" {
				return "", errors.New("dbus timed out")
			}
			return "", exec.ErrNotFound
		},
	}
	if err := NewGuard("linux", linuxErrRunner).BeforeStart(context.Background(), true); err == nil {
		t.Fatal("expected error when linux gsettings child key read fails")
	}

	gnomeNone := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "gsettings" {
				if args[0] != "get" {
					return "", nil
				}
				vals := map[string]string{
					"org.gnome.system.proxy mode":         "'none'",
					"org.gnome.system.proxy.http enabled": "false",
					"org.gnome.system.proxy.http host":    "'corp.proxy.local'",
					"org.gnome.system.proxy.http port":    "8888",
				}
				return vals[args[1]+" "+args[2]], nil
			}
			if name == "kreadconfig6" && args[len(args)-2] == "--key" {
				if args[len(args)-1] == "ProxyType" {
					return "0", nil
				}
				if args[len(args)-1] == "httpProxy" {
					return "http://corp.proxy.local:8888", nil
				}
				return "", nil
			}
			if name == "kwriteconfig6" || name == "dbus-send" {
				return "", nil
			}
			return "", exec.ErrNotFound
		},
	}
	g := NewGuard("linux", gnomeNone)
	if err := g.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart(linux none): %v", err)
	}
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop(linux none): %v", err)
	}
	joined := strings.Join(gnomeNone.calls, "\n")
	for _, want := range []string{
		"gsettings set org.gnome.system.proxy.http host corp.proxy.local",
		"gsettings set org.gnome.system.proxy mode none",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key httpProxy http://corp.proxy.local:8888",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key ProxyType 0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
}

func TestDarwinNetworkSwitchWithPortChangeAndProbeRetry(t *testing.T) {
	// 1) Wi-Fi(12080) -> Ethernet(12080) -> 切回 Wi-Fi 后热重载改为 22080 -> Stop 两者都要恢复且不碰 Thunderbolt
	state := map[string]map[string]string{
		"Wi-Fi": {
			"web":    "Enabled: No\nServer: \nPort: 0\n",
			"secure": "Enabled: No\nServer: \nPort: 0\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
		"Ethernet": {
			"web":    "Enabled: Yes\nServer: 10.0.0.5\nPort: 8080\n",
			"secure": "Enabled: Yes\nServer: 10.0.0.5\nPort: 8080\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
		"Thunderbolt Bridge": {
			"web":    "Enabled: No\nServer: \nPort: 0\n",
			"secure": "Enabled: No\nServer: \nPort: 0\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
	}

	probeEthFail := false
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "route" {
				return "interface: en0\n", nil
			}
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\nThunderbolt Bridge\n", nil
			case "-listallhardwareports":
				return "Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: Ethernet\nDevice: en1\n\nHardware Port: Thunderbolt Bridge\nDevice: bridge0\n", nil
			case "-getwebproxy":
				if probeEthFail && args[1] == "Ethernet" {
					return "", errors.New("probe timeout")
				}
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
	if err := g.BeforeStartWithTarget(context.Background(), true, "127.0.0.1", 12080); err != nil {
		t.Fatalf("BeforeStartWithTarget #1: %v", err)
	}
	// 运行中曾切换并改写 Ethernet 为 12080，而后切回 Wi-Fi 并热重载修改 mixed-port 为 22080
	state["Ethernet"]["web"] = "Enabled: No\nServer: 127.0.0.1\nPort: 12080\n"
	if err := g.BeforeStartWithTarget(context.Background(), true, "127.0.0.1", 22080); err != nil {
		t.Fatalf("BeforeStartWithTarget #2: %v", err)
	}

	// 2) 首次恢复时若对 Ethernet 探测失败，RestoreOnStop 必须报错且保留快照待重试
	probeEthFail = true
	if err := g.RestoreOnStop(context.Background()); err == nil {
		t.Fatal("expected RestoreOnStop error when Ethernet target probe fails")
	}

	// 3) 恢复探测正常后重试 RestoreOnStop，Ethernet 与 Wi-Fi 都必须还原且不碰 Thunderbolt
	probeEthFail = false
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("retry RestoreOnStop: %v", err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"networksetup -setwebproxystate Wi-Fi off",
		"networksetup -setwebproxy Ethernet 10.0.0.5 8080",
		"networksetup -setwebproxystate Ethernet on",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "setwebproxystate Thunderbolt Bridge") {
		t.Errorf("must not touch Thunderbolt Bridge:\n%s", joined)
	}
}

func TestLinuxSudoUserWrapsCommandsAndBareRootFails(t *testing.T) {
	// root 且无 SUDO_USER：拒绝操作并给出明确错误，避免误操作 /root
	bareRoot := NewGuard("linux", &fakeRunner{})
	bareRoot.linuxUID = 0
	bareRoot.linuxSudoUser = ""
	if err := bareRoot.BeforeStart(context.Background(), true); err == nil {
		t.Fatal("expected error for root without SUDO_USER")
	}

	// root 且带 SUDO_USER：capture / restore 通过 su - <user> -c 执行且带空格/单引号键名正确转义
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "su" && len(args) == 4 && args[0] == "-" && args[1] == "alice" && args[2] == "-c" {
				cmdStr := args[3]
				switch {
				case strings.Contains(cmdStr, "'gsettings' 'get' 'org.gnome.system.proxy' 'mode'"):
					return "'manual'", nil
				case strings.Contains(cmdStr, "'gsettings' 'get'"):
					return "", nil
				case strings.Contains(cmdStr, "kreadconfig"):
					return "", exec.ErrNotFound
				}
			}
			return "", nil
		},
	}
	sudoGuard := NewGuard("linux", r)
	sudoGuard.linuxUID = 0
	sudoGuard.linuxSudoUser = "alice"
	if err := sudoGuard.BeforeStart(context.Background(), true); err != nil {
		t.Fatalf("BeforeStart(sudo alice): %v", err)
	}
	if err := sudoGuard.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("RestoreOnStop(sudo alice): %v", err)
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "su - alice -c 'gsettings' 'set' 'org.gnome.system.proxy' 'mode' 'manual'") {
		t.Fatalf("expected su wrapped gsettings restore, got:\n%s", joined)
	}
}

func TestDarwinPartialWriteFailureRetriesRememberedService(t *testing.T) {
	// 场景：Wi-Fi -> Ethernet -> Wi-Fi 后恢复时，第一次把 Ethernet 的地址写回并抹掉了 12080 特征，
	// 随后 -setsocksfirewallproxystate Ethernet off 报错。第二次重试时，Ethernet 即使已经没有 12080
	// 也必须因为 PendingServices 记忆而被重新完整恢复并最终成功关闭 SOCKS、清空快照。
	state := map[string]map[string]string{
		"Wi-Fi": {
			"web":    "Enabled: No\nServer: \nPort: 0\n",
			"secure": "Enabled: No\nServer: \nPort: 0\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
		"Ethernet": {
			"web":    "Enabled: Yes\nServer: 10.0.0.5\nPort: 8080\n",
			"secure": "Enabled: Yes\nServer: 10.0.0.5\nPort: 8080\n",
			"socks":  "Enabled: No\nServer: \nPort: 0\n",
			"auto":   "URL: (null)\nEnabled: No\n",
		},
	}

	failSocksOff := true
	socksOffCount := 0
	r := &fakeRunner{
		handler: func(name string, args []string) (string, error) {
			if name == "route" {
				return "interface: en0\n", nil
			}
			switch args[0] {
			case "-listallnetworkservices":
				return "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\nEthernet\n", nil
			case "-listallhardwareports":
				return "Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: Ethernet\nDevice: en1\n", nil
			case "-getwebproxy":
				return state[args[1]]["web"], nil
			case "-getsecurewebproxy":
				return state[args[1]]["secure"], nil
			case "-getsocksfirewallproxy":
				return state[args[1]]["socks"], nil
			case "-getautoproxyurl":
				return state[args[1]]["auto"], nil
			case "-setwebproxy":
				// 写回企业代理后，12080 特征已经被擦除
				state[args[1]]["web"] = "Enabled: No\nServer: " + args[2] + "\nPort: " + args[3] + "\n"
			case "-setsocksfirewallproxystate":
				if args[1] == "Ethernet" {
					socksOffCount++
					if failSocksOff {
						return "", errors.New("socks state locked")
					}
					state["Ethernet"]["socks"] = "Enabled: No\nServer: \nPort: 0\n"
				}
			}
			return "", nil
		},
	}

	g := NewGuard("darwin", r)
	if err := g.BeforeStartWithTarget(context.Background(), true, "127.0.0.1", 12080); err != nil {
		t.Fatalf("BeforeStartWithTarget: %v", err)
	}
	// 运行期间曾切换并接管 Ethernet，随后切回 Wi-Fi
	state["Ethernet"]["web"] = "Enabled: No\nServer: 127.0.0.1\nPort: 12080\n"

	if err := g.RestoreOnStop(context.Background()); err == nil {
		t.Fatal("expected first RestoreOnStop to fail on Ethernet socks state")
	}

	failSocksOff = false
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("retry RestoreOnStop: %v", err)
	}
	if socksOffCount != 2 {
		t.Fatalf("expected Ethernet socks off retried even after 12080 erased, got %d calls", socksOffCount)
	}
	// 快照已清空，第三次应为 no-op
	if err := g.RestoreOnStop(context.Background()); err != nil {
		t.Fatalf("idempotent RestoreOnStop: %v", err)
	}
	if socksOffCount != 2 {
		t.Fatalf("expected no duplicate socks off after snapshot cleared, got %d", socksOffCount)
	}
}
