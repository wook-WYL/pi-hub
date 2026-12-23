// Package model holds the data structures shared by the PC server,
// the Pi agent and the web frontend. All JSON field names are part of
// the public API; do not rename them casually.
package model

// NetIface describes one network interface on the PC.
type NetIface struct {
	Name          string   `json:"name"`
	MAC           string   `json:"mac,omitempty"`
	IPs           []string `json:"ips,omitempty"`
	IsUp          bool     `json:"is_up"`
	IsWireless    bool     `json:"is_wireless"`
	IsVirtual     bool     `json:"is_virtual"`
	Kind          string   `json:"kind"`                     // "wifi" | "ethernet" | "other"
	SuggestedRole string   `json:"suggested_role,omitempty"` // "uplink" | "downlink" | ""
	HasGateway    bool     `json:"has_gateway,omitempty"`
}

// Lease is one DHCP lease handed out (or observed) for a device.
type Lease struct {
	IP        string `json:"ip"`
	MAC       string `json:"mac,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
	ExpiresAt int64  `json:"expires_at,omitempty"` // unix seconds, 0 = unknown
	Interface string `json:"interface,omitempty"`
}

// ShareStatus values used in ShareInfo.Status.
const (
	ShareStatusOff            = "off"
	ShareStatusOn             = "on"
	ShareStatusRouterDetected = "router_detected"
	ShareStatusError          = "error"
)

// ShareInfo describes the current network-sharing state.
type ShareInfo struct {
	Active         bool   `json:"active"`
	Status         string `json:"status"` // off | on | router_detected | error
	Mode           string `json:"mode"`   // netnat | ics | nm-shared
	Uplink         string `json:"uplink,omitempty"`
	Downlink       string `json:"downlink,omitempty"`
	Gateway        string `json:"gateway,omitempty"`
	Subnet         string `json:"subnet,omitempty"`
	Message        string `json:"message,omitempty"`
	RouterDetected bool   `json:"router_detected,omitempty"`
	DHCPOfferFrom  string `json:"dhcp_offer_from,omitempty"`
}

// PrivilegeInfo tells the UI whether we can perform privileged
// network operations, and what to tell the user if we cannot.
type PrivilegeInfo struct {
	Platform string `json:"platform"` // windows | linux | other
	Elevated bool   `json:"elevated"`
	Message  string `json:"message,omitempty"`
	Warning  string `json:"warning,omitempty"`
}

// Heartbeat is the UDP broadcast payload sent by pi-agent every 3s
// to port 45678.
type Heartbeat struct {
	DeviceID      string `json:"device_id"`
	Hostname      string `json:"hostname"`
	Model         string `json:"model,omitempty"`
	EthIP         string `json:"eth_ip,omitempty"`
	EthMAC        string `json:"eth_mac,omitempty"`
	WlanIP        string `json:"wlan_ip,omitempty"`
	WlanSSID      string `json:"wlan_ssid,omitempty"`
	AgentPort     int    `json:"agent_port"`
	TokenRequired bool   `json:"token_required"`
	Timestamp     int64  `json:"timestamp"`
}

// Device is a discovered embedded device (merged from agent
// heartbeats and DHCP leases).
type Device struct {
	DeviceID      string `json:"device_id"`
	Hostname      string `json:"hostname"`
	Model         string `json:"model,omitempty"`
	EthIP         string `json:"eth_ip,omitempty"`
	EthMAC        string `json:"eth_mac,omitempty"`
	WlanIP        string `json:"wlan_ip,omitempty"`
	WlanSSID      string `json:"wlan_ssid,omitempty"`
	AgentPort     int    `json:"agent_port"`
	TokenRequired bool   `json:"token_required"`
	LastSeen      int64  `json:"last_seen"` // unix seconds
	SourceIP      string `json:"source_ip,omitempty"`
	Source        string `json:"source"` // agent | dhcp | arp | agent+dhcp | agent+arp ...
	HasAgent      bool   `json:"has_agent"`
	Online        bool   `json:"online"`
	LastHeartbeat int64  `json:"last_heartbeat,omitempty"`
	SSHReachable  bool   `json:"ssh_reachable"`
	SSHCheckedAt  int64  `json:"ssh_checked_at,omitempty"`
}

// AgentIP returns the best address to reach the device's agent on:
// the address its heartbeat actually came from wins, because that
// path is known to work.
func (d Device) AgentIP() string {
	if d.SourceIP != "" {
		return d.SourceIP
	}
	if d.EthIP != "" {
		return d.EthIP
	}
	return d.WlanIP
}

// WifiNetwork is one scanned access point.
type WifiNetwork struct {
	SSID      string `json:"ssid"`
	BSSID     string `json:"bssid,omitempty"`
	Signal    int    `json:"signal"` // 0-100
	Security  string `json:"security,omitempty"`
	Channel   int    `json:"channel,omitempty"`
	Frequency string `json:"frequency,omitempty"`
	InUse     bool   `json:"in_use,omitempty"`
}

// SavedWifi is a NetworkManager connection profile for Wi-Fi.
type SavedWifi struct {
	Name        string `json:"name"`
	UUID        string `json:"uuid,omitempty"`
	SSID        string `json:"ssid,omitempty"`
	Type        string `json:"type,omitempty"`
	Autoconnect bool   `json:"autoconnect"`
}

// AgentStatus is returned by pi-agent GET /api/status.
type AgentStatus struct {
	DeviceID      string `json:"device_id"`
	Hostname      string `json:"hostname"`
	Model         string `json:"model,omitempty"`
	EthIP         string `json:"eth_ip,omitempty"`
	EthMAC        string `json:"eth_mac,omitempty"`
	WlanIP        string `json:"wlan_ip,omitempty"`
	WlanMAC       string `json:"wlan_mac,omitempty"`
	WlanSSID      string `json:"wlan_ssid,omitempty"`
	AgentPort     int    `json:"agent_port"`
	TokenRequired bool   `json:"token_required"`
	// CPUTempC is null when the platform exposes no thermal sensor.
	CPUTempC      *float64   `json:"cpu_temp_c"`
	UptimeSeconds int64      `json:"uptime_seconds"`
	Interfaces    []NetIface `json:"interfaces,omitempty"`
	Timestamp     int64      `json:"timestamp"`
}

// APIError is the error object inside APIResponse.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// APIResponse is the uniform envelope for every JSON API:
// {"ok":true,"data":{...}} or {"ok":false,"error":{"code","message"}}
// (data may still be present on error, e.g. RouterDetected details).
type APIResponse struct {
	OK    bool      `json:"ok"`
	Data  any       `json:"data,omitempty"`
	Error *APIError `json:"error,omitempty"`
}

// OK wraps data in a success envelope.
func OK(data any) APIResponse { return APIResponse{OK: true, Data: data} }

// Err builds an error envelope.
func Err(code, message string) APIResponse {
	return APIResponse{OK: false, Error: &APIError{Code: code, Message: message}}
}

// ErrData builds an error envelope that also carries data.
func ErrData(code, message string, data any) APIResponse {
	return APIResponse{OK: false, Data: data, Error: &APIError{Code: code, Message: message}}
}
