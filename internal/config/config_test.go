package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadMissingAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Get(); got.ShareMode != "netnat" || got.HostKeyPolicy != "tofu" {
		t.Fatalf("defaults: %+v", got)
	}
	if err := s.Patch(func(c *Config) {
		c.Uplink = "wlan0"
		c.Downlink = "eth0"
		c.ShareMode = "ics"
		c.AutoShare = true
	}); err != nil {
		t.Fatal(err)
	}
	s2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := s2.Get()
	if got.Uplink != "wlan0" || got.Downlink != "eth0" || got.ShareMode != "ics" || !got.AutoShare {
		t.Fatalf("round trip: %+v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no POSIX permission bits: os.Chmod only toggles the
	// read-only attribute and os.Stat reports synthetic 0666/0444 modes.
	// The config still lives under the user's private AppData profile;
	// enforce and test 0600 on POSIX platforms only.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("config perms = %v, want 0600", info.Mode().Perm())
	}
}

func TestNormalizedRejectsBadValues(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(Config{ShareMode: "bogus", HostKeyPolicy: "bogus", Theme: "bogus"}); err != nil {
		t.Fatal(err)
	}
	got := s.Get()
	if got.ShareMode != "netnat" || got.HostKeyPolicy != "tofu" || got.Theme != "auto" {
		t.Fatalf("normalized: %+v", got)
	}
}
