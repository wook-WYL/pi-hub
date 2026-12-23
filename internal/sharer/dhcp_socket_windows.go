//go:build windows

package sharer

import (
	"fmt"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On a multi-homed Windows host a UDP socket bound to 0.0.0.0 can send
// a DHCP reply to 255.255.255.255 through the default-route adapter
// (usually Wi-Fi) instead of the direct-link Ethernet adapter. The
// same problem affects the router probe. Enable IP_PKTINFO and use a
// WSACMSGHDR/IN_PKTINFO control message on every send so Windows uses
// the selected interface and source address. On receive the control
// message tells us which adapter the request actually arrived on.

type wsaCMSGHeader struct {
	Len   uintptr
	Level int32
	Type  int32
}

type inPktInfo struct {
	Addr    [4]byte
	IfIndex uint32
}

const (
	dhcpPacketInfoLen = 8
)

func cmsgAlign(n int) int {
	align := int(unsafe.Sizeof(uintptr(0)))
	return (n + align - 1) &^ (align - 1)
}

func enableInterfaceControl(conn *net.UDPConn, ifaceName string) (int, error) {
	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return 0, fmt.Errorf("lookup interface %q: %w", ifaceName, err)
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, windows.IP_PKTINFO, 1)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, fmt.Errorf("enable IP_PKTINFO: %w", sockErr)
	}
	return iface.Index, nil
}

// buildPKTInfoOOB builds one IP_PKTINFO control message. A nil/zero src
// keeps the DHCP client-probe source at 0.0.0.0; server replies set it
// to the gateway address. ifIndex is always forced.
func buildPKTInfoOOB(ifIndex int, src net.IP) []byte {
	headerLen := int(unsafe.Sizeof(wsaCMSGHeader{}))
	dataLen := int(unsafe.Sizeof(inPktInfo{}))
	size := cmsgAlign(headerLen + dataLen)
	buf := make([]byte, size)
	hdr := (*wsaCMSGHeader)(unsafe.Pointer(&buf[0]))
	hdr.Len = uintptr(headerLen + dataLen)
	hdr.Level = windows.IPPROTO_IP
	hdr.Type = windows.IP_PKTINFO
	info := (*inPktInfo)(unsafe.Pointer(&buf[headerLen]))
	if ip4 := src.To4(); ip4 != nil {
		copy(info.Addr[:], ip4)
	}
	info.IfIndex = uint32(ifIndex)
	return buf
}

func pktInfoIfIndex(oob []byte) int {
	headerLen := int(unsafe.Sizeof(wsaCMSGHeader{}))
	for off := 0; off+headerLen <= len(oob); {
		hdr := (*wsaCMSGHeader)(unsafe.Pointer(&oob[off]))
		if hdr.Len < uintptr(headerLen) || hdr.Len > uintptr(len(oob)-off) {
			break
		}
		if hdr.Level == windows.IPPROTO_IP && hdr.Type == windows.IP_PKTINFO && hdr.Len >= uintptr(headerLen+dhcpPacketInfoLen) {
			info := (*inPktInfo)(unsafe.Pointer(&oob[off+headerLen]))
			return int(info.IfIndex)
		}
		step := cmsgAlign(int(hdr.Len))
		if step <= 0 {
			break
		}
		off += step
	}
	return 0
}

func readDHCPDatagram(conn *net.UDPConn, buf, oob []byte) (n, ifIndex int, src *net.UDPAddr, err error) {
	var oobn int
	n, oobn, _, src, err = conn.ReadMsgUDP(buf, oob)
	if err != nil {
		return 0, 0, nil, err
	}
	if oobn > len(oob) {
		oobn = len(oob)
	}
	return n, pktInfoIfIndex(oob[:oobn]), src, nil
}

func writeDHCPDatagram(conn *net.UDPConn, payload []byte, dst *net.UDPAddr, ifIndex int, src net.IP) error {
	_, _, err := conn.WriteMsgUDP(payload, buildPKTInfoOOB(ifIndex, src), dst)
	return err
}
