//go:build !windows

package sharer

import "net"

// Non-Windows sharing backends do not use the built-in DHCP server
// (Linux uses NetworkManager's ipv4.method shared). These wrappers keep
// the DHCP code unit-testable with ordinary UDP sockets.

func enableInterfaceControl(conn *net.UDPConn, ifaceName string) (int, error) { return 0, nil }

func readDHCPDatagram(conn *net.UDPConn, buf, oob []byte) (n, ifIndex int, src *net.UDPAddr, err error) {
	n, src, err = conn.ReadFromUDP(buf)
	return n, 0, src, err
}

func writeDHCPDatagram(conn *net.UDPConn, payload []byte, dst *net.UDPAddr, ifIndex int, src net.IP) error {
	_, err := conn.WriteToUDP(payload, dst)
	return err
}
