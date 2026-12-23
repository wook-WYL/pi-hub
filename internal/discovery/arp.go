package discovery

// ARP / neighbor-table scanning, merged into the device table so
// devices without pi-agent still show up (has_agent=false).
//
//   - Linux:   parse /proc/net/arp (no privileges needed).
//   - Windows: PowerShell Get-NetNeighbor structured JSON output
//     (avoids localized `arp -a` text), with `arp -a` parsing as a
//     fallback.
//   - Other:   parse `arp -a` best-effort.

import (
	"encoding/json"
	"net"
	"regexp"
	"strings"
)

// ParseProcNetARP parses Linux /proc/net/arp content.
// Columns: IP address, HW type, Flags, HW address, Mask, Device.
// Flags 0x2 = complete entry.
func ParseProcNetARP(content string) []ARPEntry {
	var out []ARPEntry
	for i, line := range strings.Split(content, "\n") {
		if i == 0 {
			continue // header
		}
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		state := "complete"
		if f[2] == "0x0" {
			state = "incomplete"
		}
		out = append(out, ARPEntry{IP: f[0], MAC: normalizeMAC(f[3]), Interface: f[5], State: state})
	}
	return out
}

type netNeighbor struct {
	IPAddress        string `json:"IPAddress"`
	LinkLayerAddress string `json:"LinkLayerAddress"`
	InterfaceAlias   string `json:"InterfaceAlias"`
	State            any    `json:"State"` // string or number depending on PS version
}

// ParseNetNeighborJSON parses `Get-NetNeighbor -AddressFamily IPv4 |
// ConvertTo-Json` output (single object or array). Windows MACs use
// '-' separators; they are normalized to ':' form. Neighbor states
// (RFC 4861 / MSFT): 0 Unreachable, 1 Incomplete, 2 Probe,
// 3 Delay, 4 Stale, 5 Reachable, 6 Permanent.
func ParseNetNeighborJSON(data string) ([]ARPEntry, error) {
	data = strings.TrimSpace(data)
	if data == "" {
		return nil, nil
	}
	var list []netNeighbor
	if strings.HasPrefix(data, "[") {
		if err := json.Unmarshal([]byte(data), &list); err != nil {
			return nil, err
		}
	} else {
		var one netNeighbor
		if err := json.Unmarshal([]byte(data), &one); err != nil {
			return nil, err
		}
		list = []netNeighbor{one}
	}
	var out []ARPEntry
	for _, n := range list {
		mac := normalizeMAC(strings.ReplaceAll(n.LinkLayerAddress, "-", ":"))
		state := "reachable"
		switch v := n.State.(type) {
		case string:
			state = strings.ToLower(v)
		case float64:
			switch int(v) {
			case 0:
				state = "unreachable"
			case 1:
				state = "incomplete"
			case 4:
				state = "stale"
			}
		}
		if net.ParseIP(n.IPAddress) == nil {
			continue
		}
		out = append(out, ARPEntry{IP: n.IPAddress, MAC: mac, Interface: n.InterfaceAlias, State: state})
	}
	return out, nil
}

var arpALine = regexp.MustCompile(`(\d{1,3}(?:\.\d{1,3}){3})\)?\s+(?:at\s+)?([0-9a-fA-F]{2}(?:[-:][0-9a-fA-F]{2}){5})`)

// ParseArpA parses `arp -a` output (Windows and Unix variants,
// best-effort across locales: it anchors on IP + MAC patterns only).
func ParseArpA(content string) []ARPEntry {
	var out []ARPEntry
	for _, m := range arpALine.FindAllStringSubmatch(content, -1) {
		mac := normalizeMAC(strings.ReplaceAll(m[2], "-", ":"))
		out = append(out, ARPEntry{IP: m[1], MAC: mac, State: "complete"})
	}
	return out
}
