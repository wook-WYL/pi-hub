package sharer

// DHCP Discover probe: before Pi-Hub starts its own DHCP server /
// shared connection on the downlink, make sure no external router is
// already serving DHCP there. If one answers, the cable is almost
// certainly plugged into a real LAN, not directly into a Pi.

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"time"
)

// ProbeResult is the outcome of ProbeDHCP.
type ProbeResult struct {
	RouterDetected bool
	OfferFrom      string // server IP (option 54 / siaddr / source)
	OfferedIP      string
}

// BuildDiscover builds a DHCP Discover packet for mac/xid. Exported
// for tests.
func BuildDiscover(mac net.HardwareAddr, xid uint32) []byte {
	p := &packet{op: 1, xid: xid, flags: 0x8000, chaddr: mac} // broadcast flag
	return p.build([][2]any{
		{byte(53), byte(dhcpDiscover)},
		{byte(55), []byte{1, 3, 6, 28}}, // parameter request list
		{byte(12), "pi-hub-probe"},
	})
}

// ParseOffer checks whether data is a DHCP Offer answering xid.
// Exported for tests.
func ParseOffer(data []byte, xid uint32) (ProbeResult, bool) {
	p, err := parsePacket(data)
	if err != nil || p.op != 2 || p.xid != xid || p.msgType() != dhcpOffer {
		return ProbeResult{}, false
	}
	res := ProbeResult{RouterDetected: true}
	if sid := p.optionIP(54); sid != nil {
		res.OfferFrom = sid.String()
	} else if p.siaddr != nil && !p.siaddr.IsUnspecified() {
		res.OfferFrom = p.siaddr.String()
	}
	if p.yiaddr != nil {
		res.OfferedIP = p.yiaddr.String()
	}
	return res, true
}

// ProbeDHCP sends a DHCP Discover out of ifaceName and waits up to
// timeout (1.5s in production) for an Offer.
//
// Binding UDP/68 normally requires privilege; when that fails we fall
// back to an ephemeral port. Some servers only reply to port 68, so
// an ephemeral-port probe can miss a router — callers treat probe
// errors as inconclusive, and the UI still lets the user force.
func ProbeDHCP(ctx context.Context, ifaceName string, timeout time.Duration) (ProbeResult, error) {
	ifc, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("probe: interface %q: %w", ifaceName, err)
	}
	mac := ifc.HardwareAddr
	if len(mac) == 0 {
		// Synthesize a locally-administered MAC for the probe.
		mac = net.HardwareAddr{0x02, 'p', 'i', 'h', 'u', 'b'}
	}
	var xidBytes [4]byte
	if _, err := rand.Read(xidBytes[:]); err != nil {
		return ProbeResult{}, err
	}
	xid := binary.BigEndian.Uint32(xidBytes[:])

	// Prefer binding to the interface's own IPv4 (forces egress on
	// that interface) at port 68; degrade gracefully.
	bindIP := "0.0.0.0"
	ownIPs := map[string]bool{}
	if addrs, err := ifc.Addrs(); err == nil {
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok {
				if ip4 := ipnet.IP.To4(); ip4 != nil {
					ownIPs[ip4.String()] = true
					if ip4.IsLinkLocalUnicast() || ip4.IsLoopback() || ip4.IsUnspecified() {
						continue // APIPA/loopback is not a usable DHCP source
					}
					bindIP = ip4.String()
					break
				}
			}
		}
	}
	var conn *net.UDPConn
	sourceIP := net.IPv4zero
	for _, addr := range []string{bindIP + ":68", "0.0.0.0:68", bindIP + ":0", "0.0.0.0:0"} {
		udpAddr, err := net.ResolveUDPAddr("udp4", addr)
		if err != nil {
			continue
		}
		c, err := net.ListenUDP("udp4", udpAddr)
		if err == nil {
			conn = c
			if udpAddr.IP != nil && !udpAddr.IP.IsUnspecified() && !udpAddr.IP.IsLinkLocalUnicast() {
				sourceIP = udpAddr.IP
			}
			break
		}
	}
	if conn == nil {
		return ProbeResult{}, fmt.Errorf("probe: cannot open UDP socket on %s (needs administrator/root for port 68)", ifaceName)
	}
	defer conn.Close()
	_ = setBroadcast(conn)
	// On Windows, also make the probe leave through the selected
	// interface and only accept offers that arrived on it. Without
	// this a wildcard socket can send the Discover via Wi-Fi and pick
	// up an offer from an unrelated router.
	ifIndex, _ := enableInterfaceControl(conn, ifaceName)
	sendDiscover := func() error {
		if ifIndex > 0 {
			return writeDHCPDatagram(conn, BuildDiscover(mac, xid), &net.UDPAddr{IP: net.IPv4bcast, Port: 67}, ifIndex, sourceIP)
		}
		_, err := conn.WriteToUDP(BuildDiscover(mac, xid), &net.UDPAddr{IP: net.IPv4bcast, Port: 67})
		return err
	}

	if err := sendDiscover(); err != nil {
		return ProbeResult{}, fmt.Errorf("probe: send discover on %s: %w", ifaceName, err)
	}
	// One retransmit halfway through improves reliability on a
	// just-plugged cable.
	deadline := time.Now().Add(timeout)
	retransmitAt := time.Now().Add(timeout / 2)
	retransmitted := false
	buf := make([]byte, 1500)
	oob := make([]byte, dhcpOOBLen)
	for {
		now := time.Now()
		if now.After(deadline) {
			return ProbeResult{}, nil // silence = no router, good
		}
		if !retransmitted && now.After(retransmitAt) {
			_ = sendDiscover()
			retransmitted = true
		}
		readUntil := deadline
		if !retransmitted && retransmitAt.Before(readUntil) {
			readUntil = retransmitAt
		}
		_ = conn.SetReadDeadline(readUntil)
		select {
		case <-ctx.Done():
			return ProbeResult{}, ctx.Err()
		default:
		}
		var n, recvIf int
		var src *net.UDPAddr
		var err error
		if ifIndex > 0 {
			n, recvIf, src, err = readDHCPDatagram(conn, buf, oob)
		} else {
			n, src, err = conn.ReadFromUDP(buf)
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return ProbeResult{}, nil
			}
			// ICMP port-unreachable etc. on some platforms: treat a
			// read error after sending as "no offer seen".
			return ProbeResult{}, nil
		}
		if ifIndex > 0 && recvIf != ifIndex {
			continue
		}
		if res, ok := ParseOffer(buf[:n], xid); ok {
			if res.OfferFrom == "" && src != nil {
				res.OfferFrom = src.IP.String()
			}
			// Windows ICS (SharedAccess) can keep a DHCP endpoint on the
			// gateway address even after its sharing switch is off.
			// Never mistake our own adapter's address for an external
			// router and block Pi-Hub from starting.
			if ownIPs[res.OfferFrom] {
				continue
			}
			return res, nil
		}
	}
}
