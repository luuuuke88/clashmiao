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
	Services []darwinServiceState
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
	enabledSet := make(map[string]bool)
	for _, line := range cleanLines(raw) {
		// networksetup 首行说明带星号，以及以 "*" 开头的已禁用服务一律跳过
		if strings.HasPrefix(line, "An asterisk (") || strings.HasPrefix(line, "*") {
			continue
		}
		enabledServices = append(enabledServices, line)
		enabledSet[line] = true
	}

	// 仅捕获默认路由绑定的网络服务（与 sing-box 实际改写范围一致），解析不到时回退全量服务
	targetServices := enabledServices
	if defSvc := d.defaultRouteService(ctx); defSvc != "" && enabledSet[defSvc] {
		targetServices = []string{defSvc}
	}

	var services []darwinServiceState
	for _, line := range targetServices {
		webRaw, err := d.r.Run(ctx, "networksetup", "-getwebproxy", line)
		if err != nil {
			continue
		}
		secRaw, err := d.r.Run(ctx, "networksetup", "-getsecurewebproxy", line)
		if err != nil {
			continue
		}
		socksRaw, err := d.r.Run(ctx, "networksetup", "-getsocksfirewallproxy", line)
		if err != nil {
			continue
		}
		autoRaw, _ := d.r.Run(ctx, "networksetup", "-getautoproxyurl", line)

		services = append(services, darwinServiceState{
			Name:   line,
			Web:    parseDarwinEndpoint(webRaw),
			Secure: parseDarwinEndpoint(secRaw),
			SOCKS:  parseDarwinEndpoint(socksRaw),
			Auto:   parseDarwinAuto(autoRaw),
		})
	}
	return &Snapshot{GOOS: "darwin", Darwin: &darwinSnapshot{Services: services}}, nil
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
	var errs []error
	for _, svc := range s.Darwin.Services {
		errs = append(errs, d.restoreEndpoint(ctx, svc.Name, "-setwebproxy", "-setwebproxystate", svc.Web))
		errs = append(errs, d.restoreEndpoint(ctx, svc.Name, "-setsecurewebproxy", "-setsecurewebproxystate", svc.Secure))
		errs = append(errs, d.restoreEndpoint(ctx, svc.Name, "-setsocksfirewallproxy", "-setsocksfirewallproxystate", svc.SOCKS))
		if svc.Auto.Enabled && svc.Auto.URL != "" {
			if _, err := d.r.Run(ctx, "networksetup", "-setautoproxyurl", svc.Name, svc.Auto.URL); err != nil {
				errs = append(errs, err)
			} else if _, err := d.r.Run(ctx, "networksetup", "-setautoproxystate", svc.Name, "on"); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return joinErrors(errs)
}

func (d darwinDriver) restoreEndpoint(ctx context.Context, svc, setCmd, stateCmd string, ep darwinEndpoint) error {
	if ep.Enabled && ep.Server != "" && validPort(ep.Port) {
		if _, err := d.r.Run(ctx, "networksetup", setCmd, svc, ep.Server, ep.Port); err != nil {
			return err
		}
		if _, err := d.r.Run(ctx, "networksetup", stateCmd, svc, "on"); err != nil {
			return err
		}
		return nil
	}
	if _, err := d.r.Run(ctx, "networksetup", stateCmd, svc, "off"); err != nil {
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
