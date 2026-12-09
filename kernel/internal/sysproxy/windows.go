package sysproxy

import (
	"context"
	"fmt"
	"strings"
)

const winRegKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`

type windowsSnapshot struct {
	ProxyEnable      string
	HasProxyServer   bool
	ProxyServer      string
	HasProxyOverride bool
	ProxyOverride    string
	HasAutoConfigURL bool
	AutoConfigURL    string
}

type windowsDriver struct {
	r Runner
}

func (d windowsDriver) Capture(ctx context.Context) (*Snapshot, error) {
	raw, err := d.r.Run(ctx, "reg", "query", winRegKey)
	if err != nil {
		return nil, fmt.Errorf("sysproxy windows query registry: %w", err)
	}
	snap := windowsSnapshot{ProxyEnable: "0x0"}
	for _, line := range cleanLines(raw) {
		name, _, val, ok := parseRegLine(line)
		if !ok {
			continue
		}
		switch name {
		case "ProxyEnable":
			snap.ProxyEnable = val
		case "ProxyServer":
			snap.HasProxyServer = true
			snap.ProxyServer = val
		case "ProxyOverride":
			snap.HasProxyOverride = true
			snap.ProxyOverride = val
		case "AutoConfigURL":
			snap.HasAutoConfigURL = true
			snap.AutoConfigURL = val
		}
	}
	return &Snapshot{GOOS: "windows", Windows: &snap}, nil
}

func (d windowsDriver) Restore(ctx context.Context, s *Snapshot) error {
	if s.Windows == nil {
		return nil
	}
	w := s.Windows
	var errs []error

	enableData := "0"
	if w.ProxyEnable == "0x1" || w.ProxyEnable == "1" {
		enableData = "1"
	}
	if _, err := d.r.Run(ctx, "reg", "add", winRegKey, "/v", "ProxyEnable", "/t", "REG_DWORD", "/d", enableData, "/f"); err != nil {
		errs = append(errs, err)
	}

	restoreStringVal := func(name string, exists bool, val string) {
		if exists {
			if _, err := d.r.Run(ctx, "reg", "add", winRegKey, "/v", name, "/t", "REG_SZ", "/d", val, "/f"); err != nil {
				errs = append(errs, err)
			}
			return
		}
		// 原来不存在的键尝试删除；若原本就不存在则返回非 0 不作为错误阻断其他字段恢复
		_, _ = d.r.Run(ctx, "reg", "delete", winRegKey, "/v", name, "/f")
	}

	restoreStringVal("ProxyServer", w.HasProxyServer, w.ProxyServer)
	restoreStringVal("ProxyOverride", w.HasProxyOverride, w.ProxyOverride)
	restoreStringVal("AutoConfigURL", w.HasAutoConfigURL, w.AutoConfigURL)
	notifyWindowsProxyChanged()
	return joinErrors(errs)
}

func parseRegLine(line string) (name, regType, val string, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "REG_") {
		return "", "", "", false
	}
	name = fields[0]
	regType = fields[1]
	// 值可能带空格：定位 regType 结束后的原始子串保留原样
	idx := strings.Index(line, regType)
	val = strings.TrimSpace(line[idx+len(regType):])
	return name, regType, val, true
}
