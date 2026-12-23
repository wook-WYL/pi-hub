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
