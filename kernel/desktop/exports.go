package main

/*
#cgo CFLAGS: -Wall
#include <stdlib.h>
#include "dart_bridge.h"
*/
import "C"

import (
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/luuuuke88/clashmiao/kernel/internal/sysproxy"
)

var (
	rtOnce sync.Once
	rt     = newDesktopRuntime(runtime.GOOS, nil, func(port int64, msg string) {
		cstr := C.CString(msg)
		C.cm_dart_post_string(C.int64_t(port), cstr)
		C.free(unsafe.Pointer(cstr))
	})
)

func installSignalCleanup() {
	rtOnce.Do(func() {
		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		go func() {
			sig := <-sigCh
			rt.CleanupOnExit()
			// 恢复默认信号处理器并再次触发自身信号，保证父进程获得真实终止状态；Windows 下 Process.Signal 不可用则直接退出
			signal.Reset(sig)
			if p, err := os.FindProcess(os.Getpid()); err != nil || p.Signal(sig) != nil {
				os.Exit(130)
			}
		}()
	})
}

func errToCStr(err error) *C.char {
	if err == nil {
		return C.CString("")
	}
	return C.CString(err.Error())
}

//export setupOnce
func setupOnce(api unsafe.Pointer) {
	C.cm_dart_init_api_dl(api)
	installSignalCleanup()
}

//export setup
func setup(baseDir, workingDir, tempDir *C.char, statusPort C.longlong, debug C.uchar) *C.char {
	return errToCStr(rt.Setup(
		C.GoString(baseDir),
		C.GoString(workingDir),
		C.GoString(tempDir),
		int64(statusPort),
		debug != 0,
	))
}

//export changeConfigOptions
func changeConfigOptions(optionsJSON *C.char) *C.char {
	return errToCStr(rt.ChangeConfigOptions(C.GoString(optionsJSON)))
}

//export parse
func parse(outPath, inPath *C.char, debug C.uchar) *C.char {
	return errToCStr(rt.Parse(C.GoString(outPath), C.GoString(inPath), debug != 0))
}

//export generateConfig
func generateConfig(profilePath *C.char) *C.char {
	out, err := rt.GenerateConfig(C.GoString(profilePath))
	if err != nil {
		return C.CString("error: " + err.Error())
	}
	return C.CString(out)
}

//export generateWarpConfig
func generateWarpConfig(licenseKey, accountID, accessToken *C.char) *C.char {
	out, err := rt.GenerateWarpConfig(
		C.GoString(licenseKey),
		C.GoString(accountID),
		C.GoString(accessToken),
	)
	if err != nil {
		return C.CString("error: " + err.Error())
	}
	return C.CString(out)
}

//export start
func start(configPath *C.char, disableMemoryLimit C.uchar) *C.char {
	return errToCStr(rt.Start(C.GoString(configPath), disableMemoryLimit != 0))
}

//export stop
func stop() *C.char {
	return errToCStr(rt.Stop())
}

//export restart
func restart(configPath *C.char, disableMemoryLimit C.uchar) *C.char {
	return errToCStr(rt.Restart(C.GoString(configPath), disableMemoryLimit != 0))
}

//export selectOutbound
func selectOutbound(groupTag, outboundTag *C.char) *C.char {
	return errToCStr(rt.SelectOutbound(C.GoString(groupTag), C.GoString(outboundTag)))
}

//export urlTest
func urlTest(groupTag *C.char) *C.char {
	return errToCStr(rt.URLTest(C.GoString(groupTag)))
}

//export startCommandClient
func startCommandClient(command C.int, port C.longlong) *C.char {
	return errToCStr(rt.StartCommandClient(int32(command), int64(port)))
}

//export stopCommandClient
func stopCommandClient(command C.int) *C.char {
	rt.StopCommandClient(int32(command))
	return C.CString("")
}

//export freeString
func freeString(ptr *C.char) {
	if ptr != nil {
		C.free(unsafe.Pointer(ptr))
	}
}

// 编译 -buildmode=c-shared 时需要 main 函数入口。
func main() {}

var _ = sysproxy.HasSetSystemProxy
