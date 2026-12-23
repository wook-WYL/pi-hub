//go:build windows

package sharer

import (
	"encoding/binary"
	"net"
	"testing"
	"unsafe"
)

func TestPKTInfoControlMessageLayout(t *testing.T) {
	src := net.IPv4(192, 168, 137, 1).To4()
	oob := buildPKTInfoOOB(5, src)
	headerLen := int(unsafe.Sizeof(wsaCMSGHeader{}))
	if len(oob) != cmsgAlign(headerLen+int(unsafe.Sizeof(inPktInfo{}))) {
		t.Fatalf("oob len = %d", len(oob))
	}
	// WSACMSGHDR: SIZE_T cmsg_len; INT cmsg_level; INT cmsg_type.
	lenBytes := int(unsafe.Sizeof(uintptr(0)))
	levelOff := lenBytes
	typeOff := lenBytes + 4
	if got := unsafe.Sizeof(wsaCMSGHeader{}); got != uintptr(lenBytes+8) {
		t.Fatalf("unexpected header size %d", got)
	}
	// Level/type are native-endian INTs. Windows is little-endian on all
	// supported architectures; read via fixed offsets for this test.
	if lvl := binary.LittleEndian.Uint32(oob[levelOff : levelOff+4]); lvl != 0 {
		t.Fatalf("cmsg_level = %d, want IPPROTO_IP", lvl)
	}
	if typ := binary.LittleEndian.Uint32(oob[typeOff : typeOff+4]); typ != 19 {
		t.Fatalf("cmsg_type = %d, want IP_PKTINFO", typ)
	}
	info := oob[headerLen:]
	if info[0] != 192 || info[1] != 168 || info[2] != 137 || info[3] != 1 {
		t.Fatalf("ipi_addr = %v", info[:4])
	}
	if idx := binary.LittleEndian.Uint32(info[4:8]); idx != 5 {
		t.Fatalf("ipi_ifindex = %d", idx)
	}
	if got := pktInfoIfIndex(oob); got != 5 {
		t.Fatalf("pktInfoIfIndex = %d, want 5", got)
	}

	// A zero source keeps 0.0.0.0 for client probes and returns the
	// interface index just the same.
	zero := buildPKTInfoOOB(11, nil)
	if got := pktInfoIfIndex(zero); got != 11 {
		t.Fatalf("probe ifindex = %d", got)
	}
	if pktInfoIfIndex([]byte{1, 2, 3}) != 0 || pktInfoIfIndex(nil) != 0 {
		t.Fatal("short/empty control buffer must be rejected")
	}
}
