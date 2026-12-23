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
	// Metrics is optional and filled by newer agents so the PC can
	// show a lightweight monitor summary on the device card without
	// another HTTP request. Older agents simply omit it.
	Metrics *MetricsBrief `json:"metrics,omitempty"`
}

// Device is a discovered embedded device (merged from agent
// heartbeats and DHCP leases).
type Device struct {
	DeviceID      string        `json:"device_id"`
	Hostname      string        `json:"hostname"`
	Model         string        `json:"model,omitempty"`
	EthIP         string        `json:"eth_ip,omitempty"`
	EthMAC        string        `json:"eth_mac,omitempty"`
	WlanIP        string        `json:"wlan_ip,omitempty"`
	WlanSSID      string        `json:"wlan_ssid,omitempty"`
	AgentPort     int           `json:"agent_port"`
	TokenRequired bool          `json:"token_required"`
	LastSeen      int64         `json:"last_seen"` // unix seconds
	SourceIP      string        `json:"source_ip,omitempty"`
	Source        string        `json:"source"` // agent | dhcp | arp | agent+dhcp | agent+arp ...
	HasAgent      bool          `json:"has_agent"`
	Online        bool          `json:"online"`
	LastHeartbeat int64         `json:"last_heartbeat,omitempty"`
	SSHReachable  bool          `json:"ssh_reachable"`
	SSHCheckedAt  int64         `json:"ssh_checked_at,omitempty"`
	Metrics       *MetricsBrief `json:"metrics,omitempty"`
}

// MetricsBrief is the small heartbeat summary shown on a device card.
type MetricsBrief struct {
	CPUPercent    float64  `json:"cpu_percent"`
	MemoryPercent float64  `json:"memory_percent"`
	DiskPercent   float64  `json:"disk_percent"`
	TemperatureC  *float64 `json:"temperature_c,omitempty"`
}

// CPUMetrics is one sampled CPU summary.
type CPUMetrics struct {
	Percent      float64   `json:"percent"`
	PerCore      []float64 `json:"per_core"`
	Load1        float64   `json:"load1"`
	Load5        float64   `json:"load5"`
	Load15       float64   `json:"load15"`
	FrequencyMHz float64   `json:"frequency_mhz"`
	TemperatureC *float64  `json:"temperature_c"`
}

// MemoryMetrics is one sampled memory summary (bytes).
type MemoryMetrics struct {
	TotalBytes     uint64  `json:"total_bytes"`
	UsedBytes      uint64  `json:"used_bytes"`
	AvailableBytes uint64  `json:"available_bytes"`
	FreeBytes      uint64  `json:"free_bytes"`
	BuffersBytes   uint64  `json:"buffers_bytes"`
	CachedBytes    uint64  `json:"cached_bytes"`
	Percent        float64 `json:"percent"`
	SwapTotalBytes uint64  `json:"swap_total_bytes"`
	SwapUsedBytes  uint64  `json:"swap_used_bytes"`
	SwapPercent    float64 `json:"swap_percent"`
}

// DiskMetrics is root-filesystem usage and whole-disk I/O rates.
type DiskMetrics struct {
	Path             string  `json:"path"`
	TotalBytes       uint64  `json:"total_bytes"`
	UsedBytes        uint64  `json:"used_bytes"`
	FreeBytes        uint64  `json:"free_bytes"`
	Percent          float64 `json:"percent"`
	ReadBytesPerSec  float64 `json:"read_bytes_per_sec"`
	WriteBytesPerSec float64 `json:"write_bytes_per_sec"`
}

// NetworkMetrics is one non-loopback interface's traffic snapshot.
type NetworkMetrics struct {
	Name          string   `json:"name"`
	Up            bool     `json:"up"`
	IPv4          []string `json:"ipv4,omitempty"`
	RxBytesPerSec float64  `json:"rx_bytes_per_sec"`
	TxBytesPerSec float64  `json:"tx_bytes_per_sec"`
}

// MetricsSnapshot is the latest full sample from a device agent.
type MetricsSnapshot struct {
	Timestamp     int64            `json:"timestamp"`
	UptimeSeconds float64          `json:"uptime_seconds"`
	ProcessCount  int              `json:"process_count"`
	CPU           CPUMetrics       `json:"cpu"`
	Memory        MemoryMetrics    `json:"memory"`
	Disk          DiskMetrics      `json:"disk"`
	Network       []NetworkMetrics `json:"network"`
}

// MetricsPoint is one compact history point kept in memory by the agent.
type MetricsPoint struct {
	Timestamp            int64    `json:"timestamp"`
	CPUPercent           float64  `json:"cpu_percent"`
	TemperatureC         *float64 `json:"temperature_c,omitempty"`
	MemoryPercent        float64  `json:"memory_percent"`
	DiskReadBytesPerSec  float64  `json:"disk_read_bytes_per_sec"`
	DiskWriteBytesPerSec float64  `json:"disk_write_bytes_per_sec"`
	NetworkRxBytesPerSec float64  `json:"network_rx_bytes_per_sec"`
	NetworkTxBytesPerSec float64  `json:"network_tx_bytes_per_sec"`
}

// MetricsHistory is returned by the agent's metrics history endpoint.
type MetricsHistory struct {
	IntervalMS int            `json:"interval_ms"`
	MaxMinutes int            `json:"max_minutes"`
	Points     []MetricsPoint `json:"points"`
}

// ProcessInfo is a read-only process row. Full command-line arguments
// are deliberately not exposed because they commonly contain secrets.
type ProcessInfo struct {
	PID           int     `json:"pid"`
	Name          string  `json:"name"`
	Exe           string  `json:"exe,omitempty"`
	Service       string  `json:"service,omitempty"`
	State         string  `json:"state"`
	CPUPercent    float64 `json:"cpu_percent"`
	MemoryBytes   uint64  `json:"memory_bytes"`
	MemoryPercent float64 `json:"memory_percent"`
	Threads       int     `json:"threads"`
	StartedAt     int64   `json:"started_at,omitempty"`
	UptimeSeconds int64   `json:"uptime_seconds"`
}

// ProcessList is one page of sampled processes.
type ProcessList struct {
	Timestamp      int64         `json:"timestamp"`
	SampleWindowMS int64         `json:"sample_window_ms"`
	Total          int           `json:"total"`
	Processes      []ProcessInfo `json:"processes"`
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
