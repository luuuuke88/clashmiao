// Package sysproxy 负责在桌面端开启 set_system_proxy 前后保存并恢复操作系统代理设置。
//
// 上游 sing-box 在 Stop/Close 时会无条件清空系统代理（turning off/none），导致用户启动前原本已有的
// 代理或 PAC 在退出后丢失；本包在启动前捕获快照，并在 Stop / 重启清理 / 异常退出时幂等恢复。
package sysproxy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// Runner 抽象外部系统命令执行，便于在不同操作系统下以统一方式进行纯单测。
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

type osRunner struct{}

func (osRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// ProxyTarget 表示本次会话曾经接管过的本地代理监听目标。
type ProxyTarget struct {
	Host string
	Port int
}

// Snapshot 保存一次启动前捕获到的平台系统代理状态。
type Snapshot struct {
	GOOS    string
	Targets []ProxyTarget
	Darwin  *darwinSnapshot
	Linux   *linuxSnapshot
	Windows *wininetState
}

type driver interface {
	Capture(ctx context.Context) (*Snapshot, error)
	Restore(ctx context.Context, s *Snapshot) error
}

// Guard 持有当前活跃会话的系统代理初始快照并保证并发安全与幂等恢复。
type Guard struct {
	goos          string
	runner        Runner
	wininet       wininetStore
	linuxUID      int
	linuxSudoUser string

	mu        sync.Mutex
	restoreMu sync.Mutex
	snapshot  *Snapshot
	targets   []ProxyTarget
}

// NewGuard 使用指定平台名与命令执行器构造 Guard。
func NewGuard(goos string, runner Runner) *Guard {
	if runner == nil {
		runner = osRunner{}
	}
	return &Guard{
		goos:          goos,
		runner:        runner,
		wininet:       osWininetStore{},
		linuxUID:      os.Getuid(),
		linuxSudoUser: os.Getenv("SUDO_USER"),
	}
}

// SystemProxyTarget 解析运行配置 JSON 中开启了 set_system_proxy 的入站监听地址和端口。
func SystemProxyTarget(configJSON string) (enabled bool, host string, port int) {
	var cfg struct {
		Inbounds []struct {
			Listen         string `json:"listen"`
			ListenPort     int    `json:"listen_port"`
			SetSystemProxy bool   `json:"set_system_proxy"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return false, "", 0
	}
	for _, inb := range cfg.Inbounds {
		if inb.SetSystemProxy {
			h := strings.TrimSpace(inb.Listen)
			if h == "" {
				h = "127.0.0.1"
			}
			return true, h, inb.ListenPort
		}
	}
	return false, "", 0
}

// HasSetSystemProxy 检查运行配置 JSON 是否在任一 inbound 上开启了 set_system_proxy。
func HasSetSystemProxy(configJSON string) bool {
	ok, _, _ := SystemProxyTarget(configJSON)
	return ok
}

func (g *Guard) platformDriver() driver {
	switch g.goos {
	case "darwin":
		return darwinDriver{r: g.runner}
	case "linux":
		return linuxDriver{r: g.runner, uid: g.linuxUID, sudoUser: g.linuxSudoUser}
	case "windows":
		return windowsDriver{store: g.wininet}
	default:
		return nil
	}
}

func appendProxyTarget(dst []ProxyTarget, host string, port int) []ProxyTarget {
	if port <= 0 {
		return dst
	}
	for _, existing := range dst {
		if existing.Host == host && existing.Port == port {
			return dst
		}
	}
	return append(dst, ProxyTarget{Host: host, Port: port})
}

// BeforeStart 在启动开启了系统代理的服务前捕获初始状态。
func (g *Guard) BeforeStart(ctx context.Context, setSystemProxy bool) error {
	return g.BeforeStartWithTarget(ctx, setSystemProxy, "", 0)
}

// BeforeStartWithTarget 捕获初始系统代理，并累计记录本次接管的本地代理目标（host/port），
// 供运行中发生网络切换或热重载改端口后识别曾被改写过的全部服务。
// 若已有尚未恢复的初始快照（例如重启 Restart），保留最初快照防止把自设代理覆盖进去。
func (g *Guard) BeforeStartWithTarget(ctx context.Context, setSystemProxy bool, host string, port int) error {
	if !setSystemProxy {
		return nil
	}
	drv := g.platformDriver()
	if drv == nil {
		return nil
	}
	g.mu.Lock()
	if g.snapshot != nil {
		g.targets = appendProxyTarget(g.targets, host, port)
		g.snapshot.Targets = appendProxyTarget(g.snapshot.Targets, host, port)
		g.mu.Unlock()
		return nil
	}
	g.mu.Unlock()

	snap, err := drv.Capture(ctx)
	if err != nil {
		return err
	}

	g.mu.Lock()
	g.targets = appendProxyTarget(g.targets, host, port)
	if g.snapshot == nil {
		for _, t := range g.targets {
			snap.Targets = appendProxyTarget(snap.Targets, t.Host, t.Port)
		}
		g.snapshot = snap
	} else {
		g.snapshot.Targets = appendProxyTarget(g.snapshot.Targets, host, port)
	}
	g.mu.Unlock()
	return nil
}

// RestoreOnStop 在服务停止或异常退出清理时恢复启动前系统代理状态（串行保护，且仅在成功恢复后清空快照）。
func (g *Guard) RestoreOnStop(ctx context.Context) error {
	g.restoreMu.Lock()
	defer g.restoreMu.Unlock()

	g.mu.Lock()
	snap := g.snapshot
	g.mu.Unlock()

	if snap == nil {
		return nil
	}
	drv := g.platformDriver()
	if drv == nil {
		g.mu.Lock()
		if g.snapshot == snap {
			g.snapshot = nil
			g.targets = nil
		}
		g.mu.Unlock()
		return nil
	}
	err := drv.Restore(ctx, snap)
	if err == nil {
		g.mu.Lock()
		if g.snapshot == snap {
			g.snapshot = nil
			g.targets = nil
		}
		g.mu.Unlock()
	}
	return err
}

func joinErrors(errs []error) error {
	return errors.Join(errs...)
}

func cleanLines(s string) []string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
