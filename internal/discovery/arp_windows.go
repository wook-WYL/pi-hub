//go:build windows

package discovery

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// ScanARP uses PowerShell Get-NetNeighbor structured output (immune
// to Windows display-language localization), falling back to
// parsing `arp -a`.
func ScanARP(ctx context.Context) ([]ARPEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe",
		"-NoProfile", "-NonInteractive", "-Command",
		"Get-NetNeighbor -AddressFamily IPv4 | "+
			"Select-Object IPAddress,LinkLayerAddress,InterfaceAlias,State | "+
			"ConvertTo-Json -Compress")
	out, err := cmd.Output()
	if err == nil && len(strings.TrimSpace(string(out))) > 0 {
		if entries, perr := ParseNetNeighborJSON(string(out)); perr == nil {
			return entries, nil
		}
	}
	// Fallback: classic arp -a.
	cmd = exec.CommandContext(ctx, "arp", "-a")
	out, err = cmd.Output()
	if err != nil {
		return nil, err
	}
	return ParseArpA(string(out)), nil
}
