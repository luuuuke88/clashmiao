package sysproxy

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

type linuxGnomeState struct {
	Available    bool
	Mode         string
	UseSameProxy string
	Autoconfig   string
	HTTPEnabled  string
	HTTPHost     string
	HTTPPort     string
	HTTPSHost    string
	HTTPSPort    string
	SOCKSHost    string
	SOCKSPort    string
	FTPHost      string
	FTPPort      string
}

type linuxKDEState struct {
	Available  bool
	WriteCmd   string
	ProxyType  string
	HTTPProxy  string
	HTTPSProxy string
	SOCKSProxy string
	FTPProxy   string
	ConfigPAC  string
	Authmode   string
}

type linuxSnapshot struct {
	Gnome linuxGnomeState
	KDE   linuxKDEState
}

type linuxDriver struct {
	r        Runner
	uid      int
	sudoUser string
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func (d linuxDriver) runCmd(ctx context.Context, name string, args ...string) (string, error) {
	if d.uid != 0 {
		return d.r.Run(ctx, name, args...)
	}
	user := strings.TrimSpace(d.sudoUser)
	if user == "" {
		return "", errors.New("sysproxy linux: unable to access desktop proxy as root without SUDO_USER")
	}
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellSingleQuote(name))
	for _, a := range args {
		parts = append(parts, shellSingleQuote(a))
	}
	return d.r.Run(ctx, "su", "-", user, "-c", strings.Join(parts, " "))
}

func isLinuxBackendUnavailable(ctx context.Context, err error, out string) bool {
	if err == nil {
		return false
	}
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 127 {
		return true
	}
	msg := strings.ToLower(out + " " + err.Error())
	for _, marker := range []string{"executable file not found", "no such file", "no such schema", "command not found", "no gnome", "no kde"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func (d linuxDriver) Capture(ctx context.Context) (*Snapshot, error) {
	var snap linuxSnapshot
	if mode, err := d.gsettingsGet(ctx, "org.gnome.system.proxy", "mode"); err != nil {
		if !isLinuxBackendUnavailable(ctx, err, mode) {
			return nil, fmt.Errorf("sysproxy linux gnome mode: %w", err)
		}
	} else {
		snap.Gnome.Available = true
		snap.Gnome.Mode = mode
		readGnome := []struct {
			schema string
			key    string
			dst    *string
		}{
			{"org.gnome.system.proxy", "use-same-proxy", &snap.Gnome.UseSameProxy},
			{"org.gnome.system.proxy", "autoconfig-url", &snap.Gnome.Autoconfig},
			{"org.gnome.system.proxy.http", "enabled", &snap.Gnome.HTTPEnabled},
			{"org.gnome.system.proxy.http", "host", &snap.Gnome.HTTPHost},
			{"org.gnome.system.proxy.http", "port", &snap.Gnome.HTTPPort},
			{"org.gnome.system.proxy.https", "host", &snap.Gnome.HTTPSHost},
			{"org.gnome.system.proxy.https", "port", &snap.Gnome.HTTPSPort},
			{"org.gnome.system.proxy.socks", "host", &snap.Gnome.SOCKSHost},
			{"org.gnome.system.proxy.socks", "port", &snap.Gnome.SOCKSPort},
			{"org.gnome.system.proxy.ftp", "host", &snap.Gnome.FTPHost},
			{"org.gnome.system.proxy.ftp", "port", &snap.Gnome.FTPPort},
		}
		for _, item := range readGnome {
			val, rerr := d.gsettingsGet(ctx, item.schema, item.key)
			if rerr != nil {
				return nil, fmt.Errorf("sysproxy linux gnome %s.%s: %w", item.schema, item.key, rerr)
			}
			*item.dst = val
		}
	}

	for _, pair := range [][2]string{
		{"kreadconfig6", "kwriteconfig6"},
		{"kreadconfig5", "kwriteconfig5"},
	} {
		readCmd, writeCmd := pair[0], pair[1]
		pt, err := d.kdeGet(ctx, readCmd, "ProxyType")
		if err != nil {
			if !isLinuxBackendUnavailable(ctx, err, pt) {
				return nil, fmt.Errorf("sysproxy linux kde ProxyType(%s): %w", readCmd, err)
			}
			continue
		}
		snap.KDE.Available = true
		snap.KDE.WriteCmd = writeCmd
		snap.KDE.ProxyType = pt
		readKDE := []struct {
			key string
			dst *string
		}{
			{"httpProxy", &snap.KDE.HTTPProxy},
			{"httpsProxy", &snap.KDE.HTTPSProxy},
			{"socksProxy", &snap.KDE.SOCKSProxy},
			{"ftpProxy", &snap.KDE.FTPProxy},
			{"Proxy Config Script", &snap.KDE.ConfigPAC},
			{"Authmode", &snap.KDE.Authmode},
		}
		for _, item := range readKDE {
			val, rerr := d.kdeGet(ctx, readCmd, item.key)
			if rerr != nil {
				return nil, fmt.Errorf("sysproxy linux kde %s: %w", item.key, rerr)
			}
			*item.dst = val
		}
		break
	}

	return &Snapshot{GOOS: "linux", Linux: &snap}, nil
}

func (d linuxDriver) Restore(ctx context.Context, s *Snapshot) error {
	if s.Linux == nil {
		return nil
	}
	var errs []error
	g := s.Linux.Gnome
	if g.Available {
		// 即使原 mode 为 none，也先把原主机/端口/PAC 子键还原，避免之前保存的手动代理预设被留在 127.0.0.1。
		for _, kv := range [][3]string{
			{"org.gnome.system.proxy.http", "host", g.HTTPHost},
			{"org.gnome.system.proxy.http", "port", g.HTTPPort},
			{"org.gnome.system.proxy.http", "enabled", g.HTTPEnabled},
			{"org.gnome.system.proxy.https", "host", g.HTTPSHost},
			{"org.gnome.system.proxy.https", "port", g.HTTPSPort},
			{"org.gnome.system.proxy.socks", "host", g.SOCKSHost},
			{"org.gnome.system.proxy.socks", "port", g.SOCKSPort},
			{"org.gnome.system.proxy.ftp", "host", g.FTPHost},
			{"org.gnome.system.proxy.ftp", "port", g.FTPPort},
			{"org.gnome.system.proxy", "autoconfig-url", g.Autoconfig},
			{"org.gnome.system.proxy", "use-same-proxy", g.UseSameProxy},
		} {
			if kv[2] != "" {
				errs = append(errs, d.gsettingsSet(ctx, kv[0], kv[1], kv[2]))
			}
		}
		mode := trimGSetting(g.Mode)
		if mode == "" {
			mode = "none"
		}
		if mode == "none" && g.HTTPEnabled == "" {
			if _, err := d.runCmd(ctx, "gsettings", "set", "org.gnome.system.proxy.http", "enabled", "false"); err != nil {
				errs = append(errs, err)
			}
		}
		errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy", "mode", mode))
	}

	k := s.Linux.KDE
	if k.Available && k.WriteCmd != "" {
		pt := strings.TrimSpace(k.ProxyType)
		if pt == "" {
			pt = "0"
		}
		// 即使原 ProxyType 为 0 也要先把各子键还原，清除 sing-box 写入的本地地址。
		for _, kv := range [][2]string{
			{"httpProxy", k.HTTPProxy},
			{"httpsProxy", k.HTTPSProxy},
			{"socksProxy", k.SOCKSProxy},
			{"ftpProxy", k.FTPProxy},
			{"Proxy Config Script", k.ConfigPAC},
			{"Authmode", k.Authmode},
			{"ProxyType", pt},
		} {
			errs = append(errs, d.kdeSet(ctx, k.WriteCmd, kv[0], kv[1]))
		}
		if _, err := d.runCmd(ctx, "dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:''"); err != nil {
			errs = append(errs, err)
		}
	}
	return joinErrors(errs)
}

func (d linuxDriver) gsettingsGet(ctx context.Context, schema, key string) (string, error) {
	out, err := d.runCmd(ctx, "gsettings", "get", schema, key)
	return strings.TrimSpace(out), err
}

func (d linuxDriver) gsettingsSet(ctx context.Context, schema, key, val string) error {
	_, err := d.runCmd(ctx, "gsettings", "set", schema, key, trimGSetting(val))
	return err
}

func trimGSetting(s string) string {
	return strings.Trim(strings.TrimSpace(s), "'")
}

func (d linuxDriver) kdeGet(ctx context.Context, cmd, key string) (string, error) {
	out, err := d.runCmd(ctx, cmd, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key)
	return strings.TrimSpace(out), err
}

func (d linuxDriver) kdeSet(ctx context.Context, cmd, key, val string) error {
	_, err := d.runCmd(ctx, cmd, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key, val)
	return err
}
