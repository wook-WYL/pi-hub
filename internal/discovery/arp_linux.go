//go:build linux

package discovery

import (
	"context"
	"os"
)

// ScanARP reads the kernel neighbor table from /proc/net/arp.
func ScanARP(ctx context.Context) ([]ARPEntry, error) {
	data, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	return ParseProcNetARP(string(data)), nil
}
