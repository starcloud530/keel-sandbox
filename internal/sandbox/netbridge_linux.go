//go:build linux

package sandbox

import (
	"errors"
	"syscall"
	"unsafe"
)

type ifreqFlags struct {
	Name  [syscall.IFNAMSIZ]byte
	Flags uint16
	Pad   [22]byte
}

func bringUpLoopback() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	var ifr ifreqFlags
	copy(ifr.Name[:], "lo")
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.SIOCGIFFLAGS), uintptr(unsafe.Pointer(&ifr))); errno != 0 {
		return errno
	}
	// bubblewrap (--unshare-net) already brings "lo" up before dropping CAP_NET_ADMIN.
	if ifr.Flags&uint16(syscall.IFF_UP) != 0 {
		return nil
	}
	ifr.Flags |= uint16(syscall.IFF_UP | syscall.IFF_RUNNING)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.SIOCSIFFLAGS), uintptr(unsafe.Pointer(&ifr))); errno != 0 {
		if errors.Is(errno, syscall.EPERM) || errors.Is(errno, syscall.EACCES) {
			return nil
		}
		return errno
	}
	return nil
}
