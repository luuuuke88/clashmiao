//go:build !race

package build_test

import (
	"testing"

	"github.com/luuuuke88/clashmiao/kernel/internal/build/gate"
)

// 真 Start：Dart 产出的每一格适配副本都能真的起来、首帧有 select 组，Stop 干净。
// （上游 sing-box v1.14.8 的 dns.(*Client).Start 与 wireguard-go BindUpdate 异步 DNS 解析
// 在 amd64 -race 下存在偶发数据竞争，因此保留在 !race 文件中由 gotest.sh 第二遍真启动验证。）
func TestDartRuntimeConfigsRealStart(t *testing.T) {
	for _, p := range dartPairs {
		t.Run(p.profile+"×"+p.option, func(t *testing.T) {
			adapted := buildDartPair(t, p.profile, p.option)
			eng, _ := gate.NewEngine(t)
			if err := eng.Start(string(adapted)); err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer eng.Stop()
			if sel := gate.FirstGroups(t, eng).Find("select"); sel == nil {
				t.Fatal("首帧没有 select 组")
			}
		})
	}
}
