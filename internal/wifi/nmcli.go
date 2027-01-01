// Package wifi wraps NetworkManager's nmcli for scanning, connecting
// to and managing Wi-Fi networks on the device (pi-agent) side.
//
// Security notes:
//   - nmcli is always executed with an argument array (never through a
//     shell), so SSIDs/passwords cannot inject commands.
//   - Passwords are passed as an argv element to nmcli only; they are
//     never logged and never included in returned errors.
package wifi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

// ErrUnavailable means nmcli / NetworkManager is not present.
var ErrUnavailable = errors.New("nmcli not found: this device does not appear to use NetworkManager (install network-manager, or use Raspberry Pi OS Bookworm/Trixie)")

// Runner executes a command and returns stdout. Injectable for tests.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// Client is an nmcli wrapper.
type Client struct {
	Bin    string // default "nmcli"
	Run    Runner // default execRunner
	lookup func(string) (string, error)
}

// New returns a client using the system nmcli.
func New() *Client {
	return &Client{Bin: "nmcli", Run: execRunner, lookup: exec.LookPath}
}

func execRunner(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		// Never echo the argument list: it may contain a Wi-Fi password.
		if msg != "" {
			return stdout.String(), fmt.Errorf("%s failed: %s", name, firstLine(msg))
		}
		return stdout.String(), fmt.Errorf("%s failed: %w", name, err)
	}
	return stdout.String(), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// Available reports whether nmcli exists on PATH.
func (c *Client) Available() bool {
	lookup := c.lookup
	if lookup == nil {
		lookup = exec.LookPath
	}
	_, err := lookup(c.bin())
	return err == nil
}

func (c *Client) bin() string {
	if c.Bin == "" {
		return "nmcli"
	}
	return c.Bin
}

func (c *Client) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	if !c.Available() {
		return "", ErrUnavailable
	}
	run := c.Run
	if run == nil {
		run = execRunner
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := run(ctx, c.bin(), args...)
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return out, fmt.Errorf("nmcli timed out after %s (NetworkManager may be busy or waiting for polkit authorization)", timeout)
	}
	return out, err
}

// SplitTerse splits one line of `nmcli -t` output on unescaped ':',
// unescaping '\:' and '\\'. SSIDs and BSSIDs routinely contain colons.
func SplitTerse(line string) []string {
	var fields []string
	var b strings.Builder
	escaped := false
	for _, r := range line {
		switch {
		case escaped:
			b.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == ':':
			fields = append(fields, b.String())
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	if escaped {
		b.WriteRune('\\')
	}
	fields = append(fields, b.String())
	return fields
}

// ParseScan parses `nmcli -t -f IN-USE,SSID,BSSID,SIGNAL,SECURITY,CHAN,FREQ
// device wifi list` output. Duplicate SSIDs keep the strongest signal;
// hidden (empty-SSID) networks are dropped. Sorted by signal desc.
func ParseScan(out string) []model.WifiNetwork {
	bySSID := map[string]model.WifiNetwork{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := SplitTerse(line)
		if len(f) < 7 {
			continue
		}
		ssid := f[1]
		if ssid == "" {
			continue // hidden network; connecting needs manual SSID entry
		}
		signal, _ := strconv.Atoi(strings.TrimSpace(f[3]))
		channel, _ := strconv.Atoi(strings.TrimSpace(f[5]))
		n := model.WifiNetwork{
			SSID:      ssid,
			BSSID:     f[2],
			Signal:    signal,
			Security:  strings.TrimSpace(f[4]),
			Channel:   channel,
			Frequency: strings.TrimSpace(f[6]),
			InUse:     strings.TrimSpace(f[0]) == "*",
		}
		if old, ok := bySSID[ssid]; !ok || n.Signal > old.Signal || (n.InUse && !old.InUse) {
			bySSID[ssid] = n
		}
	}
	list := make([]model.WifiNetwork, 0, len(bySSID))
	for _, n := range bySSID {
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].InUse != list[j].InUse {
			return list[i].InUse
		}
		if list[i].Signal != list[j].Signal {
			return list[i].Signal > list[j].Signal
		}
		return list[i].SSID < list[j].SSID
	})
	return list
}

// Scan triggers a rescan (best effort) and returns visible networks.
func (c *Client) Scan(ctx context.Context) ([]model.WifiNetwork, error) {
	args := []string{"-t", "-f", "IN-USE,SSID,BSSID,SIGNAL,SECURITY,CHAN,FREQ", "device", "wifi", "list", "--rescan", "yes"}
	out, err := c.run(ctx, 30*time.Second, args...)
	if err != nil {
		// Rescan can fail without privileges / while connecting; the
		// cached list is still useful.
		args[len(args)-1] = "no"
		out2, err2 := c.run(ctx, 15*time.Second, args...)
		if err2 != nil {
			return nil, err
		}
		out = out2
	}
	return ParseScan(out), nil
}

// ParseSaved parses `nmcli -t -f NAME,UUID,TYPE,AUTOCONNECT connection
// show`, keeping only Wi-Fi profiles.
func ParseSaved(out string) []model.SavedWifi {
	var list []model.SavedWifi
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := SplitTerse(line)
		if len(f) < 4 {
			continue
		}
		typ := strings.TrimSpace(f[2])
		if typ != "802-11-wireless" && typ != "wifi" {
			continue
		}
		list = append(list, model.SavedWifi{
			Name:        f[0],
			SSID:        f[0], // NM names wifi profiles after the SSID by default
			UUID:        strings.TrimSpace(f[1]),
			Type:        typ,
			Autoconnect: strings.EqualFold(strings.TrimSpace(f[3]), "yes"),
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// Saved lists saved Wi-Fi connection profiles.
func (c *Client) Saved(ctx context.Context) ([]model.SavedWifi, error) {
	out, err := c.run(ctx, 15*time.Second, "-t", "-f", "NAME,UUID,TYPE,AUTOCONNECT", "connection", "show")
	if err != nil {
		return nil, err
	}
	list := ParseSaved(out)
	if list == nil {
		list = []model.SavedWifi{}
	}
	return list, nil
}

// Delete removes a saved profile by UUID (preferred) or name.
func (c *Client) Delete(ctx context.Context, uuid, name string) error {
	var args []string
	switch {
	case uuid != "":
		args = []string{"connection", "delete", "uuid", uuid}
	case name != "":
		args = []string{"connection", "delete", "id", name}
	default:
		return errors.New("uuid or name is required")
	}
	_, err := c.run(ctx, 20*time.Second, args...)
	return err
}

// Current returns the connected Wi-Fi SSID, IPv4 address and interface
// name, or empty strings when not connected.
func (c *Client) Current(ctx context.Context) (ssid, ip, iface string) {
	out, err := c.run(ctx, 10*time.Second, "-t", "-f", "DEVICE,TYPE,STATE,CONNECTION", "device", "status")
	if err != nil {
		return "", "", ""
	}
	for _, line := range strings.Split(out, "\n") {
		f := SplitTerse(strings.TrimRight(line, "\r"))
		if len(f) < 4 {
			continue
		}
		if f[1] == "wifi" && strings.HasPrefix(f[2], "connected") {
			iface = f[0]
			ssid = f[3] // connection/profile name, often not the real SSID
			break
		}
	}
	if iface == "" {
		return "", "", ""
	}
	// Netplan and users often give Wi-Fi profiles a name that differs
	// from the SSID (e.g. "netplan-wlan0-WHUT-ISP" vs "WHUT-ISP"). The
	// active scan row is the reliable source for the SSID shown in the
	// UI and heartbeat; fall back to the profile name if it is missing.
	if out2, err2 := c.run(ctx, 10*time.Second, "-t", "-f", "IN-USE,SSID,DEVICE", "device", "wifi", "list", "--rescan", "no"); err2 == nil {
		if active := ParseActiveSSID(out2, iface); active != "" {
			ssid = active
		}
	}
	if addrs, err := interfaceIPv4(iface); err == nil && len(addrs) > 0 {
		ip = addrs[0]
	}
	return ssid, ip, iface
}

// ParseActiveSSID extracts the real SSID of the active Wi-Fi link from
// `nmcli -t -f IN-USE,SSID,DEVICE device wifi list`. Multiple BSSIDs
// for one SSID are common; only the in-use row matches.
func ParseActiveSSID(out, iface string) string {
	for _, line := range strings.Split(out, "\n") {
		f := SplitTerse(strings.TrimRight(line, "\r"))
		if len(f) < 3 || f[1] == "" {
			continue
		}
		active := strings.TrimSpace(f[0])
		if active != "*" && !strings.EqualFold(active, "yes") {
			continue
		}
		if iface == "" || strings.TrimSpace(f[2]) == iface {
			return f[1]
		}
	}
	return ""
}

func interfaceIPv4(name string) ([]string, error) {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip4 := ip.To4(); ip4 != nil {
			out = append(out, ip4.String())
		}
	}
	return out, nil
}

// ConnectResult is returned after a successful Wi-Fi connection.
type ConnectResult struct {
	SSID  string `json:"ssid"`
	IP    string `json:"ip"`
	Iface string `json:"iface,omitempty"`
}

// Connect joins ssid (password may be empty for open networks) and
// then polls until the interface has an IPv4 address, up to 15s.
// The password is never logged or included in errors.
func (c *Client) Connect(ctx context.Context, ssid, password string) (ConnectResult, error) {
	ssid = strings.TrimSpace(ssid)
	if ssid == "" {
		return ConnectResult{}, errors.New("ssid is required")
	}
	args := []string{"device", "wifi", "connect", ssid}
	if password != "" {
		args = append(args, "password", password)
	}
	if _, err := c.run(ctx, 60*time.Second, args...); err != nil {
		return ConnectResult{}, fmt.Errorf("connect to %q: %w (check the password and that the network is in range)", ssid, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		curSSID, ip, iface := c.Current(ctx)
		if ip != "" && (curSSID == ssid || curSSID != "") {
			return ConnectResult{SSID: firstNonEmpty(curSSID, ssid), IP: ip, Iface: iface}, nil
		}
		if time.Now().After(deadline) {
			return ConnectResult{SSID: ssid, Iface: iface},
				fmt.Errorf("connected to %q but no IPv4 address appeared within 15s (DHCP may have failed; check the router)", ssid)
		}
		select {
		case <-ctx.Done():
			return ConnectResult{}, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// ConnectSaved activates an existing NetworkManager Wi-Fi profile without
// asking for or passing a password. NetworkManager already has the stored
// secrets; the profile is selected by UUID when available, otherwise by name.
func (c *Client) ConnectSaved(ctx context.Context, uuid, name string) (ConnectResult, error) {
	uuid, name = strings.TrimSpace(uuid), strings.TrimSpace(name)
	if uuid == "" && name == "" {
		return ConnectResult{}, errors.New("uuid or name is required")
	}
	label := name
	if label == "" {
		label = uuid
	}
	var args []string
	if uuid != "" {
		args = []string{"connection", "up", "uuid", uuid}
	} else {
		args = []string{"connection", "up", "id", name}
	}
	if _, err := c.run(ctx, 60*time.Second, args...); err != nil {
		return ConnectResult{}, fmt.Errorf("activate saved Wi-Fi profile %q: %w", label, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		curSSID, ip, iface := c.Current(ctx)
		if ip != "" && (curSSID == label || curSSID != "") {
			return ConnectResult{SSID: firstNonEmpty(curSSID, label), IP: ip, Iface: iface}, nil
		}
		if time.Now().After(deadline) {
			return ConnectResult{SSID: label, Iface: iface},
				fmt.Errorf("activated saved Wi-Fi profile %q but no IPv4 address appeared within 15s (DHCP may have failed; check the router)", label)
		}
		select {
		case <-ctx.Done():
			return ConnectResult{}, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
