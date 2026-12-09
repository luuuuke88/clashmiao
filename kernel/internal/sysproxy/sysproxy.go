// Package sysproxy 负责在桌面端开启 set_system_proxy 前后保存并恢复操作系统代理设置。
//
// 上游 sing-box 在 Stop/Close 时会无条件清空系统代理（turning off/none），导致用户启动前原本已有的
// 代理或 PAC 在退出后丢失；本包在启动前捕获快照，并在 Stop / 重启清理 / 异常退出时幂等恢复。
package sysproxy

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"runtime"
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

// Snapshot 保存一次启动前捕获到的平台系统代理状态。
type Snapshot struct {
	GOOS    string
	Darwin  *darwinSnapshot
	Linux   *linuxSnapshot
	Windows *windowsSnapshot
}

type driver interface {
	Capture(ctx context.Context) (*Snapshot, error)
	Restore(ctx context.Context, s *Snapshot) error
}

// Guard 持有当前活跃会话的系统代理初始快照并保证并发安全与幂等恢复。
type Guard struct {
	goos   string
	runner Runner

	mu       sync.Mutex
	snapshot *Snapshot
}

// NewDefaultGuard 按当前运行平台构造默认 Guard。
func NewDefaultGuard() *Guard {
	return NewGuard(runtime.GOOS, osRunner{})
}

// NewGuard 使用指定平台名与命令执行器构造 Guard（主要供单元测试使用）。
func NewGuard(goos string, runner Runner) *Guard {
	if runner == nil {
		runner = osRunner{}
	}
	return &Guard{goos: goos, runner: runner}
}

// HasSetSystemProxy 检查运行配置 JSON 是否在任一 inbound 上开启了 set_system_proxy。
func HasSetSystemProxy(configJSON string) bool {
	var cfg struct {
		Inbounds []struct {
			SetSystemProxy bool `json:"set_system_proxy"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return false
	}
	for _, inb := range cfg.Inbounds {
		if inb.SetSystemProxy {
			return true
		}
	}
	return false
}

func (g *Guard) platformDriver() driver {
	switch g.goos {
	case "darwin":
		return darwinDriver{r: g.runner}
	case "linux":
		return linuxDriver{r: g.runner}
	case "windows":
		return windowsDriver{r: g.runner}
	default:
		return nil
	}
}

// BeforeStart 在启动开启了系统代理的服务前捕获初始状态。
// 若已有尚未恢复的初始快照（例如重启 Restart），保留最初快照防止把自设代理覆盖进去。
func (g *Guard) BeforeStart(ctx context.Context, setSystemProxy bool) error {
	if !setSystemProxy {
		return nil
	}
	drv := g.platformDriver()
	if drv == nil {
		return nil
	}
	g.mu.Lock()
	alreadyHas := g.snapshot != nil
	g.mu.Unlock()
	if alreadyHas {
		return nil
	}

	snap, err := drv.Capture(ctx)
	if err != nil {
		return err
	}

	g.mu.Lock()
	if g.snapshot == nil {
		g.snapshot = snap
	}
	g.mu.Unlock()
	return nil
}

// RestoreOnStop 在服务停止或异常退出清理时恢复启动前系统代理状态（幂等）。
func (g *Guard) RestoreOnStop(ctx context.Context) error {
	g.mu.Lock()
	snap := g.snapshot
	g.snapshot = nil
	g.mu.Unlock()

	if snap == nil {
		return nil
	}
	drv := g.platformDriver()
	if drv == nil {
		return nil
	}
	return drv.Restore(ctx, snap)
}

// DiscardSnapshot 放弃未使用的快照（例如 Start 尚未设置系统代理便已失败）。
func (g *Guard) DiscardSnapshot() {
	g.mu.Lock()
	g.snapshot = nil
	g.mu.Unlock()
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
