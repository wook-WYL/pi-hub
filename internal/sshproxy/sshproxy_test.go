package sshproxy

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return sshPub
}

func TestHostKeyPolicies(t *testing.T) {
	h := NewHandler("", "tofu")
	key := testKey(t)
	addr := &net.TCPAddr{IP: net.IPv4(192, 168, 137, 42), Port: 22}
	fp := ssh.FingerprintSHA256(key)

	// TOFU first use: accepted, fingerprint recorded.
	var seen string
	cb, err := h.hostKeyCallback("tofu", "", &seen)
	if err != nil {
		t.Fatal(err)
	}
	if err := cb("192.168.137.42:22", addr, key); err != nil {
		t.Fatalf("tofu first use: %v", err)
	}
	if seen != fp {
		t.Fatalf("seen fingerprint %q want %q", seen, fp)
	}
	// TOFU with matching pin: accepted.
	cb, _ = h.hostKeyCallback("tofu", fp, &seen)
	if err := cb("192.168.137.42:22", addr, key); err != nil {
		t.Fatalf("tofu matching pin: %v", err)
	}
	// TOFU with wrong pin: rejected loudly.
	cb, _ = h.hostKeyCallback("tofu", "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", &seen)
	if err := cb("192.168.137.42:22", addr, key); err == nil {
		t.Fatal("tofu mismatched pin must be rejected")
	}
	// Strict without a readable known_hosts: clear error, no fallback.
	strict := NewHandler(filepath.Join(t.TempDir(), "nope"), "strict")
	if _, err := strict.hostKeyCallback("strict", "", &seen); err == nil {
		t.Fatal("strict without known_hosts must error")
	}
	// Insecure: accepted but fingerprint still recorded for display.
	cb, err = h.hostKeyCallback("insecure", "", &seen)
	if err != nil {
		t.Fatal(err)
	}
	if err := cb("host", addr, key); err != nil || seen != fp {
		t.Fatalf("insecure: err=%v seen=%q", err, seen)
	}
	// Unknown policy rejected.
	if _, err := h.hostKeyCallback("yolo", "", &seen); err == nil {
		t.Fatal("unknown policy must error")
	}
}
