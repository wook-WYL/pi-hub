// Package sharer implements cross-platform network sharing: the PC
// shares its uplink (usually Wi-Fi) to a directly-connected embedded
// device on a downlink Ethernet interface.
//
//   - Linux:   NetworkManager `ipv4.method shared` via nmcli.
//   - Windows: NetNat + built-in DHCP server (default), or ICS fallback.
//   - Other:   stub returning a clear "unsupported" error.
//
// Before enabling sharing we probe the downlink for an existing DHCP
// server (see dhcp_probe.go). If an external router answers, sharing
// is refused with status RouterDetected unless the user explicitly
// forces it — otherwise Pi-Hub would pollute a real LAN with a second
// DHCP server.
package sharer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

// ErrRouterDetected is returned (wrapped) when an external DHCP
// server answered on the downlink and force was not set.
var ErrRouterDetected = errors.New("an existing DHCP server (router) was detected on the downlink interface")

// ErrUnsupported is returned on platforms without a sharing backend.
var ErrUnsupported = errors.New("network sharing is not supported on this platform (Windows and Linux only)")

// NetSharer is the platform sharing backend.
type NetSharer interface {
	// ListInterfaces returns physical interfaces, classified and with
	// virtual adapters (Docker/WSL/VPN/loopback...) filtered out.
	ListInterfaces() ([]model.NetIface, error)
	// WatchLink calls onChange after the link state of ifaceName has
	// been stable for 2 seconds (debounce). Blocks until ctx ends.
	WatchLink(ctx context.Context, ifaceName string, onChange func(up bool))
	// EnableShare starts sharing uplink -> downlink. Unless force is
	// true, an external DHCP offer aborts with ErrRouterDetected and
	// ShareInfo.Status == router_detected.
	EnableShare(ctx context.Context, uplink, downlink string, force bool) (model.ShareInfo, error)
	// DisableShare stops sharing and cleans up what Pi-Hub created.
	DisableShare(ctx context.Context, downlink string) error
	// GetLeases returns current DHCP leases on the downlink.
	GetLeases(downlink string) ([]model.Lease, error)
	// Status returns the last known sharing state.
	Status() model.ShareInfo
	// Privilege reports whether we may perform privileged operations.
	Privilege() model.PrivilegeInfo
}

// New returns the backend for the current platform. mode is
// "netnat" (default) or "ics" and only affects Windows.
func New(mode string) NetSharer {
	return newPlatformSharer(mode)
}

// --- interface enumeration / classification (shared) ---

var virtualMarkers = []string{
	"docker", "veth", "virbr", "vmnet", "vbox", "virtualbox", "vmware",
	"wsl", "hyper-v", "vethernet", "loopback", "tailscale", "zerotier",
	"wireguard", "wg0", "tun", "tap", "ppp", "bridge", "br-", "bond",
	"vlan", "dummy", "sit", "ip6tnl", "npcap", "bluetooth", "p2p",
	"microsoft wi-fi direct", "local area connection*",
	// Localized Windows names for the same Microsoft Wi-Fi Direct
	// virtual adapters (e.g. Simplified Chinese "本地连接* 9").
	"本地连接*", "本地连接 *",
}

// IsVirtualName reports whether an interface name looks like a
// virtual adapter that should never be offered as uplink/downlink.
func IsVirtualName(name string) bool {
	n := strings.ToLower(name)
	for _, m := range virtualMarkers {
		if strings.Contains(n, m) {
			return true
		}
	}
	return false
}

// IsWirelessName guesses wireless-ness from the interface name
// (plus a sysfs check on Linux).
func IsWirelessName(name string) bool {
	n := strings.ToLower(name)
	for _, m := range []string{"wlan", "wlp", "wifi", "wi-fi", "wireless", "802.11", "ath", "ra0", "wlx"} {
		if strings.Contains(n, m) {
			return true
		}
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat(filepath.Join("/sys/class/net", name, "wireless")); err == nil {
			return true
		}
		if _, err := os.Stat(filepath.Join("/sys/class/net", name, "phy80211")); err == nil {
			return true
		}
	}
	return false
}

func classify(ifc net.Interface) model.NetIface {
	mi := model.NetIface{
		Name:       ifc.Name,
		IsUp:       ifc.Flags&net.FlagUp != 0,
		IsWireless: IsWirelessName(ifc.Name),
		IsVirtual:  IsVirtualName(ifc.Name) || ifc.Flags&net.FlagLoopback != 0,
	}
	if ifc.HardwareAddr != nil {
		mi.MAC = ifc.HardwareAddr.String()
	}
	if addrs, err := ifc.Addrs(); err == nil {
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip4 := ip.To4(); ip4 != nil {
				mi.IPs = append(mi.IPs, ip4.String())
			}
		}
	}
	switch {
	case mi.IsWireless:
		mi.Kind = "wifi"
		mi.SuggestedRole = "uplink"
	case mi.IsVirtual:
		mi.Kind = "other"
	default:
		mi.Kind = "ethernet"
		mi.SuggestedRole = "downlink"
	}
	return mi
}

// ListInterfaces enumerates physical interfaces. Virtual adapters and
// loopback are filtered out. Wireless interfaces with an IPv4 address
// are suggested as uplink; wired ones as downlink.
func ListInterfaces() ([]model.NetIface, error) {
	ifcs, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	var out []model.NetIface
	for _, ifc := range ifcs {
		mi := classify(ifc)
		if mi.IsVirtual {
			continue
		}
		out = append(out, mi)
	}
	if out == nil {
		out = []model.NetIface{}
	}
	return out, nil
}

// InterfaceByName returns the classified interface or an error.
func InterfaceByName(name string) (model.NetIface, error) {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return model.NetIface{}, fmt.Errorf("interface %q not found: %w", name, err)
	}
	return classify(*ifc), nil
}

// linkUp reports whether the interface exists and is up with carrier
// where the OS exposes it (Linux operstate; flag elsewhere).
func linkUp(name string) bool {
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile(filepath.Join("/sys/class/net", name, "operstate")); err == nil {
			return strings.TrimSpace(string(data)) == "up"
		}
	}
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return false
	}
	return ifc.Flags&net.FlagUp != 0
}

// WatchLink polls the link every 500ms and only reports a change
// after the new state has been stable for 2 seconds, so cable wiggle
// and renegotiation do not flap the sharing state machine.
func WatchLink(ctx context.Context, ifaceName string, onChange func(up bool)) {
	const (
		poll     = 500 * time.Millisecond
		debounce = 2 * time.Second
	)
	stable := linkUp(ifaceName)
	candidate := stable
	var candidateSince time.Time
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			up := linkUp(ifaceName)
			if up != candidate {
				candidate = up
				candidateSince = now
				continue
			}
			if candidate != stable && now.Sub(candidateSince) >= debounce {
				stable = candidate
				if onChange != nil {
					onChange(stable)
				}
			}
		}
	}
}

// baseSharer carries state shared by all platform backends.
type baseSharer struct {
	mu   sync.Mutex
	info model.ShareInfo
	mode string
}

func (b *baseSharer) setInfo(info model.ShareInfo) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.info = info
}

func (b *baseSharer) Status() model.ShareInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.info
}

func (b *baseSharer) ListInterfaces() ([]model.NetIface, error) { return ListInterfaces() }

func (b *baseSharer) WatchLink(ctx context.Context, ifaceName string, onChange func(up bool)) {
	WatchLink(ctx, ifaceName, onChange)
}

// probeGate runs the DHCP probe and converts a positive result into
// the RouterDetected refusal, unless force is set. A probe that
// cannot run (e.g. cannot bind UDP/68 without privileges) is not
// fatal: it is reported in the returned note and sharing proceeds,
// because refusing outright would break the common unprivileged
// Linux/polkit flow.
func probeGate(ctx context.Context, downlink string, force bool) (note string, info model.ShareInfo, err error) {
	if force {
		return "DHCP probe skipped (forced by user)", model.ShareInfo{}, nil
	}
	res, perr := ProbeDHCP(ctx, downlink, 1500*time.Millisecond)
	if perr != nil {
		return fmt.Sprintf("DHCP probe inconclusive (%v); proceeding", perr), model.ShareInfo{}, nil
	}
	if res.RouterDetected {
		info = model.ShareInfo{
			Active:         false,
			Status:         model.ShareStatusRouterDetected,
			Downlink:       downlink,
			RouterDetected: true,
			DHCPOfferFrom:  res.OfferFrom,
			Message: fmt.Sprintf("检测到下行网卡 %s 上已有 DHCP 服务器（%s），可能已连接路由器。"+
				"为避免干扰现有局域网，未开启共享。若确认这是直连设备且需要强制开启，请再次确认。",
				downlink, res.OfferFrom),
		}
		return "", info, fmt.Errorf("%w: offer from %s", ErrRouterDetected, res.OfferFrom)
	}
	return "", model.ShareInfo{}, nil
}

// SetBroadcast enables SO_BROADCAST on a UDP socket (exported for
// pi-agent's heartbeat broadcaster).
func SetBroadcast(conn *net.UDPConn) error { return setBroadcast(conn) }
