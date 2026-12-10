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
	pszConnection *uint16
	dwOptionCount uint32
	dwOptionError uint32
	pOptions      *internetPerConnOption
}

type internetPerConnOption struct {
	dwOption uint32
	value    uint64
}

type osWininetStore struct{}

func ensureWininetProcs() error {
	for _, p := range []*windows.LazyProc{procInternetQueryOptW, procInternetSetOptW, procGlobalFree} {
		if err := p.Find(); err != nil {
			return err
		}
	}
	return nil
}

func (osWininetStore) Query() (wininetState, error) {
	if err := ensureWininetProcs(); err != nil {
		return wininetState{}, err
	}
	options := new([4]internetPerConnOption)
	options[0].dwOption = internetPerConnFlags
	options[1].dwOption = internetPerConnProxyServer
	options[2].dwOption = internetPerConnProxyBypass
	options[3].dwOption = internetPerConnAutoconfigUrl

	var pinner runtime.Pinner
	defer pinner.Unpin()
	pinner.Pin(&options[0])

	list := internetPerConnOptionList{
		dwSize:        uint32(unsafe.Sizeof(internetPerConnOptionList{})),
		dwOptionCount: uint32(len(options)),
		pOptions:      &options[0],
	}
	pinner.Pin(&list)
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
	if err := ensureWininetProcs(); err != nil {
		return err
	}
	serverU16 := windows.StringToUTF16(st.ProxyServer)
	bypassU16 := windows.StringToUTF16(st.ProxyBypass)
	autoURLU16 := windows.StringToUTF16(st.AutoConfigURL)
	options := new([4]internetPerConnOption)

	var pinner runtime.Pinner
	defer pinner.Unpin()
	pinner.Pin(&serverU16[0])
	pinner.Pin(&bypassU16[0])
	pinner.Pin(&autoURLU16[0])
	pinner.Pin(&options[0])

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
		pOptions:      &options[0],
	}
	pinner.Pin(&list)

	r0, _, err := syscall.SyscallN(
		procInternetSetOptW.Addr(),
		0,
		internetOptionPerConnectionOption,
		uintptr(unsafe.Pointer(&list)),
		uintptr(list.dwSize),
	)
	if r0 != 1 {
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
		if r, _, serr := syscall.SyscallN(procInternetSetOptW.Addr(), 0, item.opt, 0, 0); r != 1 {
			return os.NewSyscallError(item.name, serr)
		}
	}
	return nil
}
