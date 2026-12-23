package discovery

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

func TestHeartbeatIngestAndSourceCorrection(t *testing.T) {
	s := NewStore()
	temp := 47.5
	s.IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-abc123", Hostname: "raspberrypi", EthMAC: "DC:A6:32:00:00:01",
		AgentPort: 18080, Metrics: &model.MetricsBrief{
			CPUPercent: 12.5, MemoryPercent: 33, DiskPercent: 44, TemperatureC: &temp,
		},
	}, "192.168.137.42")
	list := s.List()
	if len(list) != 1 {
		t.Fatalf("len=%d", len(list))
	}
	d := list[0]
	if d.EthIP != "192.168.137.42" || d.SourceIP != "192.168.137.42" || !d.Online {
		t.Fatalf("%+v", d)
	}
	if d.AgentIP() != "192.168.137.42" {
		t.Fatalf("agent ip %s", d.AgentIP())
	}
	if d.Metrics == nil || d.Metrics.CPUPercent != 12.5 || d.Metrics.TemperatureC == nil || *d.Metrics.TemperatureC != 47.5 {
		t.Fatalf("heartbeat metrics not copied to device: %+v", d.Metrics)
	}
}

func TestMergeLeasesUpgradesAndCreates(t *testing.T) {
	s := NewStore()
	// DHCP-only device first.
	s.MergeLeases([]model.Lease{{IP: "192.168.137.50", MAC: "dc:a6:32:00:00:02", Hostname: "pi-zero"}})
	list := s.List()
	if len(list) != 1 || list[0].Source != "dhcp" {
		t.Fatalf("%+v", list)
	}
	// Heartbeat for same MAC upgrades it, no duplicate.
	s.IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-xyz", Hostname: "pi-zero", EthIP: "192.168.137.50",
		EthMAC: "dc:a6:32:00:00:02", WlanIP: "192.168.1.9", WlanSSID: "Home", AgentPort: 18080,
	}, "192.168.137.50")
	s.MergeLeases([]model.Lease{{IP: "192.168.137.50", MAC: "dc:a6:32:00:00:02"}})
	list = s.List()
	if len(list) != 1 || list[0].DeviceID != "rpi-xyz" || list[0].Source != "agent+dhcp" {
		t.Fatalf("%+v", list)
	}
}

func TestExpiryAndPrune(t *testing.T) {
	s := NewStore()
	now := time.Now()
	s.now = func() time.Time { return now }
	s.IngestHeartbeat(model.Heartbeat{DeviceID: "rpi-1", Hostname: "pi", AgentPort: 18080}, "10.42.0.5")
	if !s.List()[0].Online {
		t.Fatal("should be online")
	}
	now = now.Add(30 * time.Second)
	if s.List()[0].Online {
		t.Fatal("should be offline after 30s silence")
	}
	now = now.Add(PruneAfter)
	if len(s.List()) != 0 {
		t.Fatal("should be pruned")
	}
}

func TestProbeSSH(t *testing.T) {
	s := NewStore()
	s.IngestHeartbeat(model.Heartbeat{DeviceID: "rpi-1", Hostname: "pi", EthIP: "192.168.137.42", AgentPort: 18080}, "192.168.137.42")
	s.DialTCP = func(network, addr string, timeout time.Duration) (net.Conn, error) {
		if addr != "192.168.137.42:22" {
			t.Errorf("unexpected dial %s", addr)
		}
		client, server := net.Pipe()
		server.Close()
		return client, nil
	}
	s.ProbeSSH(context.Background())
	if !s.List()[0].SSHReachable {
		t.Fatal("ssh should be reachable")
	}
}
