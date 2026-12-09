package build

import (
	"github.com/luuuuke88/clashmiao/kernel/internal/build/cfg"
	"github.com/luuuuke88/clashmiao/kernel/internal/options"
)

// buildLog：桌面端传入 boxLogPath 时同步落盘到 box.log，其余走命令服务器环形缓冲。
func buildLog(o *options.Options, env Env) *cfg.Log {
	return &cfg.Log{Level: o.LogLevel, Timestamp: true, Output: env.LogOutput}
}
