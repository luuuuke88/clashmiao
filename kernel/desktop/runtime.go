package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/luuuuke88/clashmiao/kernel/internal/build"
	"github.com/luuuuke88/clashmiao/kernel/internal/options"
	"github.com/luuuuke88/clashmiao/kernel/internal/subscription"
	"github.com/luuuuke88/clashmiao/kernel/internal/sysproxy"
	"github.com/luuuuke88/clashmiao/kernel/internal/warp"
	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/experimental/locale"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing/service/filemanager"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"

	box "github.com/sagernet/sing-box"
)

const (
	cmdStats  = 1
	cmdGroups = 5
)

type postFunc func(port int64, msg string)

type desktopHandler struct{}

func (desktopHandler) WriteDebugMessage(string) {}
func (desktopHandler) ConnectSSHAgent() (int32, error) {
	return -1, errors.New("desktop: ssh agent not implemented")
}

type desktopStatsWire struct {
	ConnectionsIn  int32 `json:"connections-in"`
	ConnectionsOut int32 `json:"connections-out"`
	Uplink         int64 `json:"uplink"`
	Downlink       int64 `json:"downlink"`
	UplinkTotal    int64 `json:"uplink-total"`
	DownlinkTotal  int64 `json:"downlink-total"`
}

type desktopGroupWire struct {
	Tag      string            `json:"tag"`
	Type     string            `json:"type"`
	Selected string            `json:"selected"`
	Items    []desktopItemWire `json:"items"`
}

type desktopItemWire struct {
	Tag          string `json:"tag"`
	Type         string `json:"type"`
	URLTestDelay int32  `json:"url-test-delay"`
	IsSelected   bool   `json:"isSelected"`
}

// desktopRuntime 持有桌面端进程内 sing-box 服务生命周期、构建选项、系统代理守卫及流订阅。
type desktopRuntime struct {
	goos       string
	proxyGuard *sysproxy.Guard
	post       postFunc
	warpClient *http.Client

	opMu sync.Mutex // 串行化 Start / Stop / Restart，避免并发启停交错

	mu         sync.Mutex
	workingDir string
	tempDir    string
	statusPort int64
	groupsPort int64
	debug      bool
	opts       *options.Options

	svc      *daemon.StartedService
	streams  map[int32]context.CancelFunc
	streamWG sync.WaitGroup
}

func newDesktopRuntime(goos string, runner sysproxy.Runner, post postFunc) *desktopRuntime {
	if post == nil {
		post = func(int64, string) {}
	}
	return &desktopRuntime{
		goos:       goos,
		proxyGuard: sysproxy.NewGuard(goos, runner),
		post:       post,
		warpClient: &http.Client{Timeout: 45 * time.Second},
		opts:       options.Default(),
		streams:    make(map[int32]context.CancelFunc),
	}
}

func localeCtx() context.Context {
	ctx, _ := locale.ContextWithLocale(context.Background(), locale.Current().Locale)
	return ctx
}

func baseServiceContext(workingDir, tempDir string) context.Context {
	ctx := localeCtx()
	if workingDir != "" || tempDir != "" {
		ctx = filemanager.WithDefault(ctx, workingDir, tempDir, os.Getuid(), os.Getgid())
	}
	return box.Context(
		ctx,
		include.InboundRegistry(),
		include.OutboundRegistry(),
		include.EndpointRegistry(),
		include.DNSTransportRegistry(),
		include.ServiceRegistry(),
		include.CertificateProviderRegistry(),
	)
}

func (r *desktopRuntime) pushStatus(status string) {
	r.mu.Lock()
	port := r.statusPort
	r.mu.Unlock()
	if port <= 0 {
		return
	}
	payload, _ := json.Marshal(struct {
		Status string `json:"status"`
	}{Status: status})
	r.post(port, string(payload))
}

func (r *desktopRuntime) Setup(baseDir, workingDir, tempDir string, statusPort int64, debug bool) error {
	for _, dir := range []string{baseDir, workingDir, tempDir} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("setup mkdir %s: %w", dir, err)
		}
	}
	r.mu.Lock()
	r.workingDir = workingDir
	r.tempDir = tempDir
	r.statusPort = statusPort
	r.debug = debug
	if r.opts == nil {
		r.opts = options.Default()
	}
	r.mu.Unlock()
	return nil
}

func (r *desktopRuntime) ChangeConfigOptions(optionsJSON string) error {
	o, _, err := options.Decode([]byte(optionsJSON))
	if err != nil {
		return err
	}
	if err := o.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	r.opts = o
	r.mu.Unlock()
	return nil
}

// Parse 与 Android/iOS 约定一致：第一参为输出路径，第二参为输入订阅/配置路径。
func (r *desktopRuntime) Parse(outPath, inPath string, debug bool) error {
	return subscription.ParseFile(outPath, inPath, debug)
}

const maxDesktopLogBytes = 2 * 1024 * 1024

func (r *desktopRuntime) logFilePath(workingDir string) string {
	if workingDir == "" {
		return ""
	}
	// 只写入 ClashMiao 专属日志子目录，绝不触碰用户 Documents 根目录下的同名文件。
	return filepath.Join(workingDir, "clashmiao-logs", "box.log")
}

func (r *desktopRuntime) prepareLogPath(workingDir string, truncate bool) string {
	logPath := r.logFilePath(workingDir)
	if logPath == "" {
		return ""
	}
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	if truncate {
		truncateOversizedLog(logPath)
	}
	return logPath
}

func truncateOversizedLog(logPath string) {
	if logPath == "" {
		return
	}
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > maxDesktopLogBytes {
		_ = os.Truncate(logPath, 0)
	}
}

func (r *desktopRuntime) buildRuntimeConfig(profilePath string) ([]byte, error) {
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		return nil, fmt.Errorf("%s read profile: %w", build.PrefixBuildFailed, err)
	}
	r.mu.Lock()
	o := r.opts
	if o == nil {
		o = options.Default()
	}
	dir := r.workingDir
	r.mu.Unlock()

	logPath := r.prepareLogPath(dir, false)
	out, _, err := build.BuildJSON(raw, o, build.DesktopEnv(r.goos, logPath))
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *desktopRuntime) GenerateConfig(profilePath string) (string, error) {
	out, err := r.buildRuntimeConfig(profilePath)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (r *desktopRuntime) GenerateWarpConfig(licenseKey, accountID, accessToken string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return warp.Generate(ctx, r.warpClient, licenseKey, accountID, accessToken)
}

func (r *desktopRuntime) Start(configPath string, disableMemoryLimit bool) error {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	if r.svc != nil {
		r.mu.Unlock()
		return errors.New("instance not stopped")
	}
	workingDir, tempDir, debug := r.workingDir, r.tempDir, r.debug
	r.mu.Unlock()

	r.pushStatus("Starting")

	built, err := r.buildRuntimeConfig(configPath)
	if err != nil {
		r.pushStatus("Stopped")
		return err
	}

	hasSysProxy, proxyHost, proxyPort := sysproxy.SystemProxyTarget(string(built))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err = r.proxyGuard.BeforeStartWithTarget(ctx, hasSysProxy, proxyHost, proxyPort)
	cancel()
	if err != nil {
		r.pushStatus("Stopped")
		return fmt.Errorf("capture sysproxy before start: %w", err)
	}

	_ = r.prepareLogPath(workingDir, true)

	svc := daemon.NewStartedService(daemon.ServiceOptions{
		Context:           baseServiceContext(workingDir, tempDir),
		Handler:           desktopHandler{},
		Debug:             debug,
		LogMaxLines:       1000,
		OOMKillerDisabled: disableMemoryLimit,
	})

	if err := svc.StartOrReloadService(localeCtx(), string(built), nil); err != nil {
		_ = svc.CloseService()
		svc.Close()
		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		restoreErr := r.proxyGuard.RestoreOnStop(rctx)
		rcancel()
		r.pushStatus("Stopped")
		if restoreErr != nil {
			return fmt.Errorf("%w; restore sysproxy: %w", err, restoreErr)
		}
		return err
	}

	r.mu.Lock()
	r.svc = svc
	r.mu.Unlock()
	r.pushStatus("Started")
	return nil
}

func (r *desktopRuntime) Stop() error {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	return r.stopLocked()
}

func (r *desktopRuntime) stopLocked() error {
	svc := r.detachServiceAndStopStreams()
	if svc == nil {
		// 服务已停或未完整启动时，仍尝试幂等恢复可能残留的系统代理快照。
		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		restoreErr := r.proxyGuard.RestoreOnStop(rctx)
		rcancel()
		r.pushStatus("Stopped")
		return restoreErr
	}

	r.pushStatus("Stopping")
	closeErr := svc.CloseService()
	svc.Close()

	rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
	restoreErr := r.proxyGuard.RestoreOnStop(rctx)
	rcancel()

	r.pushStatus("Stopped")
	return errors.Join(closeErr, restoreErr)
}

func (r *desktopRuntime) Restart(configPath string, disableMemoryLimit bool) error {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	svc := r.svc
	r.mu.Unlock()
	if svc == nil {
		// 尚未启动时走标准 Start
		r.opMu.Unlock()
		err := r.Start(configPath, disableMemoryLimit)
		r.opMu.Lock()
		return err
	}

	built, err := r.buildRuntimeConfig(configPath)
	if err != nil {
		return err
	}

	hasSysProxy, proxyHost, proxyPort := sysproxy.SystemProxyTarget(string(built))
	if hasSysProxy {
		// BeforeStartWithTarget 在已有快照时会保持初始代理并同步新接管目标端口
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = r.proxyGuard.BeforeStartWithTarget(ctx, true, proxyHost, proxyPort)
		cancel()
		if err != nil {
			return fmt.Errorf("capture sysproxy before restart: %w", err)
		}
	}

	r.pushStatus("Starting")
	if err := svc.StartOrReloadService(localeCtx(), string(built), nil); err != nil {
		// 先原子摘除 r.svc 与 streamWG，再取消并等待旧流退出，避免并发 StartCommandClient 死锁
		detached := r.detachServiceAndStopStreams()
		if detached != nil {
			_ = detached.CloseService()
			detached.Close()
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		restoreErr := r.proxyGuard.RestoreOnStop(rctx)
		rcancel()
		r.pushStatus("Stopped")
		if restoreErr != nil {
			return fmt.Errorf("%w; restore sysproxy: %w", err, restoreErr)
		}
		return err
	}
	var modeRestoreErr error
	if !hasSysProxy {
		// 热切至「仅线路」时立即归还原系统代理，失败需回传给调用方以保留告警与重试能力
		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		modeRestoreErr = r.proxyGuard.RestoreOnStop(rctx)
		rcancel()
	}
	r.pushStatus("Started")
	if modeRestoreErr != nil {
		return fmt.Errorf("restore sysproxy on mode switch: %w", modeRestoreErr)
	}
	return nil
}

func (r *desktopRuntime) SelectOutbound(groupTag, outboundTag string) error {
	r.mu.Lock()
	svc := r.svc
	groupsPort := r.groupsPort
	r.mu.Unlock()
	if svc == nil {
		return errors.New("service is not running")
	}
	if _, err := svc.SelectOutbound(context.Background(), &daemon.SelectOutboundRequest{
		GroupTag:    groupTag,
		OutboundTag: outboundTag,
	}); err != nil {
		return err
	}
	if groupsPort > 0 {
		// SelectOutbound 不会触发 urlTestObserver，手动补推一帧确保 UI 立即看到新选中节点
		oneCtx, oneCancel := context.WithCancel(context.Background())
		_ = svc.SubscribeGroups(&emptypb.Empty{}, &fnStreamServer[daemon.Groups]{
			ctx: oneCtx,
			send: func(gs *daemon.Groups) error {
				r.post(groupsPort, marshalGroups(gs))
				oneCancel()
				return nil
			},
		})
	}
	return nil
}

func (r *desktopRuntime) URLTest(groupTag string) error {
	r.mu.Lock()
	svc := r.svc
	r.mu.Unlock()
	if svc == nil {
		return errors.New("service is not running")
	}
	_, err := svc.URLTest(context.Background(), &daemon.URLTestRequest{
		OutboundTag: groupTag,
	})
	return err
}

func (r *desktopRuntime) StartCommandClient(command int32, port int64) error {
	if port <= 0 {
		return fmt.Errorf("invalid command port %d", port)
	}
	if command != cmdStats && command != cmdGroups {
		return fmt.Errorf("unsupported command %d", command)
	}

	r.mu.Lock()
	svc := r.svc
	if svc == nil {
		r.mu.Unlock()
		return errors.New("service is not running")
	}
	prevCancel, hasPrev := r.streams[command]
	ctx, cancel := context.WithCancel(context.Background())
	r.streams[command] = cancel
	if command == cmdGroups {
		r.groupsPort = port
	}
	// 在同一锁下原子替换取消句柄并增加计数，防止并发同 command 覆盖旧句柄导致 Wait 永久阻塞。
	r.streamWG.Add(1)
	r.mu.Unlock()
	if hasPrev && prevCancel != nil {
		prevCancel()
	}
	go func() {
		defer r.streamWG.Done()
		switch command {
		case cmdStats:
			_ = svc.SubscribeStatus(&daemon.SubscribeStatusRequest{Interval: int64(time.Second)}, &fnStreamServer[daemon.Status]{
				ctx: ctx,
				send: func(st *daemon.Status) error {
					raw, _ := json.Marshal(desktopStatsWire{
						ConnectionsIn:  st.ConnectionsIn,
						ConnectionsOut: st.ConnectionsOut,
						Uplink:         st.Uplink,
						Downlink:       st.Downlink,
						UplinkTotal:    st.UplinkTotal,
						DownlinkTotal:  st.DownlinkTotal,
					})
					r.post(port, string(raw))
					return nil
				},
			})
		case cmdGroups:
			_ = svc.SubscribeGroups(&emptypb.Empty{}, &fnStreamServer[daemon.Groups]{
				ctx: ctx,
				send: func(gs *daemon.Groups) error {
					r.post(port, marshalGroups(gs))
					return nil
				},
			})
		}
	}()
	return nil
}

func (r *desktopRuntime) StopCommandClient(command int32) {
	r.mu.Lock()
	cancel, ok := r.streams[command]
	if ok {
		delete(r.streams, command)
	}
	if command == cmdGroups {
		r.groupsPort = 0
	}
	r.mu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
}

func (r *desktopRuntime) detachServiceAndStopStreams() *daemon.StartedService {
	r.mu.Lock()
	svc := r.svc
	r.svc = nil
	cancels := make([]context.CancelFunc, 0, len(r.streams))
	for cmd, cancel := range r.streams {
		cancels = append(cancels, cancel)
		delete(r.streams, cmd)
	}
	r.groupsPort = 0
	r.mu.Unlock()
	for _, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
	}
	r.streamWG.Wait()
	return svc
}

func (r *desktopRuntime) CleanupOnExit() {
	_ = r.Stop()
}

func marshalGroups(gs *daemon.Groups) string {
	out := make([]desktopGroupWire, 0)
	if gs != nil {
		out = make([]desktopGroupWire, 0, len(gs.Group))
		for _, g := range gs.Group {
			gw := desktopGroupWire{
				Tag:      g.Tag,
				Type:     g.Type,
				Selected: g.Selected,
				Items:    make([]desktopItemWire, 0, len(g.Items)),
			}
			for _, it := range g.Items {
				gw.Items = append(gw.Items, desktopItemWire{
					Tag:          it.Tag,
					Type:         it.Type,
					URLTestDelay: it.UrlTestDelay,
					IsSelected:   it.Tag == g.Selected,
				})
			}
			out = append(out, gw)
		}
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

type fnStreamServer[T any] struct {
	grpc.ServerStream
	ctx  context.Context
	send func(*T) error
}

func (s *fnStreamServer[T]) Context() context.Context { return s.ctx }
func (s *fnStreamServer[T]) Send(m *T) error          { return s.send(m) }
