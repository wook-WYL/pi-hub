// Package server is the PC-side HTTP/WebSocket service: it serves
// the embedded web UI, exposes the REST API, proxies Wi-Fi requests
// to discovered pi-agents, and bridges SSH terminals.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wook-WYL/pi-hub/internal/config"
	"github.com/wook-WYL/pi-hub/internal/discovery"
	"github.com/wook-WYL/pi-hub/internal/model"
	"github.com/wook-WYL/pi-hub/internal/sharer"
	"github.com/wook-WYL/pi-hub/internal/sshproxy"
	"github.com/wook-WYL/pi-hub/web"
)

// Options configures the PC server.
type Options struct {
	Listen        string
	ShareMode     string // netnat | ics
	KnownHosts    string
	HostKeyPolicy string
	Version       string
	DiscoveryPort int // default 45678; tests may override
	NoDiscovery   bool
	// Listener, when set, is served instead of binding Listen.
	// main uses it to bind (with port fallback) before opening the
	// browser, so startup failures are reported synchronously.
	Listener net.Listener
}

// Server is the PC-side service.
type Server struct {
	opts      Options
	cfg       *config.Store
	sharer    sharer.NetSharer
	discovery *discovery.Store
	ssh       *sshproxy.Handler
	mux       *http.ServeMux
	client    *http.Client

	mu          sync.Mutex
	watchCancel context.CancelFunc
	baseCtx     context.Context
}

// New builds a server around the given config store.
func New(opts Options, cfg *config.Store) *Server {
	if opts.Listen == "" {
		opts.Listen = "127.0.0.1:8080"
	}
	if opts.ShareMode == "" {
		opts.ShareMode = cfg.Get().ShareMode
	}
	if opts.HostKeyPolicy == "" {
		opts.HostKeyPolicy = cfg.Get().HostKeyPolicy
	}
	if opts.KnownHosts == "" {
		opts.KnownHosts = cfg.Get().KnownHosts
	}
	s := &Server{
		opts:      opts,
		cfg:       cfg,
		sharer:    sharer.New(opts.ShareMode),
		discovery: discovery.NewStore(),
		ssh:       sshproxy.NewHandler(opts.KnownHosts, opts.HostKeyPolicy),
	}
	// Direct-link traffic must explicitly use the local address of the
	// downlink subnet. On multi-homed Windows hosts (notably Windows 11
	// builds with a default Wi-Fi route) the OS may otherwise send a
	// packet for the 192.168.137.0/24 Ethernet subnet via the Wi-Fi
	// default gateway, even though a correct on-link route is present.
	// Binding the source to the downlink's IPv4 address keeps DHCP,
	// discovery probes, agent HTTP and SSH on the cable.
	s.client = &http.Client{Transport: &http.Transport{
		Proxy:               nil,
		DialContext:         s.dialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
	}}
	s.discovery.DialTCP = s.dialTCP
	s.ssh.Dialer = s.dialTCP
	s.routes()
	return s
}

// directLocalIP returns the local IPv4 address of the configured
// downlink subnet when target belongs to it. It lets Pi-Hub explicitly
// bind traffic that must use the direct cable instead of leaving the
// choice to the OS routing table.
func (s *Server) directLocalIP(target net.IP) net.IP {
	target4 := target.To4()
	if target4 == nil {
		return nil
	}
	cfg := s.cfg.Get()
	downlink := cfg.Downlink
	if st := s.sharer.Status(); st.Active && st.Downlink != "" {
		downlink = st.Downlink
	}
	if downlink == "" {
		return nil
	}
	ifc, err := net.InterfaceByName(downlink)
	if err != nil {
		return nil
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		local := ipnet.IP.To4()
		if local == nil || local.IsUnspecified() || local.IsLinkLocalUnicast() {
			continue
		}
		if ipnet.Contains(target4) && !local.Equal(target4) {
			return local
		}
	}
	return nil
}

// mergeNeighborEntries limits ARP/neighbor sightings to the configured
// downlink adapter. Get-NetNeighbor returns every adapter, including
// the Wi-Fi upstream gateway and VMware host-only networks; merging all
// of them produced bogus "unknown" device cards. If a fallback parser
// cannot report an adapter name, the address must still belong to the
// downlink's IPv4 subnet.
func (s *Server) mergeNeighborEntries(entries []discovery.ARPEntry) {
	cfg := s.cfg.Get()
	downlink := cfg.Downlink
	if st := s.sharer.Status(); st.Active && st.Downlink != "" {
		downlink = st.Downlink
	}
	filtered := make([]discovery.ARPEntry, 0, len(entries))
	for _, e := range entries {
		if e.Interface != "" {
			if downlink == "" || !strings.EqualFold(e.Interface, downlink) {
				continue
			}
		} else {
			if downlink == "" || s.directLocalIP(net.ParseIP(e.IP)) == nil {
				continue
			}
		}
		filtered = append(filtered, e)
	}
	if len(filtered) > 0 {
		s.discovery.MergeARP(filtered)
	}
}

func (s *Server) dialTCP(network, addr string, timeout time.Duration) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if target := net.ParseIP(host); target != nil {
			if local := s.directLocalIP(target); local != nil {
				d.LocalAddr = &net.TCPAddr{IP: local}
			}
		}
	}
	return d.Dial(network, addr)
}

func (s *Server) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		if target := net.ParseIP(host); target != nil {
			if local := s.directLocalIP(target); local != nil {
				d.LocalAddr = &net.TCPAddr{IP: local}
			}
		}
	}
	return d.DialContext(ctx, network, addr)
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return securityHeaders(s.mux) }

// Discovery exposes the device store (tests / integration).
func (s *Server) Discovery() *discovery.Store { return s.discovery }

func (s *Server) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/interfaces", s.handleInterfaces)
	mux.HandleFunc("GET /api/devices", s.handleDevices)
	mux.HandleFunc("POST /api/devices/manual", s.handleManualDevice)
	mux.HandleFunc("GET /api/config", s.handleGetConfig)
	mux.HandleFunc("PUT /api/config", s.handlePutConfig)
	mux.HandleFunc("POST /api/share/config", s.handleShareConfig)
	mux.HandleFunc("POST /api/share/start", s.handleShareEnable)
	mux.HandleFunc("POST /api/share/stop", s.handleShareDisable)
	mux.HandleFunc("POST /api/share/enable", s.handleShareEnable)   // alias
	mux.HandleFunc("POST /api/share/disable", s.handleShareDisable) // alias
	mux.HandleFunc("GET /ws/events", s.handleEvents)
	mux.HandleFunc("GET /api/share/leases", s.handleLeases)
	mux.HandleFunc("GET /api/devices/{target}/wifi/scan", s.agentProxy("/api/wifi/scan", 35*time.Second))
	mux.HandleFunc("POST /api/devices/{target}/wifi/connect", s.agentProxy("/api/wifi/connect", 90*time.Second))
	mux.HandleFunc("GET /api/devices/{target}/wifi/saved", s.agentProxy("/api/wifi/saved", 20*time.Second))
	mux.HandleFunc("DELETE /api/devices/{target}/wifi/saved", s.agentProxy("/api/wifi/saved", 20*time.Second))
	mux.HandleFunc("POST /api/devices/{target}/wifi/saved/connect", s.agentProxy("/api/wifi/saved/connect", 90*time.Second))
	mux.HandleFunc("GET /api/devices/{target}/metrics", s.agentProxy("/api/metrics", 5*time.Second))
	mux.HandleFunc("GET /api/devices/{target}/metrics/history", s.agentProxy("/api/metrics/history", 5*time.Second))
	mux.HandleFunc("GET /api/devices/{target}/processes", s.agentProxy("/api/processes", 10*time.Second))
	mux.Handle("GET /ws/ssh", s.ssh)

	static, err := fs.Sub(web.FS, ".")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(static))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
			writeErr(w, http.StatusNotFound, "not_found", "no such API endpoint: "+r.URL.Path)
			return
		}
		// Serve index.html directly: http.FileServer would 301
		// /index.html -> ./ which loops through this handler.
		serveIndex := r.URL.Path == "/" || r.URL.Path == "/index.html"
		if !serveIndex {
			if _, err := fs.Stat(static, strings.TrimPrefix(r.URL.Path, "/")); err != nil {
				if !strings.Contains(r.URL.Path, ".") {
					serveIndex = true // SPA-style fallback
				}
			}
		}
		if serveIndex {
			data, err := fs.ReadFile(static, "index.html")
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "static_error", err.Error())
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
	s.mux = mux
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		// Same-origin only; no CORS headers are emitted on purpose.
		// 'unsafe-inline' for styles is needed by xterm.js.
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self' https://cdn.jsdelivr.net; style-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; "+
				"img-src 'self' data:; connect-src 'self' ws: wss:; font-src 'self'")
		next.ServeHTTP(w, r)
	})
}

// Run starts discovery, background maintenance and the HTTP server.
func (s *Server) Run(ctx context.Context) error {
	s.mu.Lock()
	s.baseCtx = ctx
	s.mu.Unlock()
	if !s.opts.NoDiscovery {
		go func() {
			if err := s.discovery.Listen(ctx, s.opts.DiscoveryPort); err != nil {
				log.Printf("discovery: %v", err)
			}
		}()
	}
	go s.maintenanceLoop(ctx)
	s.restartLinkWatcher(ctx)

	srv := &http.Server{
		Addr:              s.opts.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		var err error
		if s.opts.Listener != nil {
			log.Printf("Pi-Hub PC server listening on http://%s", s.opts.Listener.Addr())
			err = srv.Serve(s.opts.Listener)
		} else {
			log.Printf("Pi-Hub PC server listening on http://%s", s.opts.Listen)
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// maintenanceLoop merges DHCP leases and probes SSH reachability.
func (s *Server) maintenanceLoop(ctx context.Context) {
	leaseTicker := time.NewTicker(5 * time.Second)
	sshTicker := time.NewTicker(15 * time.Second)
	probeTicker := time.NewTicker(30 * time.Second)
	defer leaseTicker.Stop()
	defer sshTicker.Stop()
	defer probeTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-leaseTicker.C:
			if leases, err := s.sharer.GetLeases(s.cfg.Get().Downlink); err == nil && len(leases) > 0 {
				s.discovery.MergeLeases(leases)
			}
			if entries, err := discovery.ScanARP(ctx); err == nil && len(entries) > 0 {
				s.mergeNeighborEntries(entries)
			}
		case <-probeTicker.C:
			// Controlled ARP discovery on the sharing subnet only,
			// so silent devices appear in the neighbor table.
			if st := s.sharer.Status(); st.Active && st.Subnet != "" {
				_ = discovery.ProbeSubnet(ctx, st.Subnet)
			}
			s.scanShareSubnetAgents(ctx)
		case <-sshTicker.C:
			s.discovery.ProbeSSH(ctx)
			s.probeAgents(ctx)
		}
	}
}

// restartLinkWatcher (re)starts cable plug/unplug watching for the
// configured downlink. With auto-share on, plugging in enables
// sharing (never forced past a detected router) and unplugging
// disables it.
func (s *Server) restartLinkWatcher(ctx context.Context) {
	if ctx == nil || ctx == context.Background() {
		s.mu.Lock()
		if s.baseCtx != nil {
			ctx = s.baseCtx
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	if s.watchCancel != nil {
		s.watchCancel()
		s.watchCancel = nil
	}
	cfg := s.cfg.Get()
	if cfg.Downlink == "" {
		s.mu.Unlock()
		return
	}
	watchCtx, cancel := context.WithCancel(ctx)
	s.watchCancel = cancel
	s.mu.Unlock()

	downlink := cfg.Downlink
	go s.sharer.WatchLink(watchCtx, downlink, func(up bool) {
		s.onLinkChange(downlink, up)
	})
}

// onLinkChange implements the optional plug/unplug automation. It must
// be a no-op when auto_share is off: a manual sharing session should
// survive a brief cable/Pi reboot (otherwise the DHCP server is torn
// down exactly when the device is trying to renew its lease).
func (s *Server) onLinkChange(downlink string, up bool) {
	cfg := s.cfg.Get()
	if cfg.Downlink != downlink || !cfg.AutoShare {
		return
	}
	if up && !s.sharer.Status().Active {
		log.Printf("link up on %s, auto-enabling share", downlink)
		if _, err := s.sharer.EnableShare(context.Background(), cfg.Uplink, downlink, false); err != nil {
			log.Printf("auto-share enable: %v", err)
		}
	}
	if !up && s.sharer.Status().Active {
		log.Printf("link down on %s, disabling share", downlink)
		if err := s.sharer.DisableShare(context.Background(), downlink); err != nil {
			log.Printf("auto-share disable: %v", err)
		}
	}
}

// --- helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, model.Err(code, msg))
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	if err := dec.Decode(dst); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// --- handlers ---

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.OK(s.statusPayload()))
}

// statusPayload is shared by GET /api/status and /ws/events.
// share_state uses the spec vocabulary: idle|sharing|router_detected|error.
func (s *Server) statusPayload() map[string]any {
	share := s.sharer.Status()
	cfg := s.cfg.Get()
	shareState := "idle"
	switch {
	case share.Active:
		shareState = "sharing"
	case share.Status == model.ShareStatusRouterDetected:
		shareState = "router_detected"
	case share.Status == model.ShareStatusError:
		shareState = "error"
	}
	uplink, downlink := share.Uplink, share.Downlink
	if uplink == "" {
		uplink = cfg.Uplink
	}
	if downlink == "" {
		downlink = cfg.Downlink
	}
	shareError := ""
	if share.Status == model.ShareStatusError {
		shareError = share.Message
	}
	return map[string]any{
		"version":     s.opts.Version,
		"platform":    runtime.GOOS,
		"listen":      s.opts.Listen,
		"privilege":   s.sharer.Privilege(),
		"elevated":    s.sharer.Privilege().Elevated,
		"share":       share,
		"share_state": shareState,
		"uplink":      uplink,
		"downlink":    downlink,
		"auto_share":  cfg.AutoShare,
		"share_mode":  cfg.ShareMode,
		"error":       shareError,
		"config":      cfg,
		"config_path": s.cfg.Path(),
	}
}

type shareConfigRequest struct {
	Uplink    string `json:"uplink"`
	Downlink  string `json:"downlink"`
	AutoShare *bool  `json:"auto_share"`
	ShareMode string `json:"share_mode"`
}

// handleShareConfig saves and applies {uplink, downlink, auto_share,
// share_mode}. Switching share_mode recreates the backend and is
// refused while sharing is active (stop sharing first).
func (s *Server) handleShareConfig(w http.ResponseWriter, r *http.Request) {
	var req shareConfigRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ShareMode != "" && req.ShareMode != "netnat" && req.ShareMode != "ics" {
		writeErr(w, http.StatusBadRequest, "bad_request", "share_mode must be netnat or ics")
		return
	}
	if req.Uplink != "" && req.Uplink == req.Downlink {
		writeErr(w, http.StatusBadRequest, "bad_request", "uplink and downlink must differ")
		return
	}
	current := s.cfg.Get()
	modeChanged := req.ShareMode != "" && req.ShareMode != current.ShareMode
	if modeChanged && s.sharer.Status().Active {
		writeErr(w, http.StatusConflict, "share_active",
			"cannot switch share_mode while sharing is active; stop sharing first")
		return
	}
	err := s.cfg.Patch(func(c *config.Config) {
		if req.Uplink != "" {
			c.Uplink = req.Uplink
		}
		if req.Downlink != "" {
			c.Downlink = req.Downlink
		}
		if req.AutoShare != nil {
			c.AutoShare = *req.AutoShare
		}
		if req.ShareMode != "" {
			c.ShareMode = req.ShareMode
		}
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "config_error", err.Error())
		return
	}
	if modeChanged {
		s.mu.Lock()
		s.sharer = sharer.New(req.ShareMode)
		s.mu.Unlock()
	}
	s.restartLinkWatcher(context.Background())
	writeJSON(w, http.StatusOK, model.OK(s.statusPayload()))
}

var eventsUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		return err == nil && u.Host == r.Host
	},
}

// handleEvents pushes {"type":"state","status":{...},"devices":[...]}
// whenever the combined state changes (checked every 2s), plus an
// initial snapshot immediately on connect.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	ws, err := eventsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	// Detect client disconnect via a read pump.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()
	send := func() (string, error) {
		payload := map[string]any{
			"type":    "state",
			"status":  s.statusPayload(),
			"devices": s.discovery.List(),
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := ws.WriteMessage(websocket.TextMessage, data); err != nil {
			return "", err
		}
		return hex.EncodeToString(sum[:]), nil
	}
	lastHash, err := send()
	if err != nil {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-closed:
			return
		case <-r.Context().Done():
			return
		case <-ping.C:
			_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return
			}
		case <-ticker.C:
			// Only push on change: compare a hash of the would-be
			// payload without writing first.
			payload := map[string]any{
				"type":    "state",
				"status":  s.statusPayload(),
				"devices": s.discovery.List(),
			}
			data, err := json.Marshal(payload)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(data)
			hash := hex.EncodeToString(sum[:])
			if hash == lastHash {
				continue
			}
			_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := ws.WriteMessage(websocket.TextMessage, data); err != nil {
				return
			}
			lastHash = hash
		}
	}
}

func (s *Server) handleInterfaces(w http.ResponseWriter, r *http.Request) {
	ifaces, err := s.sharer.ListInterfaces()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "interfaces_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{"interfaces": ifaces}))
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	// Opportunistically refresh leases so a just-connected device
	// shows up without waiting for the maintenance tick.
	if leases, err := s.sharer.GetLeases(s.cfg.Get().Downlink); err == nil && len(leases) > 0 {
		s.discovery.MergeLeases(leases)
	}
	if entries, err := discovery.ScanARP(r.Context()); err == nil && len(entries) > 0 {
		s.mergeNeighborEntries(entries)
	}
	devices := s.discovery.List()
	if devices == nil {
		devices = []model.Device{}
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{"devices": devices}))
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.OK(s.cfg.Get()))
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	var incoming config.Config
	if !decodeJSON(w, r, &incoming) {
		return
	}
	current := s.cfg.Get()
	// Only preference fields are client-writable; listen/known-hosts
	// stay operator-controlled via flags.
	current.Uplink = incoming.Uplink
	current.Downlink = incoming.Downlink
	if incoming.ShareMode != "" {
		current.ShareMode = incoming.ShareMode
	}
	current.AutoShare = incoming.AutoShare
	if incoming.HostKeyPolicy != "" {
		current.HostKeyPolicy = incoming.HostKeyPolicy
	}
	if incoming.SSHUser != "" {
		current.SSHUser = incoming.SSHUser
	}
	if incoming.Theme != "" {
		current.Theme = incoming.Theme
	}
	if err := s.cfg.Update(current); err != nil {
		writeErr(w, http.StatusInternalServerError, "config_error", err.Error())
		return
	}
	s.restartLinkWatcher(context.Background())
	writeJSON(w, http.StatusOK, model.OK(s.cfg.Get()))
}

type shareEnableRequest struct {
	Uplink   string `json:"uplink"`
	Downlink string `json:"downlink"`
	Force    bool   `json:"force"`
}

func (s *Server) handleShareEnable(w http.ResponseWriter, r *http.Request) {
	var req shareEnableRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	cfg := s.cfg.Get()
	if req.Uplink == "" {
		req.Uplink = cfg.Uplink
	}
	if req.Downlink == "" {
		req.Downlink = cfg.Downlink
	}
	info, err := s.sharer.EnableShare(r.Context(), req.Uplink, req.Downlink, req.Force)
	if err != nil {
		if errors.Is(err, sharer.ErrRouterDetected) {
			writeJSON(w, http.StatusConflict,
				model.ErrData("router_detected", info.Message, info))
			return
		}
		if errors.Is(err, sharer.ErrUnsupported) {
			writeJSON(w, http.StatusNotImplemented,
				model.ErrData("unsupported_platform", err.Error(), info))
			return
		}
		writeJSON(w, http.StatusBadGateway,
			model.ErrData("share_enable_failed", err.Error(), info))
		return
	}
	// Remember the working selection.
	_ = s.cfg.Patch(func(c *config.Config) {
		c.Uplink = req.Uplink
		c.Downlink = req.Downlink
	})
	s.restartLinkWatcher(context.Background())
	writeJSON(w, http.StatusOK, model.OK(info))
}

func (s *Server) handleShareDisable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Downlink string `json:"downlink"`
	}
	// Body is optional.
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req)
	if req.Downlink == "" {
		req.Downlink = s.cfg.Get().Downlink
	}
	if err := s.sharer.DisableShare(r.Context(), req.Downlink); err != nil {
		if errors.Is(err, sharer.ErrUnsupported) {
			writeErr(w, http.StatusNotImplemented, "unsupported_platform", err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, "share_disable_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, model.OK(s.sharer.Status()))
}

func (s *Server) handleLeases(w http.ResponseWriter, r *http.Request) {
	leases, err := s.sharer.GetLeases(s.cfg.Get().Downlink)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "leases_error", err.Error())
		return
	}
	if leases == nil {
		leases = []model.Lease{}
	}
	writeJSON(w, http.StatusOK, model.OK(map[string]any{"leases": leases}))
}

// agentProxy forwards a Wi-Fi request to a device's pi-agent:
//
//	/api/devices/{ip}/wifi/...?port=18080   (spec form)
//	/api/devices/{device_id}/wifi/...       (accepted alias)
//
// SSRF guard: the target IP must be private/loopback/link-local AND
// either belong to a discovered device or lie inside the currently
// active sharing subnet. The port is bounded to 1-65535. Arbitrary
// URLs/IPs from the client are never honoured.
func (s *Server) agentProxy(agentPath string, timeout time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target := r.PathValue("target")
		var ip net.IP
		port := 18080
		if parsed := net.ParseIP(target); parsed != nil {
			ip = parsed
		} else if device, ok := s.discovery.Get(target); ok {
			ip = net.ParseIP(device.AgentIP())
			if device.AgentPort > 0 {
				port = device.AgentPort
			}
		} else {
			writeErr(w, http.StatusNotFound, "device_not_found",
				"device not discovered (yet): "+target+" — check the cable and that pi-agent is running")
			return
		}
		if p := r.URL.Query().Get("port"); p != "" {
			v, err := strconv.Atoi(p)
			if err != nil || v < 1 || v > 65535 {
				writeErr(w, http.StatusBadRequest, "bad_request", "port must be 1-65535")
				return
			}
			port = v
		}
		if ip == nil || !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			writeErr(w, http.StatusBadGateway, "bad_agent_address",
				fmt.Sprintf("refusing to proxy to non-private agent address %q", target))
			return
		}
		if !s.isKnownDeviceIP(ip) && !s.inShareSubnet(ip) && !inKnownShareSubnet(ip) {
			writeErr(w, http.StatusForbidden, "unknown_device_ip",
				fmt.Sprintf("%s is not a discovered device and not in the active sharing subnet; refusing to proxy", ip))
			return
		}
		targetURL := url.URL{
			Scheme: "http",
			Host:   net.JoinHostPort(ip.String(), strconv.Itoa(port)),
			Path:   agentPath,
		}
		// Forward query params except our own "port".
		q := r.URL.Query()
		q.Del("port")
		targetURL.RawQuery = q.Encode()
		var body io.Reader
		if r.Body != nil {
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
			if err != nil {
				writeErr(w, http.StatusBadRequest, "bad_request", "read body: "+err.Error())
				return
			}
			if len(data) > 0 {
				body = bytes.NewReader(data)
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, r.Method, targetURL.String(), body)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "proxy_error", err.Error())
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		// Forward the agent token the user typed in the UI; it is
		// never stored server-side. Accept Authorization: Bearer
		// (spec) or X-PiHub-Token, forward as Bearer.
		if auth := r.Header.Get("Authorization"); auth != "" {
			req.Header.Set("Authorization", auth)
		} else if token := r.Header.Get("X-PiHub-Token"); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-PiHub-Token", token)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "agent_unreachable",
				fmt.Sprintf("cannot reach pi-agent at %s: %v (is pi-agent installed and running on the device? see README)", targetURL.Host, err))
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			writeErr(w, http.StatusBadGateway, "agent_unreachable", "read agent response: "+err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(data)
	}
}

func (s *Server) isKnownDeviceIP(ip net.IP) bool {
	for _, d := range s.discovery.List() {
		for _, candidate := range []string{d.SourceIP, d.EthIP, d.WlanIP} {
			if candidate != "" && ip.Equal(net.ParseIP(candidate)) {
				return true
			}
		}
	}
	return false
}

func (s *Server) inShareSubnet(ip net.IP) bool {
	st := s.sharer.Status()
	if !st.Active || st.Subnet == "" {
		return false
	}
	_, ipnet, err := net.ParseCIDR(st.Subnet)
	return err == nil && ipnet.Contains(ip)
}

// inKnownShareSubnet reports whether ip is in one of Pi-Hub's fixed
// sharing subnets (Windows 192.168.137.0/24, Linux 10.42.0.0/24),
// so agent proxying still works when the user enabled Windows ICS
// manually instead of through Pi-Hub.
func inKnownShareSubnet(ip net.IP) bool {
	for _, cidr := range []string{"192.168.137.0/24", "10.42.0.0/24"} {
		_, ipnet, err := net.ParseCIDR(cidr)
		if err == nil && ipnet.Contains(ip) {
			return true
		}
	}
	return false
}

// probeAgents HTTP-probes /healthz on known devices that have not
// been recognised as agents yet. UDP heartbeats can be blocked by
// the Windows firewall (direct-cable networks are "Public" profile),
// while outbound HTTP to the device works fine.
func (s *Server) probeAgents(ctx context.Context) {
	for _, d := range s.discovery.List() {
		if d.HasAgent {
			continue
		}
		ip := d.EthIP
		if ip == "" {
			ip = d.WlanIP
		}
		if ip == "" {
			continue
		}
		port := d.AgentPort
		if port <= 0 {
			port = 18080
		}
		url := "http://" + net.JoinHostPort(ip, strconv.Itoa(port)) + "/healthz"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			continue
		}
		reqCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		resp, err := s.client.Do(req.WithContext(reqCtx))
		cancel()
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			s.discovery.MarkAgent(ip, port)
		}
	}
}

// probeAgentAt checks /healthz (and /api/info for hostname/model
// when unauthenticated) at ip:port and upserts the device.
func (s *Server) probeAgentAt(ctx context.Context, ip string, port int) bool {
	if port <= 0 {
		port = 18080
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	base := "http://" + net.JoinHostPort(ip, strconv.Itoa(port))
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	hostname, modelName, ethMAC := "", "", ""
	if req2, err := http.NewRequestWithContext(probeCtx, http.MethodGet, base+"/api/info", nil); err == nil {
		if resp2, err := s.client.Do(req2); err == nil {
			var env struct {
				Data struct {
					Hostname string `json:"hostname"`
					Model    string `json:"model"`
					EthMAC   string `json:"eth_mac"`
				} `json:"data"`
			}
			_ = json.NewDecoder(io.LimitReader(resp2.Body, 64<<10)).Decode(&env)
			resp2.Body.Close()
			hostname, modelName, ethMAC = env.Data.Hostname, env.Data.Model, env.Data.EthMAC
		}
	}
	s.discovery.UpsertProbedAgent(ip, hostname, modelName, ethMAC, port)
	return true
}

// shareProbeCIDR returns the IPv4 /24 that corresponds to the current
// direct-link sharing subnet. Probing is deliberately limited to that
// subnet: scanning both 192.168.137.0/24 and 10.42.0.0/24 regardless
// of platform flooded the Wi-Fi uplink with unroutable SYNs and could
// make unrelated WLAN hosts appear as devices.
func (s *Server) shareProbeCIDR() string {
	if st := s.sharer.Status(); st.Active && st.Subnet != "" {
		if _, ipnet, err := net.ParseCIDR(st.Subnet); err == nil {
			if ones, bits := ipnet.Mask.Size(); bits == 32 && ones == 24 {
				return ipnet.String()
			}
		}
	}
	cfg := s.cfg.Get()
	if cfg.Downlink == "" {
		return ""
	}
	ifc, err := net.InterfaceByName(cfg.Downlink)
	if err != nil || ifc.Flags&net.FlagUp == 0 {
		return ""
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipnet.IP.To4()
		ones, bits := ipnet.Mask.Size()
		if ip4 != nil && bits == 32 && ones == 24 && ip4.IsPrivate() {
			return ipnet.String()
		}
	}
	return ""
}

// scanShareSubnetAgents actively HTTP-probes the sharing /24 for
// pi-agents when none is known online yet. This makes the device card
// appear even if UDP heartbeats are firewalled and sharing was enabled
// manually via Windows ICS.
func (s *Server) scanShareSubnetAgents(ctx context.Context) {
	for _, d := range s.discovery.List() {
		if d.HasAgent && d.Online {
			return // already have a live agent; heartbeats/probes suffice
		}
	}
	cidr := s.shareProbeCIDR()
	if cidr == "" {
		return
	}
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return
	}
	base := ipnet.IP.To4()
	if base == nil {
		return
	}
	sem := make(chan struct{}, 32)
	var wg sync.WaitGroup
	for i := 2; i <= 254; i++ {
		ip := net.IPv4(base[0], base[1], base[2], byte(i)).String()
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			s.probeAgentAt(ctx, ip, 18080)
		}(ip)
	}
	wg.Wait()
}

// handleManualDevice registers a manually entered device IP: probes
// its agent and upserts a device card so it shows in the list.
func (s *Server) handleManualDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IP   string `json:"ip"`
		Port int    `json:"port"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ip := net.ParseIP(strings.TrimSpace(body.IP))
	if ip == nil || !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
		writeErr(w, http.StatusBadRequest, "bad_request", "ip must be a private IPv4 address")
		return
	}
	found := s.probeAgentAt(r.Context(), ip.String(), body.Port)
	writeJSON(w, http.StatusOK, model.OK(map[string]any{
		"ip": ip.String(), "agent_found": found,
	}))
}
