//go:build linux

package sharer

import "testing"

func TestParseDnsmasqLeases(t *testing.T) {
	content := "1735000000 dc:a6:32:00:00:01 10.42.0.42 raspberrypi 01:dc:a6:32:00:00:01\n" +
		"1735000000 aa:bb:cc:dd:ee:ff 10.42.0.43 * *\n" +
		"garbage line\n"
	leases := ParseDnsmasqLeases(content)
	if len(leases) != 2 {
		t.Fatalf("leases: %+v", leases)
	}
	if leases[0].IP != "10.42.0.42" || leases[0].Hostname != "raspberrypi" || leases[0].ExpiresAt != 1735000000 {
		t.Fatalf("lease0: %+v", leases[0])
	}
	if leases[1].Hostname != "" {
		t.Fatalf("lease1 hostname should be empty: %+v", leases[1])
	}
}
