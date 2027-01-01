package wifi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSplitTerseEscapedColons(t *testing.T) {
	got := SplitTerse(`*:My\:SSID:AA\:BB\:CC\:DD\:EE\:FF:72:WPA2:6:2437 MHz`)
	want := []string{"*", "My:SSID", "AA:BB:CC:DD:EE:FF", "72", "WPA2", "6", "2437 MHz"}
	if len(got) != len(want) {
		t.Fatalf("got %q want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("field %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestParseScanDedupAndSort(t *testing.T) {
	out := ":Home:AA\\:BB\\:CC\\:DD\\:EE\\:01:40:WPA2:1:2412 MHz\n" +
		"*:Home:AA\\:BB\\:CC\\:DD\\:EE\\:02:85:WPA2:36:5180 MHz\n" +
		":Cafe:AA\\:BB\\:CC\\:DD\\:EE\\:03:60:--:6:2437 MHz\n" +
		"::AA\\:BB\\:CC\\:DD\\:EE\\:04:99:WPA2:6:2437 MHz\n" // hidden, dropped
	list := ParseScan(out)
	if len(list) != 2 {
		t.Fatalf("len=%d list=%+v", len(list), list)
	}
	if list[0].SSID != "Home" || !list[0].InUse || list[0].Signal != 85 {
		t.Fatalf("first: %+v", list[0])
	}
	if list[1].SSID != "Cafe" {
		t.Fatalf("second: %+v", list[1])
	}
}

func TestParseSavedFiltersWifi(t *testing.T) {
	out := "Home:1111-2222:802-11-wireless:yes\n" +
		"Wired connection 1:3333-4444:802-3-ethernet:yes\n" +
		"pi-hub-share:5555-6666:802-3-ethernet:no\n"
	list := ParseSaved(out)
	if len(list) != 1 || list[0].Name != "Home" || !list[0].Autoconnect {
		t.Fatalf("%+v", list)
	}
}

func TestParseActiveSSID(t *testing.T) {
	out := ":WHUT-ISP:wlan0\n" +
		"*:WHUT-ISP:wlan0\n" +
		"*:My\\:SSID:wlan1\n" +
		"yes:Office:wlan0\n"
	if got := ParseActiveSSID(out, "wlan0"); got != "WHUT-ISP" {
		t.Fatalf("active ssid = %q, want WHUT-ISP", got)
	}
	if got := ParseActiveSSID(out, "wlan1"); got != "My:SSID" {
		t.Fatalf("escaped mobile ssid = %q", got)
	}
	if got := ParseActiveSSID(out, "wlan9"); got != "" {
		t.Fatalf("unconnected iface got %q", got)
	}
}

func TestConnectSavedActivatesProfileWithoutPassword(t *testing.T) {
	for _, tc := range []struct{ uuid, name, wantUp string }{
		{"uuid-1", "Home", "connection up uuid uuid-1"},
		{"", "Home", "connection up id Home"},
	} {
		var calls [][]string
		c := &Client{
			Bin:    "nmcli",
			lookup: func(string) (string, error) { return "nmcli", nil },
			Run: func(_ context.Context, _ string, args ...string) (string, error) {
				calls = append(calls, append([]string(nil), args...))
				switch {
				case len(args) >= 2 && args[0] == "connection" && args[1] == "up":
					return "Connection successfully activated\n", nil
				case len(args) >= 2 && args[0] == "device" && args[1] == "status":
					return "wlan0:wifi:connected:Home\n", nil
				case len(args) >= 2 && args[0] == "device" && args[1] == "wifi":
					return "*:Home:wlan0\n", nil
				}
				return "", nil
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		_, err := c.ConnectSaved(ctx, tc.uuid, tc.name)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("uuid=%q name=%q: expected deadline on fake host without wlan0, got %v", tc.uuid, tc.name, err)
		}
		if len(calls) == 0 || strings.Join(calls[0], " ") != tc.wantUp {
			t.Fatalf("uuid=%q name=%q: first nmcli args = %v, want %q", tc.uuid, tc.name, calls, tc.wantUp)
		}
		for _, args := range calls {
			if strings.Contains(strings.Join(args, " "), "password") {
				t.Fatalf("saved-profile activation must not pass a password: %v", args)
			}
		}
	}
	if _, err := (&Client{}).ConnectSaved(context.Background(), "", ""); err == nil {
		t.Fatal("empty uuid and name should be rejected")
	}
}
