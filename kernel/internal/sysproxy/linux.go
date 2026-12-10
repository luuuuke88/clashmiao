package sysproxy

import (
	"context"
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
	r Runner
}

func (d linuxDriver) Capture(ctx context.Context) (*Snapshot, error) {
	var snap linuxSnapshot
	if mode, err := d.gsettingsGet(ctx, "org.gnome.system.proxy", "mode"); err == nil {
		snap.Gnome.Available = true
		snap.Gnome.Mode = mode
		snap.Gnome.UseSameProxy, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy", "use-same-proxy")
		snap.Gnome.Autoconfig, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy", "autoconfig-url")
		snap.Gnome.HTTPEnabled, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.http", "enabled")
		snap.Gnome.HTTPHost, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.http", "host")
		snap.Gnome.HTTPPort, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.http", "port")
		snap.Gnome.HTTPSHost, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.https", "host")
		snap.Gnome.HTTPSPort, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.https", "port")
		snap.Gnome.SOCKSHost, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.socks", "host")
		snap.Gnome.SOCKSPort, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.socks", "port")
		snap.Gnome.FTPHost, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.ftp", "host")
		snap.Gnome.FTPPort, _ = d.gsettingsGet(ctx, "org.gnome.system.proxy.ftp", "port")
	}

	for _, pair := range [][2]string{
		{"kreadconfig6", "kwriteconfig6"},
		{"kreadconfig5", "kwriteconfig5"},
	} {
		readCmd, writeCmd := pair[0], pair[1]
		pt, err := d.kdeGet(ctx, readCmd, "ProxyType")
		if err != nil {
			continue
		}
		snap.KDE.Available = true
		snap.KDE.WriteCmd = writeCmd
		snap.KDE.ProxyType = pt
		snap.KDE.HTTPProxy, _ = d.kdeGet(ctx, readCmd, "httpProxy")
		snap.KDE.HTTPSProxy, _ = d.kdeGet(ctx, readCmd, "httpsProxy")
		snap.KDE.SOCKSProxy, _ = d.kdeGet(ctx, readCmd, "socksProxy")
		snap.KDE.FTPProxy, _ = d.kdeGet(ctx, readCmd, "ftpProxy")
		snap.KDE.ConfigPAC, _ = d.kdeGet(ctx, readCmd, "Proxy Config Script")
		snap.KDE.Authmode, _ = d.kdeGet(ctx, readCmd, "Authmode")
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
		mode := trimGSetting(g.Mode)
		if mode == "" || mode == "none" {
			if _, err := d.r.Run(ctx, "gsettings", "set", "org.gnome.system.proxy.http", "enabled", "false"); err != nil {
				errs = append(errs, err)
			}
			if _, err := d.r.Run(ctx, "gsettings", "set", "org.gnome.system.proxy", "mode", "none"); err != nil {
				errs = append(errs, err)
			}
		} else {
			if g.HTTPHost != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.http", "host", g.HTTPHost))
			}
			if g.HTTPPort != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.http", "port", g.HTTPPort))
			}
			if g.HTTPEnabled != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.http", "enabled", g.HTTPEnabled))
			}
			if g.HTTPSHost != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.https", "host", g.HTTPSHost))
			}
			if g.HTTPSPort != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.https", "port", g.HTTPSPort))
			}
			if g.SOCKSHost != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.socks", "host", g.SOCKSHost))
			}
			if g.SOCKSPort != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.socks", "port", g.SOCKSPort))
			}
			if g.FTPHost != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.ftp", "host", g.FTPHost))
			}
			if g.FTPPort != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy.ftp", "port", g.FTPPort))
			}
			if g.Autoconfig != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy", "autoconfig-url", g.Autoconfig))
			}
			if g.UseSameProxy != "" {
				errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy", "use-same-proxy", g.UseSameProxy))
			}
			errs = append(errs, d.gsettingsSet(ctx, "org.gnome.system.proxy", "mode", g.Mode))
		}
	}

	k := s.Linux.KDE
	if k.Available && k.WriteCmd != "" {
		pt := strings.TrimSpace(k.ProxyType)
		if pt == "" || pt == "0" {
			errs = append(errs, d.kdeSet(ctx, k.WriteCmd, "ProxyType", "0"))
		} else {
			// 原为空的键也要显式写空覆盖，清除 sing-box 运行期间补写的 HTTPS/SOCKS/FTP 本地端口。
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
		}
		if _, err := d.r.Run(ctx, "dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:''"); err != nil {
			errs = append(errs, err)
		}
	}
	return joinErrors(errs)
}

func (d linuxDriver) gsettingsGet(ctx context.Context, schema, key string) (string, error) {
	out, err := d.r.Run(ctx, "gsettings", "get", schema, key)
	return strings.TrimSpace(out), err
}

func (d linuxDriver) gsettingsSet(ctx context.Context, schema, key, val string) error {
	_, err := d.r.Run(ctx, "gsettings", "set", schema, key, trimGSetting(val))
	return err
}

func trimGSetting(s string) string {
	return strings.Trim(strings.TrimSpace(s), "'")
}

func (d linuxDriver) kdeGet(ctx context.Context, cmd, key string) (string, error) {
	out, err := d.r.Run(ctx, cmd, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key)
	return strings.TrimSpace(out), err
}

func (d linuxDriver) kdeSet(ctx context.Context, cmd, key, val string) error {
	_, err := d.r.Run(ctx, cmd, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key, val)
	return err
}
