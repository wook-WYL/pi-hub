package sharer

import (
	"net"
	"testing"
	"time"
)

func testServer(t *testing.T) *DHCPServer {
	t.Helper()
	s, err := NewDHCPServer(ServerConfig{
		ServerIP:  net.IPv4(192, 168, 137, 1),
		PoolStart: net.IPv4(192, 168, 137, 10),
		PoolEnd:   net.IPv4(192, 168, 137, 12),
		Gateway:   net.IPv4(192, 168, 137, 1),
		DNS:       []net.IP{net.IPv4(192, 168, 137, 1)},
		Interface: "eth0",
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func clientPacket(mac string, xid uint32, msg byte, extra [][2]any) *packet {
	hw, _ := net.ParseMAC(mac)
	p := &packet{op: 1, xid: xid, flags: 0x8000, chaddr: hw}
	opts := append([][2]any{{byte(53), msg}, {byte(12), "raspberrypi"}}, extra...)
	parsed, err := parsePacket(p.build(opts))
	if err != nil {
		panic(err)
	}
	return parsed
}

func TestDiscoverOfferRequestAck(t *testing.T) {
	s := testServer(t)
	offer := s.handle(clientPacket("dc:a6:32:00:00:01", 42, dhcpDiscover, nil))
	if offer == nil {
		t.Fatal("no offer")
	}
	op, err := parsePacket(offer)
	if err != nil {
		t.Fatal(err)
	}
	if op.msgType() != dhcpOffer || op.yiaddr.String() != "192.168.137.10" {
		t.Fatalf("offer type=%d yiaddr=%s", op.msgType(), op.yiaddr)
	}
	if gw := op.optionIP(3); gw == nil || gw.String() != "192.168.137.1" {
		t.Fatalf("gateway option: %v", gw)
	}
	if dns := op.options[6]; len(dns) != 4 {
		t.Fatalf("dns option: %v", dns)
	}
	ack := s.handle(clientPacket("dc:a6:32:00:00:01", 43, dhcpRequest,
		[][2]any{{byte(50), net.IPv4(192, 168, 137, 10)}, {byte(54), net.IPv4(192, 168, 137, 1)}}))
	ap, err := parsePacket(ack)
	if err != nil {
		t.Fatal(err)
	}
	if ap.msgType() != dhcpAck || ap.yiaddr.String() != "192.168.137.10" {
		t.Fatalf("ack type=%d yiaddr=%s", ap.msgType(), ap.yiaddr)
	}
	leases := s.Leases()
	if len(leases) != 1 || leases[0].Hostname != "raspberrypi" || leases[0].MAC != "dc:a6:32:00:00:01" {
		t.Fatalf("leases: %+v", leases)
	}
	// Release frees the address for the next client.
	s.handle(clientPacket("dc:a6:32:00:00:01", 44, dhcpRelease, nil))
	if got := s.Leases(); len(got) != 0 {
		t.Fatalf("after release: %+v", got)
	}
}

func TestPoolExhaustionAndNak(t *testing.T) {
	s := testServer(t) // pool .10-.12 = 3 addresses
	for i, mac := range []string{"02:00:00:00:00:01", "02:00:00:00:00:02", "02:00:00:00:00:03"} {
		if reply := s.handle(clientPacket(mac, uint32(i), dhcpDiscover, nil)); reply == nil {
			t.Fatalf("client %s got no offer", mac)
		}
	}
	if reply := s.handle(clientPacket("02:00:00:00:00:04", 9, dhcpDiscover, nil)); reply != nil {
		t.Fatal("4th client should get no offer (pool exhausted)")
	}
	// Requesting an address outside the pool is NAKed.
	nak := s.handle(clientPacket("02:00:00:00:00:09", 10, dhcpRequest,
		[][2]any{{byte(50), net.IPv4(10, 0, 0, 5)}}))
	np, err := parsePacket(nak)
	if err != nil {
		t.Fatal(err)
	}
	if np.msgType() != dhcpNak {
		t.Fatalf("expected NAK, got type %d", np.msgType())
	}
}

func TestLeaseExpiryReallocates(t *testing.T) {
	s := testServer(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.handle(clientPacket("02:00:00:00:00:01", 1, dhcpRequest,
		[][2]any{{byte(50), net.IPv4(192, 168, 137, 10)}}))
	now = now.Add(48 * time.Hour) // past lease duration
	if got := s.Leases(); len(got) != 0 {
		t.Fatalf("expired lease still listed: %+v", got)
	}
	reply := s.handle(clientPacket("02:00:00:00:00:02", 2, dhcpDiscover, nil))
	rp, _ := parsePacket(reply)
	if rp.yiaddr.String() != "192.168.137.10" {
		t.Fatalf("expected reuse of .10, got %s", rp.yiaddr)
	}
}

func TestProbeDiscoverAndOfferParsing(t *testing.T) {
	mac, _ := net.ParseMAC("dc:a6:32:11:22:33")
	discover := BuildDiscover(mac, 0xdeadbeef)
	p, err := parsePacket(discover)
	if err != nil {
		t.Fatal(err)
	}
	if p.msgType() != dhcpDiscover || p.xid != 0xdeadbeef {
		t.Fatalf("discover: type=%d xid=%x", p.msgType(), p.xid)
	}
	// A router's offer answering our xid is detected...
	offerPkt := &packet{op: 2, xid: 0xdeadbeef, chaddr: mac, yiaddr: net.IPv4(192, 168, 1, 50)}
	offer := offerPkt.build([][2]any{{byte(53), byte(dhcpOffer)}, {byte(54), net.IPv4(192, 168, 1, 1)}})
	res, ok := ParseOffer(offer, 0xdeadbeef)
	if !ok || !res.RouterDetected || res.OfferFrom != "192.168.1.1" || res.OfferedIP != "192.168.1.50" {
		t.Fatalf("offer parse: %+v ok=%v", res, ok)
	}
	// ...but an offer for a different xid is ignored.
	if _, ok := ParseOffer(offer, 0x1234); ok {
		t.Fatal("offer with wrong xid must be ignored")
	}
}

func TestVirtualAndWirelessClassification(t *testing.T) {
	for _, name := range []string{"docker0", "veth1234", "Loopback Pseudo-Interface 1", "vEthernet (WSL)", "tailscale0", "本地连接* 9", "Microsoft Wi-Fi Direct Virtual Adapter"} {
		if !IsVirtualName(name) {
			t.Errorf("%q should be virtual", name)
		}
	}
	for _, name := range []string{"eth0", "enp3s0", "Ethernet", "wlan0", "Wi-Fi"} {
		if IsVirtualName(name) {
			t.Errorf("%q should not be virtual", name)
		}
	}
	if !IsWirelessName("wlan0") || !IsWirelessName("Wi-Fi") || IsWirelessName("eth0") {
		t.Error("wireless classification wrong")
	}
}
