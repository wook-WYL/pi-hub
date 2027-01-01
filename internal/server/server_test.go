package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wook-WYL/pi-hub/internal/config"
	"github.com/wook-WYL/pi-hub/internal/discovery"
	"github.com/wook-WYL/pi-hub/internal/model"
	"github.com/wook-WYL/pi-hub/internal/sharer"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Listen: "127.0.0.1:0", Version: "test", NoDiscovery: true}, cfg)
}

func do(t *testing.T, s *Server, method, path, body string) (int, model.APIResponse, string) {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var resp model.APIResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp, rec.Body.String()
}

func TestStatusDevicesAndIndex(t *testing.T) {
	s := testServer(t)
	code, resp, _ := do(t, s, "GET", "/api/status", "")
	if code != 200 || !resp.OK {
		t.Fatalf("status: %d %+v", code, resp)
	}
	code, resp, _ = do(t, s, "GET", "/api/devices", "")
	if code != 200 || !resp.OK {
		t.Fatalf("devices: %d %+v", code, resp)
	}
	code, _, raw := do(t, s, "GET", "/", "")
	if code != 200 || !strings.Contains(raw, "Pi-Hub") {
		t.Fatalf("index: %d %.100s", code, raw)
	}
	code, resp, _ = do(t, s, "GET", "/api/nope", "")
	if code != 404 || resp.OK {
		t.Fatalf("unknown api: %d %+v", code, resp)
	}
}

func TestConfigRoundTripViaAPI(t *testing.T) {
	s := testServer(t)
	code, resp, _ := do(t, s, "PUT", "/api/config",
		`{"uplink":"wlan0","downlink":"eth0","auto_share":true,"ssh_user":"pi"}`)
	if code != 200 || !resp.OK {
		t.Fatalf("put config: %d %+v", code, resp)
	}
	if got := s.cfg.Get(); got.Uplink != "wlan0" || got.Downlink != "eth0" || !got.AutoShare {
		t.Fatalf("config: %+v", got)
	}
}

func TestAgentProxyOnlyForDiscoveredDevices(t *testing.T) {
	s := testServer(t)
	// Unknown device: 404, no SSRF to arbitrary targets.
	code, resp, _ := do(t, s, "GET", "/api/devices/ghost/wifi/scan", "")
	if code != 404 || resp.Error == nil || resp.Error.Code != "device_not_found" {
		t.Fatalf("unknown device: %d %+v", code, resp)
	}
	// Discovered device with a public IP: refused.
	s.Discovery().IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-public", Hostname: "evil", EthIP: "8.8.8.8", AgentPort: 18080,
	}, "8.8.8.8")
	code, resp, _ = do(t, s, "GET", "/api/devices/rpi-public/wifi/scan", "")
	if code != 502 || resp.Error == nil || resp.Error.Code != "bad_agent_address" {
		t.Fatalf("public ip device: %d %+v", code, resp)
	}

	// Real (fake) agent on loopback: proxied, token forwarded.
	var gotToken string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-PiHub-Token")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"data":{"networks":[{"ssid":"Home","signal":80}]}}`)
	}))
	defer fake.Close()
	var port int
	fmt.Sscanf(strings.TrimPrefix(fake.URL, "http://127.0.0.1:"), "%d", &port)
	s.Discovery().IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-fake", Hostname: "raspberrypi", EthIP: "127.0.0.1", AgentPort: port,
	}, "127.0.0.1")

	req := httptest.NewRequest("GET", "/api/devices/rpi-fake/wifi/scan", nil)
	req.Header.Set("X-PiHub-Token", "tok123")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Home") {
		t.Fatalf("proxy scan: %d %s", rec.Code, rec.Body.String())
	}
	if gotToken != "tok123" {
		t.Fatalf("token not forwarded: %q", gotToken)
	}
}

func TestShareConfigAndStatusShape(t *testing.T) {
	s := testServer(t)
	code, resp, raw := do(t, s, "POST", "/api/share/config",
		`{"uplink":"wlan0","downlink":"eth0","auto_share":true,"share_mode":"ics"}`)
	if code != 200 || !resp.OK {
		t.Fatalf("share/config: %d %s", code, raw)
	}
	if got := s.cfg.Get(); got.Uplink != "wlan0" || got.ShareMode != "ics" || !got.AutoShare {
		t.Fatalf("config after share/config: %+v", got)
	}
	code, _, raw = do(t, s, "GET", "/api/status", "")
	if code != 200 {
		t.Fatalf("status: %d", code)
	}
	for _, key := range []string{`"share_state"`, `"uplink"`, `"downlink"`, `"auto_share"`, `"elevated"`, `"platform"`} {
		if !strings.Contains(raw, key) {
			t.Fatalf("status missing %s: %s", key, raw)
		}
	}
	// Bad share_mode rejected.
	code, _, _ = do(t, s, "POST", "/api/share/config", `{"share_mode":"bogus"}`)
	if code != 400 {
		t.Fatalf("bogus share_mode: %d", code)
	}
}

func TestAgentProxyByIP(t *testing.T) {
	s := testServer(t)
	// Unknown private IP outside the known share subnets, sharing
	// inactive: refused (SSRF guard). IPs inside 192.168.137.0/24 /
	// 10.42.0.0/24 are allowed so manual-ICS setups still work.
	code, resp, _ := do(t, s, "GET", "/api/devices/192.168.50.42/wifi/scan?port=18080", "")
	if code != 403 || resp.Error == nil || resp.Error.Code != "unknown_device_ip" {
		t.Fatalf("unknown ip proxy: %d %+v", code, resp)
	}
	// Bad port rejected.
	s.Discovery().IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-ip", Hostname: "pi", EthIP: "127.0.0.1", AgentPort: 18080,
	}, "127.0.0.1")
	code, _, _ = do(t, s, "GET", "/api/devices/127.0.0.1/wifi/scan?port=99999", "")
	if code != 400 {
		t.Fatalf("bad port: %d", code)
	}
	// Discovered IP + explicit port reaches the (fake) agent.
	var gotAuth string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"ok":true,"data":{"networks":[]}}`)
	}))
	defer fake.Close()
	var port int
	fmt.Sscanf(strings.TrimPrefix(fake.URL, "http://127.0.0.1:"), "%d", &port)
	req := httptest.NewRequest("GET", fmt.Sprintf("/api/devices/127.0.0.1/wifi/scan?port=%d", port), nil)
	req.Header.Set("Authorization", "Bearer tok-abc")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("ip proxy: %d %s", rec.Code, rec.Body.String())
	}
	if gotAuth != "Bearer tok-abc" {
		t.Fatalf("bearer not forwarded: %q", gotAuth)
	}
}

func TestMetricsProxyForwardsAllowedQuery(t *testing.T) {
	s := testServer(t)
	var gotPath, gotQuery, gotToken string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotToken = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		fmt.Fprint(w, `{"ok":true,"data":{"points":[],"total":0,"processes":[]}}`)
	}))
	defer fake.Close()
	var port int
	fmt.Sscanf(strings.TrimPrefix(fake.URL, "http://127.0.0.1:"), "%d", &port)
	s.Discovery().IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-metrics", Hostname: "pi", EthIP: "127.0.0.1", AgentPort: port,
	}, "127.0.0.1")
	for _, tc := range []struct{ api, wantPath, wantQuery string }{
		{"/api/devices/rpi-metrics/metrics?port=" + fmt.Sprint(port), "/api/metrics", ""},
		{fmt.Sprintf("/api/devices/rpi-metrics/metrics/history?minutes=5&port=%d", port), "/api/metrics/history", "minutes=5"},
		{fmt.Sprintf("/api/devices/rpi-metrics/processes?sort=mem&limit=20&offset=20&q=python&port=%d", port), "/api/processes", "limit=20&offset=20&q=python&sort=mem"},
	} {
		gotPath, gotQuery = "", ""
		req := httptest.NewRequest(http.MethodGet, tc.api, nil)
		req.Header.Set("Authorization", "Bearer tok-metrics")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", tc.api, rec.Code, rec.Body.String())
		}
		if gotPath != tc.wantPath || gotQuery != tc.wantQuery || gotToken != "Bearer tok-metrics" {
			t.Fatalf("%s proxied path=%q query=%q token=%q", tc.api, gotPath, gotQuery, gotToken)
		}
	}
	// The proxy guard still applies to the new routes.
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/devices/192.168.50.42/metrics", nil))
	if rec.Code != 403 {
		t.Fatalf("unknown metrics IP: %d %s", rec.Code, rec.Body.String())
	}
}

func TestWifiSavedConnectProxyForwardsPostBody(t *testing.T) {
	s := testServer(t)
	var gotMethod, gotPath, gotQuery, gotAuth, gotBody string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery, gotAuth = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		fmt.Fprint(w, `{"ok":true,"data":{"ssid":"Home","wlan_ip":"172.20.10.6","iface":"wlan0"}}`)
	}))
	defer fake.Close()
	var port int
	fmt.Sscanf(strings.TrimPrefix(fake.URL, "http://127.0.0.1:"), "%d", &port)
	s.Discovery().IngestHeartbeat(model.Heartbeat{
		DeviceID: "rpi-wifi-saved", Hostname: "pi", EthIP: "127.0.0.1", AgentPort: port,
	}, "127.0.0.1")
	path := fmt.Sprintf("/api/devices/rpi-wifi-saved/wifi/saved/connect?port=%d", port)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"uuid":"uuid-1","name":"Home"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok-wifi")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("saved connect proxy: %d %s", rec.Code, rec.Body.String())
	}
	if gotMethod != http.MethodPost || gotPath != "/api/wifi/saved/connect" || gotQuery != "" ||
		gotAuth != "Bearer tok-wifi" || gotBody != `{"uuid":"uuid-1","name":"Home"}` {
		t.Fatalf("proxied method=%q path=%q query=%q auth=%q body=%q", gotMethod, gotPath, gotQuery, gotAuth, gotBody)
	}
}

type fakeSharer struct {
	info         model.ShareInfo
	enableCalls  int
	disableCalls int
}

func (f *fakeSharer) ListInterfaces() ([]model.NetIface, error) { return nil, nil }
func (f *fakeSharer) WatchLink(context.Context, string, func(bool)) {
}
func (f *fakeSharer) EnableShare(context.Context, string, string, bool) (model.ShareInfo, error) {
	f.enableCalls++
	f.info = model.ShareInfo{Active: true, Status: model.ShareStatusOn, Uplink: "wlan0", Downlink: "eth0"}
	return f.info, nil
}
func (f *fakeSharer) DisableShare(context.Context, string) error {
	f.disableCalls++
	f.info = model.ShareInfo{Active: false, Status: model.ShareStatusOff, Downlink: "eth0"}
	return nil
}
func (f *fakeSharer) GetLeases(string) ([]model.Lease, error) { return nil, nil }
func (f *fakeSharer) Status() model.ShareInfo                 { return f.info }
func (f *fakeSharer) Privilege() model.PrivilegeInfo {
	return model.PrivilegeInfo{Platform: "windows", Elevated: true}
}

func TestLinkWatcherOnlyAutomatesWhenEnabled(t *testing.T) {
	s := testServer(t)
	fake := &fakeSharer{info: model.ShareInfo{Active: true, Status: model.ShareStatusOn, Uplink: "wlan0", Downlink: "eth0"}}
	s.sharer = fake
	if err := s.cfg.Update(config.Config{Uplink: "wlan0", Downlink: "eth0", AutoShare: false}); err != nil {
		t.Fatal(err)
	}
	// Manual sharing must survive a cable/Pi reboot.
	s.onLinkChange("eth0", false)
	s.onLinkChange("eth0", true)
	if fake.disableCalls != 0 || fake.enableCalls != 0 || !fake.Status().Active {
		t.Fatalf("manual share changed on link event: %+v", fake)
	}
	// With auto-share on, unplug disables and replug re-enables.
	if err := s.cfg.Patch(func(c *config.Config) { c.AutoShare = true }); err != nil {
		t.Fatal(err)
	}
	s.onLinkChange("eth0", false)
	if fake.disableCalls != 1 || fake.Status().Active {
		t.Fatalf("auto-share did not disable on unplug: %+v", fake)
	}
	s.onLinkChange("eth0", true)
	if fake.enableCalls != 1 || !fake.Status().Active {
		t.Fatalf("auto-share did not re-enable on plug: %+v", fake)
	}
}

func TestNeighborMergeIgnoresOtherAdapters(t *testing.T) {
	s := testServer(t)
	if err := s.cfg.Update(config.Config{Uplink: "WLAN", Downlink: "以太网"}); err != nil {
		t.Fatal(err)
	}
	s.mergeNeighborEntries([]discovery.ARPEntry{
		{IP: "10.77.255.254", MAC: "00:00:5e:00:01:01", Interface: "WLAN", State: "reachable"},
		{IP: "192.168.79.254", MAC: "00:50:56:e4:24:7d", Interface: "VMware Network Adapter VMnet1", State: "reachable"},
		{IP: "192.168.137.210", MAC: "2c:cf:67:77:b5:4b", Interface: "以太网", State: "reachable"},
		{IP: "224.0.0.251", MAC: "01:00:5e:00:00:fb", Interface: "以太网", State: "permanent"},
	})
	list := s.Discovery().List()
	if len(list) != 1 || list[0].EthIP != "192.168.137.210" || list[0].EthMAC != "2c:cf:67:77:b5:4b" {
		t.Fatalf("neighbor filtering: %+v", list)
	}
}

func TestStatusErrorOnlyForFailedShare(t *testing.T) {
	s := testServer(t)
	fake := &fakeSharer{info: model.ShareInfo{Active: true, Status: model.ShareStatusOn, Message: "warning only"}}
	s.sharer = fake
	if got := s.statusPayload()["error"]; got != "" {
		t.Fatalf("active share with warning populated error: %#v", got)
	}
	fake.info = model.ShareInfo{Active: false, Status: model.ShareStatusError, Message: "boom"}
	if got := s.statusPayload()["error"]; got != "boom" {
		t.Fatalf("failed share error = %#v", got)
	}
}

func TestDirectLocalIPForConfiguredSubnet(t *testing.T) {
	s := testServer(t)
	// Use the loopback interface as a deterministic local subnet.
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Skip(err)
	}
	var name string
	var subnet *net.IPNet
	for _, ifc := range ifaces {
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && n.IP.To4().IsPrivate() {
				name, subnet = ifc.Name, n
				break
			}
		}
		if name != "" {
			break
		}
	}
	if name == "" {
		t.Skip("no private IPv4 interface available")
	}
	if err := s.cfg.Update(config.Config{Downlink: name}); err != nil {
		t.Fatal(err)
	}
	target := append(net.IP(nil), subnet.IP.To4()...)
	target[3] = 250 // a non-local address in that subnet
	if target.Equal(subnet.IP.To4()) {
		t.Skip("unexpected subnet address")
	}
	if got := s.directLocalIP(target); got == nil || !got.Equal(subnet.IP.To4()) {
		t.Fatalf("directLocalIP(%s) = %v, want %v", target, got, subnet.IP)
	}
	if got := s.directLocalIP(net.IPv4(203, 0, 113, 5)); got != nil {
		t.Fatalf("public target got local bind: %v", got)
	}
}

var _ sharer.NetSharer = (*fakeSharer)(nil)
