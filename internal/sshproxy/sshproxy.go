// Package sshproxy bridges a browser WebSocket (xterm.js) to an SSH
// PTY session.
//
// Protocol:
//   - Endpoint: GET /ws/ssh?host=<ip>&port=22&user=<user>
//   - Client -> server, first text frame: auth JSON
//     {"password": "..."} or {"private_key": "..."} — host/port/user
//     may come from the query string and/or the frame (frame wins):
//     {"type":"connect","host","port","user","password",
//     "private_key","passphrase","cols","rows",
//     "host_key_policy":"tofu|strict|insecure",
//     "expected_fingerprint":"SHA256:..."}
//     Credentials travel only in this frame, over the loopback
//     WebSocket; they are never written to disk or logged.
//   - Client -> server, binary frames: terminal input bytes.
//   - Client -> server, text frames: {"type":"resize","cols","rows"}
//   - Server -> client, binary frames: terminal output bytes.
//   - Server -> client, text frames: {"type":"connected",...},
//     {"type":"error","message":...}, {"type":"closed"}.
//
// Host-key policy (no silent insecurity):
//   - strict:   verify against a known_hosts file; fail if none.
//   - tofu:     trust on first use — accept, but report the SHA256
//     fingerprint to the UI, which displays it and pins it in
//     localStorage; later connections send expected_fingerprint and
//     a mismatch aborts. This is the default.
//   - insecure: accept any key; UI must show an explicit warning.
package sshproxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Handler serves the /ws/ssh endpoint.
type Handler struct {
	KnownHostsPath string // may be empty
	DefaultPolicy  string // tofu | strict | insecure
	DialTimeout    time.Duration
	// Dialer optionally overrides TCP dialing (the PC server binds
	// direct-link SSH connections to its downlink address).
	Dialer   func(network, addr string, timeout time.Duration) (net.Conn, error)
	upgrader websocket.Upgrader
}

// NewHandler builds a handler with same-origin checking.
func NewHandler(knownHostsPath, defaultPolicy string) *Handler {
	if defaultPolicy == "" {
		defaultPolicy = "tofu"
	}
	return &Handler{
		KnownHostsPath: knownHostsPath,
		DefaultPolicy:  defaultPolicy,
		DialTimeout:    10 * time.Second,
		Dialer:         net.DialTimeout,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				origin := r.Header.Get("Origin")
				if origin == "" {
					return true // non-browser client
				}
				u, err := url.Parse(origin)
				return err == nil && u.Host == r.Host
			},
		},
	}
}

type connectRequest struct {
	Type                string `json:"type"`
	Host                string `json:"host"`
	Port                int    `json:"port"`
	User                string `json:"user"`
	Password            string `json:"password,omitempty"`
	PrivateKey          string `json:"private_key,omitempty"`
	Passphrase          string `json:"passphrase,omitempty"`
	Cols                int    `json:"cols"`
	Rows                int    `json:"rows"`
	HostKeyPolicy       string `json:"host_key_policy,omitempty"`
	ExpectedFingerprint string `json:"expected_fingerprint,omitempty"`
}

type controlMessage struct {
	Type        string `json:"type"`
	Message     string `json:"message,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Policy      string `json:"policy,omitempty"`
	Host        string `json:"host,omitempty"`
}

// ServeHTTP upgrades to WebSocket and runs one SSH session.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(4 << 20) // private keys and a 256 KiB text save (worst-case JSON escaping) fit

	var writeMu sync.Mutex
	sendControl := func(msg controlMessage) {
		data, _ := json.Marshal(msg)
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = ws.WriteMessage(websocket.TextMessage, data)
	}
	sendJSON := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = ws.WriteMessage(websocket.TextMessage, data)
	}
	sendBinary := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(websocket.BinaryMessage, b)
	}
	fail := func(format string, args ...any) {
		sendControl(controlMessage{Type: "error", Message: fmt.Sprintf(format, args...)})
	}

	// First frame: connect request.
	_ = ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	mt, data, err := ws.ReadMessage()
	if err != nil || mt != websocket.TextMessage {
		fail("expected a JSON connect request as the first message")
		return
	}
	var req connectRequest
	if err := json.Unmarshal(data, &req); err != nil {
		fail("invalid connect request: %v", err)
		return
	}
	// Query-string defaults: /ws/ssh?host=<ip>&port=22&user=<user>
	q := r.URL.Query()
	if req.Host == "" {
		req.Host = q.Get("host")
	}
	if req.User == "" {
		req.User = q.Get("user")
	}
	if req.Port <= 0 {
		if v, err := strconv.Atoi(q.Get("port")); err == nil {
			req.Port = v
		}
	}
	// Best-effort scrub of the raw frame copy.
	for i := range data {
		data[i] = 0
	}
	if req.Host == "" || req.User == "" {
		fail("host and user are required")
		return
	}
	if req.Port <= 0 {
		req.Port = 22
	}
	if req.Port > 65535 {
		fail("invalid port %d", req.Port)
		return
	}
	if req.Cols <= 0 {
		req.Cols = 80
	}
	if req.Rows <= 0 {
		req.Rows = 24
	}
	policy := req.HostKeyPolicy
	if policy == "" {
		policy = h.DefaultPolicy
	}

	var auth []ssh.AuthMethod
	if req.PrivateKey != "" {
		var signer ssh.Signer
		var err error
		if req.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(req.PrivateKey), []byte(req.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(req.PrivateKey))
		}
		if err != nil {
			fail("cannot parse private key: %v", err)
			return
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if req.Password != "" {
		auth = append(auth, ssh.Password(req.Password))
		// Many embedded sshd setups need keyboard-interactive too.
		auth = append(auth, ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = req.Password
			}
			return answers, nil
		}))
	}
	if len(auth) == 0 {
		fail("password or private key is required")
		return
	}

	var seenFingerprint string
	hostKeyCallback, err := h.hostKeyCallback(policy, req.ExpectedFingerprint, &seenFingerprint)
	if err != nil {
		fail("%v", err)
		return
	}

	timeout := h.DialTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	addr := net.JoinHostPort(req.Host, strconv.Itoa(req.Port))
	dialer := h.Dialer
	if dialer == nil {
		dialer = net.DialTimeout
	}
	conn, err := dialer("tcp", addr, timeout)
	if err != nil {
		fail("SSH 连接 %s 失败: %v", addr, err)
		return
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
		User:            req.User,
		Auth:            auth,
		HostKeyCallback: hostKeyCallback,
		Timeout:         timeout,
	})
	if err != nil {
		_ = conn.Close()
		fail("SSH 连接 %s 失败: %v", addr, err)
		return
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	defer client.Close()
	sftpSess := newSFTPSession(client)

	session, err := client.NewSession()
	if err != nil {
		fail("cannot open SSH session: %v", err)
		return
	}
	defer session.Close()

	if err := session.RequestPty("xterm-256color", req.Rows, req.Cols,
		ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}); err != nil {
		fail("cannot request PTY: %v", err)
		return
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		fail("stdin pipe: %v", err)
		return
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		fail("stdout pipe: %v", err)
		return
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		fail("stderr pipe: %v", err)
		return
	}
	if err := session.Shell(); err != nil {
		fail("cannot start shell: %v", err)
		return
	}

	sendControl(controlMessage{
		Type: "connected", Host: addr, Policy: policy,
		Fingerprint: seenFingerprint,
	})

	done := make(chan struct{})
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			close(done)
			sftpSess.Close()
			_ = session.Close()
			_ = client.Close()
			_ = ws.Close()
		})
	}
	defer closeAll()

	// SSH output -> WebSocket.
	var outWg sync.WaitGroup
	pump := func(src interface{ Read([]byte) (int, error) }) {
		defer outWg.Done()
		buf := make([]byte, 8192)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if werr := sendBinary(append([]byte(nil), buf[:n]...)); werr != nil {
					closeAll()
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	outWg.Add(2)
	go pump(stdout)
	go pump(stderr)
	go func() {
		outWg.Wait()
		sendControl(controlMessage{Type: "closed", Message: "SSH session ended"})
		closeAll()
	}()

	// Keepalive so NAT/firewalls don't drop idle sessions.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if _, _, err := client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
					closeAll()
					return
				}
			}
		}
	}()

	// WebSocket -> SSH input / resize.
	_ = ws.SetReadDeadline(time.Time{})
	ws.SetPingHandler(func(appData string) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return ws.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second))
	})
	for {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		switch mt {
		case websocket.BinaryMessage:
			if _, err := stdin.Write(data); err != nil {
				return
			}
		case websocket.TextMessage:
			var ctrl struct {
				Type     string `json:"type"`
				ID       string `json:"id"`
				Path     string `json:"path"`
				Content  string `json:"content"`
				BaseHash string `json:"base_hash"`
				Cols     int    `json:"cols"`
				Rows     int    `json:"rows"`
				Data     string `json:"data"`
			}
			if err := json.Unmarshal(data, &ctrl); err != nil {
				continue
			}
			switch ctrl.Type {
			case "resize":
				if ctrl.Cols > 0 && ctrl.Rows > 0 {
					_ = session.WindowChange(ctrl.Rows, ctrl.Cols)
				}
			case "input":
				_, _ = stdin.Write([]byte(ctrl.Data))
			default:
				// File messages share the WebSocket with terminal IO.
				// Handle serializes SFTP access; unknown operations
				// return a bad_request file.error instead of silence.
				if strings.HasPrefix(ctrl.Type, "file.") {
					req := fileRequest{
						Type: ctrl.Type, ID: ctrl.ID, Path: ctrl.Path,
						Content: ctrl.Content, BaseHash: ctrl.BaseHash,
					}
					go func() {
						sendJSON(sftpSess.Handle(req))
					}()
				}
			}
		}
	}
}

func (h *Handler) hostKeyCallback(policy, expected string, seen *string) (ssh.HostKeyCallback, error) {
	record := func(key ssh.PublicKey) string {
		fp := ssh.FingerprintSHA256(key)
		*seen = fp
		return fp
	}
	switch policy {
	case "insecure":
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			record(key)
			return nil
		}, nil
	case "tofu":
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			fp := record(key)
			if expected != "" && !strings.EqualFold(expected, fp) {
				return fmt.Errorf("host key fingerprint mismatch for %s: expected %s, got %s — the device may have been reinstalled, or this is a man-in-the-middle. Clear the pinned fingerprint in the UI only if you are sure", hostname, expected, fp)
			}
			return nil
		}, nil
	case "strict":
		path := h.KnownHostsPath
		if path == "" {
			home, err := os.UserHomeDir()
			if err == nil {
				path = home + "/.ssh/known_hosts"
			}
		}
		if path == "" {
			return nil, fmt.Errorf("strict host-key policy needs a known_hosts file (--known-hosts)")
		}
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("strict host-key policy: known_hosts %s not readable: %w (use --known-hosts, or choose TOFU policy)", path, err)
		}
		cb, err := knownhosts.New(path)
		if err != nil {
			return nil, fmt.Errorf("parse known_hosts %s: %w", path, err)
		}
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			record(key)
			return cb(hostname, remote, key)
		}, nil
	default:
		return nil, fmt.Errorf("unknown host_key_policy %q (tofu|strict|insecure)", policy)
	}
}
