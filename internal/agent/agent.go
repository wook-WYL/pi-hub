// Package agent implements pi-agent: the small daemon that runs on
// the Raspberry Pi / embedded device. It broadcasts a UDP heartbeat
// every 3 seconds so the PC can discover it, and serves an HTTP API
// for status and Wi-Fi provisioning (via nmcli only).
package agent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wook-WYL/pi-hub/internal/discovery"
	"github.com/wook-WYL/pi-hub/internal/model"
	"github.com/wook-WYL/pi-hub/internal/sharer"
	"github.com/wook-WYL/pi-hub/internal/sysmon"
	"github.com/wook-WYL/pi-hub/internal/wifi"
)

// Config configures the agent.
type Config struct {
	ListenAddr    string        // default ":18080"
	Token         string        // optional; empty = no auth
	BroadcastPort int           // default 45678
	Interval      time.Duration // default 3s
	NoBroadcast   bool
	DeviceID      string // optional override
	Wifi          *wifi.Client
}

// Agent is the pi-agent daemon.
type Agent struct {
	cfg     Config
	started time.Time
	mux     *http.ServeMux
	metrics *sysmon.Collector

	mu       sync.Mutex
	deviceID string
}

// New builds an agent.
func New(cfg Config) *Agent {
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":18080"
	}
	if cfg.BroadcastPort <= 0 {
		cfg.BroadcastPort = discovery.HeartbeatPort
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 3 * time.Second
	}
	if cfg.Wifi == nil {
		cfg.Wifi = wifi.New()
	}
	a := &Agent{cfg: cfg, started: time.Now(), metrics: sysmon.NewCollector()}
	a.metrics.Sample() // prime the first sample; CPU deltas become meaningful on the next tick
	a.mux = http.NewServeMux()
	a.mux.HandleFunc("GET /healthz", a.handleHealth)
	a.mux.Handle("GET /api/info", a.auth(http.HandlerFunc(a.handleStatus)))
	a.mux.Handle("GET /api/status", a.auth(http.HandlerFunc(a.handleStatus))) // alias
	a.mux.Handle("GET /api/wifi/scan", a.auth(http.HandlerFunc(a.handleScan)))
	a.mux.Handle("POST /api/wifi/connect", a.auth(http.HandlerFunc(a.handleConnect)))
	a.mux.Handle("GET /api/wifi/saved", a.auth(http.HandlerFunc(a.handleSaved)))
	a.mux.Handle("DELETE /api/wifi/saved", a.auth(http.HandlerFunc(a.handleDeleteSaved)))
	a.mux.Handle("POST /api/wifi/saved/connect", a.auth(http.HandlerFunc(a.handleSavedConnect)))
	a.mux.Handle("GET /api/metrics", a.auth(http.HandlerFunc(a.handleMetrics)))
	a.mux.Handle("GET /api/metrics/history", a.auth(http.HandlerFunc(a.handleMetricsHistory)))
	a.mux.Handle("GET /api/processes", a.auth(http.HandlerFunc(a.handleProcesses)))
	return a
}

// Handler returns the HTTP handler (for tests / embedding).
func (a *Agent) Handler() http.Handler { return a.mux }

// Port returns the configured listen port.
func (a *Agent) Port() int {
	_, port, err := net.SplitHostPort(a.cfg.ListenAddr)
	if err != nil {
		return 18080
	}
	var p int
	fmt.Sscanf(port, "%d", &p)
	if p <= 0 {
		return 18080
	}
	return p
}

// Run serves HTTP and broadcasts heartbeats until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	srv := &http.Server{
		Addr:              a.cfg.ListenAddr,
		Handler:           a.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("pi-agent listening on %s (token_required=%v)", a.cfg.ListenAddr, a.cfg.Token != "")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if !a.cfg.NoBroadcast {
		go a.broadcastLoop(ctx)
	}
	go a.metricsLoop(ctx)
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// --- identity / status collection ---

func (a *Agent) id() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.deviceID != "" {
		return a.deviceID
	}
	if a.cfg.DeviceID != "" {
		a.deviceID = a.cfg.DeviceID
		return a.deviceID
	}
	// Stable across reboots: machine-id if present, else eth MAC.
	if data, err := os.ReadFile("/etc/machine-id"); err == nil {
		id := strings.TrimSpace(string(data))
		if len(id) >= 8 {
			a.deviceID = "rpi-" + id[:8]
			return a.deviceID
		}
	}
	if _, mac := ethInfo(); mac != "" {
		compact := strings.ReplaceAll(mac, ":", "")
		if len(compact) > 6 {
			compact = compact[len(compact)-6:]
		}
		a.deviceID = "rpi-" + compact
		return a.deviceID
	}
	sum := sha256.Sum256([]byte(hostname()))
	a.deviceID = "rpi-" + hex.EncodeToString(sum[:4])
	return a.deviceID
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "unknown"
	}
	return h
}

// ModelName reads the board model from device-tree / cpuinfo.
func ModelName() string {
	if data, err := os.ReadFile("/proc/device-tree/model"); err == nil {
		if m := strings.TrimRight(strings.TrimSpace(string(data)), "\x00"); m != "" {
			return strings.TrimRight(m, "\x00")
		}
	}
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			for _, key := range []string{"Model", "Hardware"} {
				if strings.HasPrefix(line, key) {
					if _, v, ok := strings.Cut(line, ":"); ok {
						if v = strings.TrimSpace(v); v != "" {
							return v
						}
					}
				}
			}
		}
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

// ethInfo returns the first up wired interface's IPv4 and MAC.
func ethInfo() (ip, mac string) {
	ifaces, err := sharer.ListInterfaces()
	if err != nil {
		return "", ""
	}
	for _, ifc := range ifaces {
		if ifc.Kind != "ethernet" {
			continue
		}
		if mac == "" {
			mac = ifc.MAC
		}
		if ifc.IsUp && len(ifc.IPs) > 0 {
			return ifc.IPs[0], ifc.MAC
		}
	}
	return "", mac
}

func wlanInfo(w *wifi.Client) (ip, ssid string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ssid, ip, _ = w.Current(ctx)
	if ip != "" {
		return ip, ssid
	}
	// nmcli unavailable/failed: fall back to interface addresses.
	ifaces, err := sharer.ListInterfaces()
	if err == nil {
		for _, ifc := range ifaces {
			if ifc.Kind == "wifi" && ifc.IsUp && len(ifc.IPs) > 0 {
				return ifc.IPs[0], ssid
			}
		}
	}
	return "", ssid
}

// Status collects the current device status.
func (a *Agent) Status() model.AgentStatus {
	ethIP, ethMAC := ethInfo()
	wlanIP, wlanSSID := wlanInfo(a.cfg.Wifi)
	ifaces, _ := sharer.ListInterfaces()
	wlanMAC := ""
	for _, ifc := range ifaces {
		if ifc.Kind == "wifi" {
			wlanMAC = ifc.MAC
			break
		}
	}
	return model.AgentStatus{
		DeviceID:      a.id(),
		Hostname:      hostname(),
		Model:         ModelName(),
		EthIP:         ethIP,
		EthMAC:        ethMAC,
		WlanIP:        wlanIP,
		WlanMAC:       wlanMAC,
		WlanSSID:      wlanSSID,
		AgentPort:     a.Port(),
		TokenRequired: a.cfg.Token != "",
		CPUTempC:      CPUTempC(),
		UptimeSeconds: UptimeSeconds(a.started),
		Interfaces:    ifaces,
		Timestamp:     time.Now().Unix(),
	}
}

func (a *Agent) heartbeat() model.Heartbeat {
	st := a.Status()
	return model.Heartbeat{
		DeviceID: st.DeviceID, Hostname: st.Hostname, Model: st.Model,
		EthIP: st.EthIP, EthMAC: st.EthMAC,
		WlanIP: st.WlanIP, WlanSSID: st.WlanSSID,
		AgentPort: st.AgentPort, TokenRequired: st.TokenRequired,
		Timestamp: time.Now().Unix(),
		Metrics:   a.metrics.Brief(),
	}
}

// metricsLoop drives the 2-second collector. History is kept in memory
// (last 10 minutes) and never persisted.
func (a *Agent) metricsLoop(ctx context.Context) {
	ticker := time.NewTicker(sysmon.SampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.metrics.Sample()
		}
	}
}

// CPUTempC reads the SoC temperature from Linux thermal sysfs
// (Raspberry Pi: /sys/class/thermal/thermal_zone0/temp, millidegrees).
// Returns nil when no sensor is readable — the API then reports
// "cpu_temp_c": null rather than a fabricated value.
func CPUTempC() *float64 {
	candidates := []string{"/sys/class/thermal/thermal_zone0/temp"}
	if matches, err := filepath.Glob("/sys/class/thermal/thermal_zone*/temp"); err == nil {
		candidates = append(candidates, matches...)
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
		if err != nil {
			continue
		}
		if v > 1000 { // millidegrees Celsius
			v /= 1000
		}
		if v > -50 && v < 150 {
			return &v
		}
	}
	return nil
}

// UptimeSeconds prefers the OS uptime from /proc/uptime and falls
// back to agent process uptime.
func UptimeSeconds(started time.Time) int64 {
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if v, err := strconv.ParseFloat(fields[0], 64); err == nil && v > 0 {
				return int64(v)
			}
		}
	}
	return int64(time.Since(started).Seconds())
}

// broadcastLoop sends the heartbeat to the broadcast address of every
// active IPv4 interface (plus the limited broadcast as a fallback).
func (a *Agent) broadcastLoop(ctx context.Context) {
	ticker := time.NewTicker(a.cfg.Interval)
	defer ticker.Stop()
	a.broadcastOnce() // announce immediately on startup
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.broadcastOnce()
		}
	}
}

func (a *Agent) broadcastOnce() {
	payload, err := json.Marshal(a.heartbeat())
	if err != nil {
		return
	}
	targets := map[string]bool{"255.255.255.255": true}
	if ifcs, err := net.Interfaces(); err == nil {
		for _, ifc := range ifcs {
			if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := ifc.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				ipnet, ok := addr.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipnet.IP.To4()
				if ip4 == nil {
					continue
				}
				mask := ipnet.Mask
				if len(mask) == 16 {
					mask = mask[12:]
				}
				if len(mask) != 4 {
					continue
				}
				bcast := net.IPv4(
					ip4[0]|^mask[0], ip4[1]|^mask[1],
					ip4[2]|^mask[2], ip4[3]|^mask[3])
				targets[bcast.String()] = true
			}
		}
	}
	conn, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		return
	}
	defer conn.Close()
	if uc, ok := conn.(*net.UDPConn); ok {
		_ = sharer.SetBroadcast(uc)
	}
	for target := range targets {
		dst := &net.UDPAddr{IP: net.ParseIP(target), Port: a.cfg.BroadcastPort}
		_, _ = conn.WriteTo(payload, dst)
	}
}

// --- HTTP handlers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, model.Err(code, msg))
}

func (a *Agent) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.Token != "" {
			provided := r.Header.Get("X-PiHub-Token")
			if provided == "" {
				if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
					provided = strings.TrimPrefix(auth, "Bearer ")
				}
			}
			if subtle.ConstantTimeCompare([]byte(provided), []byte(a.cfg.Token)) != 1 {
				writeErr(w, http.StatusUnauthorized, "unauthorized",
					"missing or wrong agent token (send header Authorization: Bearer <token>)")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *Agent) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.OK(map[string]any{
		"status": "ok", "device_id": a.id(), "token_required": a.cfg.Token != "",
	}))
}

func (a *Agent) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.OK(a.Status()))
}

func (a *Agent) wifiError(w http.ResponseWriter, err error) {
	if errors.Is(err, wifi.ErrUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "nmcli_unavailable", err.Error())
		return
	}
	writeErr(w, http.StatusBadGateway, "wifi_error", err.Error())
}

func (a *Agent) handleScan(w http.ResponseWriter, r *http.Request) {
	networks, err := a.cfg.Wifi.Scan(r.Context())
	if err != nil {
		a.wifiError(w, err)
		return
	}
	if networks == nil {
		networks = []model.WifiNetwork{}
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{"networks": networks}))
}

type connectRequest struct {
	SSID     string `json:"ssid"`
	Password string `json:"password,omitempty"`
}

func (a *Agent) handleConnect(w http.ResponseWriter, r *http.Request) {
	var req connectRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.SSID) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "ssid is required")
		return
	}
	result, err := a.cfg.Wifi.Connect(r.Context(), req.SSID, req.Password)
	if err != nil {
		a.wifiError(w, err)
		return
	}
	// Spec response shape: {"ok":true,"ssid":"...","wlan_ip":"..."}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "ssid": result.SSID, "wlan_ip": result.IP, "iface": result.Iface,
	})
}

func (a *Agent) handleSaved(w http.ResponseWriter, r *http.Request) {
	saved, err := a.cfg.Wifi.Saved(r.Context())
	if err != nil {
		a.wifiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{"saved": saved}))
}

func (a *Agent) handleDeleteSaved(w http.ResponseWriter, r *http.Request) {
	uuid := r.URL.Query().Get("uuid")
	name := r.URL.Query().Get("name")
	if uuid == "" && name == "" && r.Body != nil {
		var body struct {
			UUID string `json:"uuid"`
			Name string `json:"name"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
		uuid, name = body.UUID, body.Name
	}
	if uuid == "" && name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "uuid or name is required")
		return
	}
	if err := a.cfg.Wifi.Delete(r.Context(), uuid, name); err != nil {
		a.wifiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{"deleted": true}))
}

type savedConnectRequest struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// handleSavedConnect activates a saved Wi-Fi profile. No password is sent
// from the browser: NetworkManager uses the secrets stored in the profile.
func (a *Agent) handleSavedConnect(w http.ResponseWriter, r *http.Request) {
	var req savedConnectRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	req.UUID = strings.TrimSpace(req.UUID)
	req.Name = strings.TrimSpace(req.Name)
	if req.UUID == "" && req.Name == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "uuid or name is required")
		return
	}
	if len(req.UUID) > 128 || len(req.Name) > 256 {
		writeErr(w, http.StatusBadRequest, "bad_request", "uuid or name is too long")
		return
	}
	result, err := a.cfg.Wifi.ConnectSaved(r.Context(), req.UUID, req.Name)
	if err != nil {
		a.wifiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{
		"ssid": result.SSID, "wlan_ip": result.IP, "iface": result.Iface,
	}))
}

func (a *Agent) handleMetrics(w http.ResponseWriter, r *http.Request) {
	snap, ok := a.metrics.Latest()
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "metrics_unavailable", "metrics collector has not produced a sample yet")
		return
	}
	writeJSON(w, http.StatusOK, model.OK(snap))
}

func (a *Agent) handleMetricsHistory(w http.ResponseWriter, r *http.Request) {
	minutes := sysmon.MaxMinutes
	if raw := r.URL.Query().Get("minutes"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > sysmon.MaxMinutes {
			writeErr(w, http.StatusBadRequest, "bad_request", "minutes must be an integer between 1 and 10")
			return
		}
		minutes = v
	}
	writeJSON(w, http.StatusOK, model.OK(a.metrics.History(minutes)))
}

func (a *Agent) handleProcesses(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sortBy := q.Get("sort")
	if sortBy == "" {
		sortBy = "cpu"
	}
	if sortBy != "cpu" && sortBy != "mem" {
		writeErr(w, http.StatusBadRequest, "bad_request", "sort must be cpu or mem")
		return
	}
	limit := 30
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			writeErr(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 100")
			return
		}
		limit = v
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 || v > 100000 {
			writeErr(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
			return
		}
		offset = v
	}
	query := strings.TrimSpace(q.Get("q"))
	if len(query) > 128 {
		writeErr(w, http.StatusBadRequest, "bad_request", "query is too long")
		return
	}
	writeJSON(w, http.StatusOK, model.OK(a.metrics.Processes(sortBy, limit, offset, query)))
}
