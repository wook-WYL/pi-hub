package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wook-WYL/pi-hub/internal/model"
	"github.com/wook-WYL/pi-hub/internal/wifi"
)

func testAgent(token string) *Agent {
	w := wifi.New()
	w.Bin = "nmcli-does-not-exist-pihub-test" // force ErrUnavailable path
	return New(Config{ListenAddr: ":18080", Token: token, Wifi: w, DeviceID: "rpi-test01"})
}

func TestHealthAndStatus(t *testing.T) {
	a := testAgent("")
	for _, path := range []string{"/healthz", "/api/status"} {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		var resp model.APIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK {
			t.Fatalf("%s: bad envelope %v %s", path, err, rec.Body.String())
		}
	}
	st := a.Status()
	if st.DeviceID != "rpi-test01" || st.Hostname == "" || st.AgentPort != 18080 || st.TokenRequired {
		t.Fatalf("status: %+v", st)
	}
	hb := a.heartbeat()
	if hb.DeviceID != "rpi-test01" || hb.AgentPort != 18080 || hb.Timestamp == 0 {
		t.Fatalf("heartbeat: %+v", hb)
	}
}

func TestTokenAuth(t *testing.T) {
	a := testAgent("s3cret")
	// healthz stays open, status requires the token.
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz with token set: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status without token: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/api/status", nil)
	req.Header.Set("X-PiHub-Token", "s3cret")
	rec = httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status with token: %d %s", rec.Code, rec.Body.String())
	}
	if !a.Status().TokenRequired {
		t.Fatal("token_required should be true")
	}
}

func TestWifiUnavailableErrorPath(t *testing.T) {
	a := testAgent("")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/wifi/scan", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("scan without nmcli: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "nmcli_unavailable") {
		t.Fatalf("expected nmcli_unavailable code: %s", rec.Body.String())
	}
	// Connect validates SSID before touching nmcli.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/wifi/connect", strings.NewReader(`{"ssid":""}`))
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty ssid: %d", rec.Code)
	}
	// Saved-profile reconnect validates its selector and requires nmcli.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/wifi/saved/connect", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("saved connect without uuid/name: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/wifi/saved/connect", strings.NewReader(`{"uuid":"uuid-1","name":"Home"}`))
	req.Header.Set("Content-Type", "application/json")
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "nmcli_unavailable") {
		t.Fatalf("saved connect without nmcli: %d %s", rec.Code, rec.Body.String())
	}
}

func TestInfoEndpoint(t *testing.T) {
	a := testAgent("")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/info", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/info: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, key := range []string{`"device_id"`, `"hostname"`, `"cpu_temp_c"`, `"uptime_seconds"`, `"token_required"`} {
		if !strings.Contains(body, key) {
			t.Fatalf("/api/info missing %s: %s", key, body)
		}
	}
	st := a.Status()
	if st.UptimeSeconds < 0 {
		t.Fatalf("uptime: %d", st.UptimeSeconds)
	}
	// cpu_temp_c is either a sane number or null, never fabricated.
	if st.CPUTempC != nil && (*st.CPUTempC < -50 || *st.CPUTempC > 150) {
		t.Fatalf("cpu temp out of range: %v", *st.CPUTempC)
	}
}

func TestMetricsAndProcessesEndpoints(t *testing.T) {
	a := testAgent("s3cret")
	for _, path := range []string{"/api/metrics", "/api/metrics/history?minutes=10", "/api/processes?sort=cpu&limit=10"} {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token: %d", path, rec.Code)
		}
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer s3cret")
		rec = httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s with token: %d %s", path, rec.Code, rec.Body.String())
		}
		var resp model.APIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK {
			t.Fatalf("%s bad envelope: %v %s", path, err, rec.Body.String())
		}
	}

	// The metrics snapshot and history must have stable top-level fields
	// even on non-Linux hosts where the collector is a zero-value stub.
	a = testAgent("")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/metrics", nil))
	for _, key := range []string{`"cpu"`, `"per_core"`, `"memory"`, `"disk"`, `"network"`, `"process_count"`, `"uptime_seconds"`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Fatalf("metrics missing %s: %s", key, rec.Body.String())
		}
	}
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/api/metrics/history?minutes=0", http.StatusBadRequest},
		{"/api/metrics/history?minutes=11", http.StatusBadRequest},
		{"/api/processes?sort=disk", http.StatusBadRequest},
		{"/api/processes?limit=101", http.StatusBadRequest},
		{"/api/processes?offset=-1", http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
		if rec.Code != tc.code {
			t.Fatalf("%s: got %d want %d (%s)", tc.path, rec.Code, tc.code, rec.Body.String())
		}
	}
	hb := a.heartbeat()
	if hb.Metrics == nil {
		t.Fatal("heartbeat should include the lightweight metrics summary")
	}
}
