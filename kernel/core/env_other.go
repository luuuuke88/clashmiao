//go:build !ios && !android

package core

import (
	"runtime"

	"github.com/luuuuke88/clashmiao/kernel/internal/build"
)

// platformEnv 是 BuildConfig 用的构建环境：桌面与主机测试取 DesktopEnv。
func platformEnv() build.Env { return build.DesktopEnv(runtime.GOOS, boxLogPath()) }
