package sshproxy

// End-to-end test: in-process SSH server (password auth + PTY + echo
// shell) <-> sshproxy WebSocket handler, using the spec form
// /ws/ssh?host=&port=&user= with a {password} first frame.

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

func startEchoSSHServer(t *testing.T) (host string, port int) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if c.User() == "pi" && string(password) == "raspberry" {
				return nil, nil
			}
			return nil, fmt.Errorf("bad password")
		},
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handleSSHConn(conn, config)
		}
	}()
	addr := listener.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func handleSSHConn(nConn net.Conn, config *ssh.ServerConfig) {
	sConn, chans, reqs, err := ssh.NewServerConn(nConn, config)
	if err != nil {
		return
	}
	defer sConn.Close()
	go ssh.DiscardRequests(reqs)
	for chReq := range chans {
		if chReq.ChannelType() != "session" {
			chReq.Reject(ssh.UnknownChannelType, "only session")
			continue
		}
		ch, requests, err := chReq.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				switch req.Type {
				case "pty-req", "shell", "window-change":
					if req.WantReply {
						req.Reply(true, nil)
					}
					if req.Type == "shell" {
						fmt.Fprint(ch, "welcome\r\n")
					}
				default:
					if req.WantReply {
						req.Reply(false, nil)
					}
				}
			}
		}()
		// Echo input back (like a shell would).
		go func() {
			buf := make([]byte, 1024)
			for {
				n, err := ch.Read(buf)
				if n > 0 {
					ch.Write(buf[:n])
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

func TestWebSocketSSHQueryFormAndEcho(t *testing.T) {
	host, port := startEchoSSHServer(t)
	srv := httptest.NewServer(NewHandler("", "tofu"))
	defer srv.Close()

	wsURL := fmt.Sprintf("ws%s/ws/ssh?host=%s&port=%d&user=pi",
		strings.TrimPrefix(srv.URL, "http"), host, port)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer ws.Close()
	// Spec first frame: only the password; host/port/user from query.
	if err := ws.WriteJSON(map[string]any{"password": "raspberry", "cols": 80, "rows": 24}); err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	var connected map[string]any
	for connected == nil {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if mt == websocket.TextMessage {
			var msg map[string]any
			if json.Unmarshal(data, &msg) == nil && msg["type"] == "connected" {
				connected = msg
			}
			if msg["type"] == "error" {
				t.Fatalf("ssh error frame: %v", msg)
			}
		}
	}
	if fp, _ := connected["fingerprint"].(string); !strings.HasPrefix(fp, "SHA256:") {
		t.Fatalf("connected frame fingerprint: %v", connected)
	}
	// Resize control message must not break the session.
	if err := ws.WriteJSON(map[string]any{"type": "resize", "cols": 120, "rows": 40}); err != nil {
		t.Fatal(err)
	}
	// Terminal input is echoed back as binary frames.
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("hello-pi\n")); err != nil {
		t.Fatal(err)
	}
	var received strings.Builder
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(received.String(), "hello-pi") {
		if time.Now().After(deadline) {
			t.Fatalf("echo not received, got %q", received.String())
		}
		_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil {
			continue
		}
		if mt == websocket.BinaryMessage {
			received.Write(data)
		}
	}
}
