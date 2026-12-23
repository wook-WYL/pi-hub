package discovery

import (
	"testing"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

func TestParseProcNetARP(t *testing.T) {
	content := "IP address       HW type     Flags       HW address            Mask     Device\n" +
		"192.168.137.42   0x1         0x2         dc:a6:32:00:00:01     *        eth0\n" +
		"192.168.137.99   0x1         0x0         00:00:00:00:00:00     *        eth0\n"
	entries := ParseProcNetARP(content)
	if len(entries) != 2 || entries[0].IP != "192.168.137.42" || entries[0].MAC != "dc:a6:32:00:00:01" {
		t.Fatalf("%+v", entries)
	}
	if entries[1].State != "incomplete" {
		t.Fatalf("incomplete entry: %+v", entries[1])
	}
}

func TestParseNetNeighborJSON(t *testing.T) {
	entries, err := ParseNetNeighborJSON(
		`[{"IPAddress":"192.168.137.42","LinkLayerAddress":"DC-A6-32-00-00-01","InterfaceAlias":"Ethernet","State":5},` +
			`{"IPAddress":"192.168.137.50","LinkLayerAddress":"AA-BB-CC-DD-EE-FF","InterfaceAlias":"Ethernet","State":"Stale"},` +
			`{"IPAddress":"192.168.137.60","LinkLayerAddress":"00-00-00-00-00-00","InterfaceAlias":"Ethernet","State":1}]`)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[0].MAC != "dc:a6:32:00:00:01" || entries[0].State != "reachable" {
		t.Fatalf("%+v", entries)
	}
	if entries[1].State != "stale" || entries[2].State != "incomplete" {
		t.Fatalf("%+v", entries)
	}
	// Single-object form (PowerShell emits this for one neighbor).
	one, err := ParseNetNeighborJSON(`{"IPAddress":"10.42.0.5","LinkLayerAddress":"DC-A6-32-00-00-02","InterfaceAlias":"eth0","State":5}`)
	if err != nil || len(one) != 1 {
		t.Fatalf("single: %+v %v", one, err)
	}
}

func TestParseArpA(t *testing.T) {
	entries := ParseArpA("Interface: 192.168.137.1 --- 0x5\n" +
		"  Internet Address      Physical Address      Type\n" +
		"  192.168.137.42        dc-a6-32-00-00-01     dynamic\n" +
		"? (10.42.0.5) at dc:a6:32:00:00:02 [ether] on eth0\n")
	if len(entries) != 2 || entries[0].MAC != "dc:a6:32:00:00:01" || entries[1].IP != "10.42.0.5" {
		t.Fatalf("%+v", entries)
	}
}

func TestMergeARPAndHasAgent(t *testing.T) {
	s := NewStore()
	s.MergeARP([]ARPEntry{
		{IP: "192.168.137.42", MAC: "dc:a6:32:00:00:01", State: "reachable"},
		{IP: "192.168.137.99", MAC: "00:00:00:00:00:00", State: "incomplete"},
	})
	list := s.List()
	if len(list) != 1 || list[0].HasAgent || list[0].Source != "arp" {
		t.Fatalf("arp-only device: %+v", list)
	}
	// Heartbeat upgrades it to has_agent=true, no duplicate.
	s.IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-1", Hostname: "raspberrypi", EthIP: "192.168.137.42",
		EthMAC: "dc:a6:32:00:00:01", AgentPort: 18080,
	}, "192.168.137.42")
	s.MergeARP([]ARPEntry{{IP: "192.168.137.42", MAC: "dc:a6:32:00:00:01", State: "reachable"}})
	list = s.List()
	if len(list) != 1 || !list[0].HasAgent || list[0].Source != "agent+arp" {
		t.Fatalf("upgraded device: %+v", list)
	}
}

func TestMergeARPRejectsNonDeviceEntries(t *testing.T) {
	s := NewStore()
	s.MergeARP([]ARPEntry{
		{IP: "224.0.0.251", MAC: "01:00:5e:00:00:fb", State: "permanent"},
		{IP: "255.255.255.255", MAC: "ff:ff:ff:ff:ff:ff", State: "permanent"},
		{IP: "192.168.137.255", MAC: "ff:ff:ff:ff:ff:ff", State: "permanent"},
		{IP: "192.168.12.255", MAC: "ff:ff:ff:ff:ff:ff", State: "reachable"},
		{IP: "192.168.137.42", MAC: "02:00:00:00:00:01", State: "incomplete"},
	})
	if list := s.List(); len(list) != 0 {
		t.Fatalf("non-device ARP entries created cards: %+v", list)
	}
	s.MergeARP([]ARPEntry{{IP: "192.168.137.42", MAC: "dc:a6:32:00:00:01", State: "reachable"}})
	if list := s.List(); len(list) != 1 || list[0].EthIP != "192.168.137.42" {
		t.Fatalf("real unicast neighbor missing: %+v", list)
	}
}

func TestHeartbeatDeduplicatesProbedPlaceholder(t *testing.T) {
	s := NewStore()
	// A lease/ARP placeholder is already promoted to HasAgent by the
	// active HTTP probe before the first UDP heartbeat arrives.
	s.MergeARP([]ARPEntry{{IP: "192.168.137.10", MAC: "2c:cf:67:77:b5:4b", State: "reachable"}})
	s.MergeLeases([]model.Lease{{IP: "192.168.137.10", MAC: "2c:cf:67:77:b5:4b", Hostname: "wook"}})
	s.UpsertProbedAgent("192.168.137.10", "wook", "Raspberry Pi 5", "2c:cf:67:77:b5:4b", 18080)
	if list := s.List(); len(list) != 1 || !list[0].HasAgent {
		t.Fatalf("placeholder setup: %+v", list)
	}
	s.IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-05de6f5c", Hostname: "wook", Model: "Raspberry Pi 5",
		EthIP: "192.168.137.10", EthMAC: "2C:CF:67:77:B5:4B", AgentPort: 18080,
	}, "192.168.137.10")
	list := s.List()
	if len(list) != 1 || list[0].DeviceID != "rpi-05de6f5c" || !list[0].Online {
		t.Fatalf("heartbeat did not replace probed placeholder: %+v", list)
	}
}

func TestHeartbeatOfflineAfter10s(t *testing.T) {
	s := NewStore()
	now := time.Now()
	s.now = func() time.Time { return now }
	s.IngestHeartbeat(model.Heartbeat{DeviceID: "rpi-1", Hostname: "pi", AgentPort: 18080}, "10.42.0.5")
	now = now.Add(9 * time.Second)
	if !s.List()[0].Online {
		t.Fatal("9s silence should still be online")
	}
	// ARP sightings must not keep an agent device "online".
	s.MergeARP([]ARPEntry{{IP: "10.42.0.5", MAC: "dc:a6:32:00:00:01", State: "reachable"}})
	now = now.Add(2 * time.Second) // 11s since heartbeat
	if s.List()[0].Online {
		t.Fatal(">10s without heartbeat must be offline")
	}
}
