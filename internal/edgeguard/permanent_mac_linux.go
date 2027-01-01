//go:build linux

package edgeguard

import (
	"net"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

const maxHardwareAddress = 32 // MAX_ADDR_LEN of the kernel

// ethtoolPermAddr is struct ethtool_perm_addr with room for the address.
type ethtoolPermAddr struct {
	cmd  uint32
	size uint32
	data [maxHardwareAddress]byte
}

// ifreqData is struct ifreq with a pointer. The kernel copies 40 bytes on 64-bit systems.
type ifreqData struct {
	name [unix.IFNAMSIZ]byte
	data unsafe.Pointer
	_    [16]byte
}

// permanentMAC asks the driver for the address that is built into the card. It returns ""
// when the driver does not know one.
func permanentMAC(name string) string {
	if len(name) >= unix.IFNAMSIZ {
		return ""
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = unix.Close(fd) }()

	request := &ethtoolPermAddr{cmd: unix.ETHTOOL_GPERMADDR, size: maxHardwareAddress}
	ifreq := ifreqData{data: unsafe.Pointer(request)} // #nosec G103 -- the ioctl needs a pointer
	copy(ifreq.name[:], name)
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCETHTOOL, uintptr(unsafe.Pointer(&ifreq))) // #nosec G103 -- the ioctl needs a pointer
	runtime.KeepAlive(request)
	if errno != 0 || request.size == 0 || request.size > maxHardwareAddress {
		return ""
	}
	return net.HardwareAddr(request.data[:request.size]).String()
}
