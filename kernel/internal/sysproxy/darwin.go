package sysproxy

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

type darwinEndpoint struct {
	Enabled bool
	Server  string
	Port    string
}

type darwinAutoProxy struct {
	Enabled bool
	URL     string
}

type darwinServiceState struct {
	Name   string
	Web    darwinEndpoint
	Secure darwinEndpoint
	SOCKS  darwinEndpoint
	Auto   darwinAutoProxy
}

type darwinSnapshot struct {
	InitialDefault  string
	Services        []darwinServiceState
	PendingServices map[string]bool
}

type darwinDriver struct {
	r Runner
}

func (d darwinDriver) Capture(ctx context.Context) (*Snapshot, error) {
	raw, err := d.r.Run(ctx, "networksetup", "-listallnetworkservices")
	if err != nil {
		return nil, fmt.Errorf("sysproxy darwin list services: %w", err)
	}
	var enabledServices []string
	for _, line := range cleanLines(raw) {
		// networksetup 首行说明带星号，以及以 "*" 开头的已禁用服务一律跳过
		if strings.HasPrefix(line, "An asterisk (") || strings.HasPrefix(line, "*") {
			continue
		}
		enabledServices = append(enabledServices, line)
	}

	initDefault := d.defaultRouteService(ctx)
	// 快照所有已启用服务，防止运行期间切网后新切换的服务原配置丢失；任何查询失败均阻断接管
	var services []darwinServiceState
	for _, line := range enabledServices {
		webRaw, err := d.r.Run(ctx, "networksetup", "-getwebproxy", line)
		if err != nil {
			return nil, fmt.Errorf("sysproxy darwin webproxy(%s): %w", line, err)
		}
		secRaw, err := d.r.Run(ctx, "networksetup", "-getsecurewebproxy", line)
		if err != nil {
			return nil, fmt.Errorf("sysproxy darwin securewebproxy(%s): %w", line, err)
		}
		socksRaw, err := d.r.Run(ctx, "networksetup", "-getsocksfirewallproxy", line)
		if err != nil {
			return nil, fmt.Errorf("sysproxy darwin socksproxy(%s): %w", line, err)
		}
		autoRaw, err := d.r.Run(ctx, "networksetup", "-getautoproxyurl", line)
		if err != nil {
			return nil, fmt.Errorf("sysproxy darwin autoproxy(%s): %w", line, err)
		}

		services = append(services, darwinServiceState{
			Name:   line,
			Web:    parseDarwinEndpoint(webRaw),
			Secure: parseDarwinEndpoint(secRaw),
			SOCKS:  parseDarwinEndpoint(socksRaw),
			Auto:   parseDarwinAuto(autoRaw),
		})
	}
	return &Snapshot{
		GOOS: "darwin",
		Darwin: &darwinSnapshot{
			InitialDefault:  initDefault,
			Services:        services,
			PendingServices: make(map[string]bool),
		},
	}, nil
}

func (d darwinDriver) defaultRouteService(ctx context.Context) string {
	routeOut, err := d.r.Run(ctx, "route", "-n", "get", "default")
	if err != nil {
		return ""
	}
	var iface string
	for _, line := range cleanLines(routeOut) {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(k) == "interface" {
			iface = strings.TrimSpace(v)
			break
		}
	}
	if iface == "" {
		return ""
	}
	portsOut, err := d.r.Run(ctx, "networksetup", "-listallhardwareports")
	if err != nil {
		return ""
	}
	var curPort string
	for _, line := range cleanLines(portsOut) {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "Hardware Port":
			curPort = val
		case "Device":
			if val == iface && curPort != "" {
				return curPort
			}
			curPort = ""
		}
	}
	return ""
}

func (d darwinDriver) Restore(ctx context.Context, s *Snapshot) error {
	if s.Darwin == nil {
		return nil
	}
	if s.Darwin.PendingServices == nil {
		s.Darwin.PendingServices = make(map[string]bool)
	}
	curDefault := d.defaultRouteService(ctx)
	noHint := s.Darwin.InitialDefault == "" && curDefault == "" && len(s.Targets) == 0
	var errs []error
	for _, svc := range s.Darwin.Services {
		touched := s.Darwin.PendingServices[svc.Name] ||
			noHint ||
			svc.Name == s.Darwin.InitialDefault ||
			(curDefault != "" && svc.Name == curDefault)
		if !touched && len(s.Targets) > 0 {
			matched, err := d.serviceMatchesTarget(ctx, svc.Name, s.Targets)
			if err != nil {
				// 探测读取失败时拒绝清空快照，确保调用方保留重试恢复机会
				errs = append(errs, err)
				continue
			}
			touched = matched
		}
		if !touched {
			continue
		}
		// 一旦判定服务被接管，记住该服务直到全部端点写回成功，避免部分写回抹去目标特征后重试漏还。
		s.Darwin.PendingServices[svc.Name] = true
		var svcErrs []error
		svcErrs = append(svcErrs, d.restoreEndpoint(ctx, svc.Name, "-setwebproxy", "-setwebproxystate", svc.Web))
		svcErrs = append(svcErrs, d.restoreEndpoint(ctx, svc.Name, "-setsecurewebproxy", "-setsecurewebproxystate", svc.Secure))
		svcErrs = append(svcErrs, d.restoreEndpoint(ctx, svc.Name, "-setsocksfirewallproxy", "-setsocksfirewallproxystate", svc.SOCKS))
		if svc.Auto.URL != "" {
			if _, err := d.r.Run(ctx, "networksetup", "-setautoproxyurl", svc.Name, svc.Auto.URL); err != nil {
				svcErrs = append(svcErrs, err)
			} else {
				state := "off"
				if svc.Auto.Enabled {
					state = "on"
				}
				if _, err := d.r.Run(ctx, "networksetup", "-setautoproxystate", svc.Name, state); err != nil {
					svcErrs = append(svcErrs, err)
				}
			}
		} else if svc.Auto.Enabled {
			if _, err := d.r.Run(ctx, "networksetup", "-setautoproxystate", svc.Name, "on"); err != nil {
				svcErrs = append(svcErrs, err)
			}
		}
		if svcErr := joinErrors(svcErrs); svcErr != nil {
			errs = append(errs, svcErr)
		} else {
			delete(s.Darwin.PendingServices, svc.Name)
		}
	}
	return joinErrors(errs)
}

func (d darwinDriver) serviceMatchesTarget(ctx context.Context, svcName string, targets []ProxyTarget) (bool, error) {
	if len(targets) == 0 {
		return false, nil
	}
	for _, cmd := range []string{"-getwebproxy", "-getsecurewebproxy", "-getsocksfirewallproxy"} {
		raw, err := d.r.Run(ctx, "networksetup", cmd, svcName)
		if err != nil {
			return false, fmt.Errorf("sysproxy darwin probe %s(%s): %w", cmd, svcName, err)
		}
		ep := parseDarwinEndpoint(raw)
		for _, t := range targets {
			if t.Port > 0 && ep.Port == strconv.Itoa(t.Port) && isSelfProxyHost(ep.Server, t.Host) {
				return true, nil
			}
		}
	}
	return false, nil
}

func isSelfProxyHost(server, targetHost string) bool {
	s := strings.TrimSpace(server)
	if s == "" {
		return false
	}
	if targetHost != "" && strings.EqualFold(s, targetHost) {
		return true
	}
	return s == "127.0.0.1" || s == "::1" || strings.EqualFold(s, "localhost")
}

func (d darwinDriver) restoreEndpoint(ctx context.Context, svc, setCmd, stateCmd string, ep darwinEndpoint) error {
	// 即使原代理处于关闭状态，只要原先填过地址和端口也要一并写回，避免停用预设里的地址被覆盖丢失。
	if ep.Server != "" && validPort(ep.Port) {
		if _, err := d.r.Run(ctx, "networksetup", setCmd, svc, ep.Server, ep.Port); err != nil {
			return err
		}
	}
	state := "off"
	if ep.Enabled && ep.Server != "" && validPort(ep.Port) {
		state = "on"
	}
	if _, err := d.r.Run(ctx, "networksetup", stateCmd, svc, state); err != nil {
		return err
	}
	return nil
}

func validPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n > 0 && n <= 65535
}

func parseDarwinEndpoint(raw string) darwinEndpoint {
	var ep darwinEndpoint
	for _, line := range cleanLines(raw) {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "Enabled":
			ep.Enabled = strings.EqualFold(val, "Yes")
		case "Server":
			if val != "(null)" {
				ep.Server = val
			}
		case "Port":
			ep.Port = val
		}
	}
	return ep
}

func parseDarwinAuto(raw string) darwinAutoProxy {
	var auto darwinAutoProxy
	for _, line := range cleanLines(raw) {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "Enabled":
			auto.Enabled = strings.EqualFold(val, "Yes")
		case "URL":
			if val != "(null)" {
				auto.URL = val
			}
		}
	}
	return auto
}
