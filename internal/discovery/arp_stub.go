//go:build !linux && !windows

package discovery

import (
	"context"
	"os/exec"
	"time"
)

// ScanARP best-effort via `arp -a` on other platforms (e.g. macOS).
func ScanARP(ctx context.Context) ([]ARPEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "arp", "-a").Output()
	if err != nil {
		return nil, err
	}
	return ParseArpA(string(out)), nil
}
