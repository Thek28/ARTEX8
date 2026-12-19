//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"syscall"
	"unsafe"
)

var (
	procCreateMutexW = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateMutexW")
	procCloseHandle  = syscall.NewLazyDLL("kernel32.dll").NewProc("CloseHandle")
)

const (
	errAccessDenied  syscall.Errno = 5
	errAlreadyExists syscall.Errno = 183
)

// acquireInstanceLock creates a named kernel mutex and keeps the handle for the
// lifetime of the process. Windows destroys the object when the last handle
// closes, so a crash leaves nothing stale to clean up.
//
// "Global\" spans terminal/RDP sessions; it needs SeCreateGlobalPrivilege, which
// non-admin processes may lack, so on access-denied we retry in the per-session
// "Local\" namespace (still enough for the duplicate-guardian case, which always
// starts in the same session).
func acquireInstanceLock(key string) (release func(), already bool, err error) {
	sum := sha256.Sum256([]byte(key))
	suffix := "ARTEX-" + hex.EncodeToString(sum[:12])
	for _, ns := range []string{`Global\`, `Local\`} {
		var accessDenied bool
		release, already, accessDenied, err = createNamedMutex(ns + suffix)
		if !accessDenied {
			return release, already, err
		}
	}
	return nil, false, err
}

func createNamedMutex(name string) (release func(), already bool, accessDenied bool, err error) {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, false, err
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(p)))
	if h == 0 {
		if e, ok := callErr.(syscall.Errno); ok && e == errAccessDenied {
			return nil, false, true, fmt.Errorf("CreateMutexW(%s): %v", name, callErr)
		}
		return nil, false, false, fmt.Errorf("CreateMutexW(%s): %v", name, callErr)
	}
	if e, ok := callErr.(syscall.Errno); ok && e == errAlreadyExists {
		procCloseHandle.Call(h)
		return nil, true, false, nil
	}
	return func() { procCloseHandle.Call(h) }, false, false, nil
}
