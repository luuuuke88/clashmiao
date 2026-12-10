//go:build windows

package sysproxy

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	internetOptionRefresh              = 37
	internetOptionSettingsChanged      = 39
	internetOptionPerConnectionOption  = 75
	internetOptionProxySettingsChanged = 95

	internetPerConnFlags         = 1
	internetPerConnProxyServer   = 2
	internetPerConnProxyBypass   = 3
	internetPerConnAutoconfigUrl = 4
)

var (
	modWininet            = windows.NewLazySystemDLL("wininet.dll")
	procInternetQueryOptW = modWininet.NewProc("InternetQueryOptionW")
	procInternetSetOptW   = modWininet.NewProc("InternetSetOptionW")

	modKernel32    = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalFree = modKernel32.NewProc("GlobalFree")
)

type internetPerConnOptionList struct {
	dwSize        uint32
	pszConnection uintptr
	dwOptionCount uint32
	dwOptionError uint32
	pOptions      uintptr
}

type internetPerConnOption struct {
	dwOption uint32
	value    uint64
}

type osWininetStore struct{}

func (osWininetStore) Query() (wininetState, error) {
	options := [4]internetPerConnOption{
		{dwOption: internetPerConnFlags},
		{dwOption: internetPerConnProxyServer},
		{dwOption: internetPerConnProxyBypass},
		{dwOption: internetPerConnAutoconfigUrl},
	}
	list := internetPerConnOptionList{
		dwSize:        uint32(unsafe.Sizeof(internetPerConnOptionList{})),
		dwOptionCount: uint32(len(options)),
		pOptions:      uintptr(unsafe.Pointer(&options[0])),
	}
	bufLen := list.dwSize
	r0, _, err := syscall.SyscallN(
		procInternetQueryOptW.Addr(),
		0,
		internetOptionPerConnectionOption,
		uintptr(unsafe.Pointer(&list)),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r0 != 1 {
		return wininetState{}, os.NewSyscallError("InternetQueryOptionW(PerConnectionOption)", err)
	}
	ptrs := [3]unsafe.Pointer{
		*(*unsafe.Pointer)(unsafe.Pointer(&options[1].value)),
		*(*unsafe.Pointer)(unsafe.Pointer(&options[2].value)),
		*(*unsafe.Pointer)(unsafe.Pointer(&options[3].value)),
	}
	defer func() {
		for _, p := range ptrs {
			if p != nil {
				_, _, _ = syscall.SyscallN(procGlobalFree.Addr(), uintptr(p))
			}
		}
	}()

	readStr := func(p unsafe.Pointer) string {
		if p == nil {
			return ""
		}
		return windows.UTF16PtrToString((*uint16)(p))
	}

	return wininetState{
		Flags:         *(*uint32)(unsafe.Pointer(&options[0].value)),
		ProxyServer:   readStr(ptrs[0]),
		ProxyBypass:   readStr(ptrs[1]),
		AutoConfigURL: readStr(ptrs[2]),
	}, nil
}

func (osWininetStore) Apply(st wininetState) error {
	serverU16 := windows.StringToUTF16(st.ProxyServer)
	bypassU16 := windows.StringToUTF16(st.ProxyBypass)
	autoURLU16 := windows.StringToUTF16(st.AutoConfigURL)

	var options [4]internetPerConnOption
	options[0].dwOption = internetPerConnFlags
	*(*uint32)(unsafe.Pointer(&options[0].value)) = st.Flags

	options[1].dwOption = internetPerConnProxyServer
	*(*uintptr)(unsafe.Pointer(&options[1].value)) = uintptr(unsafe.Pointer(&serverU16[0]))

	options[2].dwOption = internetPerConnProxyBypass
	*(*uintptr)(unsafe.Pointer(&options[2].value)) = uintptr(unsafe.Pointer(&bypassU16[0]))

	options[3].dwOption = internetPerConnAutoconfigUrl
	*(*uintptr)(unsafe.Pointer(&options[3].value)) = uintptr(unsafe.Pointer(&autoURLU16[0]))

	list := internetPerConnOptionList{
		dwSize:        uint32(unsafe.Sizeof(internetPerConnOptionList{})),
		dwOptionCount: uint32(len(options)),
		pOptions:      uintptr(unsafe.Pointer(&options[0])),
	}
	err := internetSetOpt(internetOptionPerConnectionOption, uintptr(unsafe.Pointer(&list)), uintptr(list.dwSize))
	runtime.KeepAlive(serverU16)
	runtime.KeepAlive(bypassU16)
	runtime.KeepAlive(autoURLU16)
	if err != nil {
		return os.NewSyscallError("InternetSetOptionW(PerConnectionOption)", err)
	}
	for _, item := range []struct {
		name string
		opt  uintptr
	}{
		{"InternetSetOptionW(SettingsChanged)", internetOptionSettingsChanged},
		{"InternetSetOptionW(ProxySettingsChanged)", internetOptionProxySettingsChanged},
		{"InternetSetOptionW(Refresh)", internetOptionRefresh},
	} {
		if err := internetSetOpt(item.opt, 0, 0); err != nil {
			return os.NewSyscallError(item.name, err)
		}
	}
	return nil
}

func internetSetOpt(option, buf, size uintptr) error {
	r0, _, err := syscall.SyscallN(procInternetSetOptW.Addr(), 0, option, buf, size)
	if r0 != 1 {
		return err
	}
	return nil
}
