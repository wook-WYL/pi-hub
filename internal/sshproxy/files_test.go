package sshproxy

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestFileHelpers(t *testing.T) {
	if p, err := cleanRemotePath("/etc/../etc/os-release"); err != nil || p != "/etc/os-release" {
		t.Fatalf("clean path = %q, %v", p, err)
	}
	if p, err := cleanRemotePath(""); err != nil || p != "" {
		t.Fatalf("empty path = %q, %v", p, err)
	}
	if _, err := cleanRemotePath("bad\x00path"); err == nil {
		t.Fatal("NUL path accepted")
	}
	if !looksBinary([]byte{0x00, 0x01}) || looksBinary([]byte("hello 树莓派\n")) {
		t.Fatal("binary detection failed")
	}
	if !looksBinary([]byte{0xff, 0xfe, 0xfd}) {
		t.Fatal("invalid UTF-8 must be considered binary")
	}
}

func startSFTPTestSSHServer(t *testing.T) (string, int) {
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveTestSSHConn(conn, config)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func serveTestSSHConn(nConn net.Conn, config *ssh.ServerConfig) {
	sConn, chans, reqs, err := ssh.NewServerConn(nConn, config)
	if err != nil {
		return
	}
	defer sConn.Close()
	go ssh.DiscardRequests(reqs)
	for chReq := range chans {
		if chReq.ChannelType() != "session" {
			_ = chReq.Reject(ssh.UnknownChannelType, "only session")
			continue
		}
		ch, requests, err := chReq.Accept()
		if err != nil {
			continue
		}
		go func(ch ssh.Channel, requests <-chan *ssh.Request) {
			echoStarted := false
			for req := range requests {
				switch req.Type {
				case "pty-req", "shell", "window-change":
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					if req.Type == "shell" && !echoStarted {
						echoStarted = true
						go func() {
							_, _ = fmt.Fprint(ch, "welcome\r\n")
						}()
						go func() {
							buf := make([]byte, 1024)
							for {
								n, err := ch.Read(buf)
								if n > 0 {
									_, _ = ch.Write(buf[:n])
								}
								if err != nil {
									return
								}
							}
						}()
					}
				case "subsystem":
					var payload struct{ Name string }
					_ = ssh.Unmarshal(req.Payload, &payload)
					if payload.Name != "sftp" {
						if req.WantReply {
							_ = req.Reply(false, nil)
						}
						continue
					}
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
					srv, err := sftp.NewServer(ch)
					if err == nil {
						_ = srv.Serve()
						_ = srv.Close()
					}
					_ = ch.Close()
					return
				default:
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
			}
			_ = ch.Close()
		}(ch, requests)
	}
}

func readWSFileResult(t *testing.T, ws *websocket.Conn, id string, terminal *bytes.Buffer) map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for file response id=%s", id)
		}
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("read file response: %v", err)
		}
		if mt == websocket.BinaryMessage {
			if terminal != nil {
				_, _ = terminal.Write(data)
			}
			continue
		}
		if mt != websocket.TextMessage {
			continue
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg["id"] == id {
			return msg
		}
		if msg["type"] == "error" {
			t.Fatalf("ssh control error: %v", msg)
		}
	}
}

func TestWebSocketSSHFileListAndRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("in-process SFTP server uses POSIX paths; Windows executes this path only as a client against Linux devices (covered on Linux CI)")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello 树莓派\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "binary.bin"), []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "large.txt"), bytes.Repeat([]byte("x"), maxFilePreview+1), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink("hello.txt", filepath.Join(root, "link.txt"))

	host, port := startSFTPTestSSHServer(t)
	srv := httptest.NewServer(NewHandler("", "insecure"))
	defer srv.Close()
	wsURL := fmt.Sprintf("ws%s/ws/ssh?host=%s&port=%d&user=pi", strings.TrimPrefix(srv.URL, "http"), host, port)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer ws.Close()
	if err := ws.WriteJSON(map[string]any{"password": "raspberry", "cols": 80, "rows": 24}); err != nil {
		t.Fatal(err)
	}
	connDeadline := time.Now().Add(8 * time.Second)
	for {
		if time.Now().After(connDeadline) {
			t.Fatal("timeout waiting for SSH connected")
		}
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("handshake read: %v", err)
		}
		if mt == websocket.TextMessage {
			var msg map[string]any
			if json.Unmarshal(data, &msg) == nil {
				if msg["type"] == "connected" {
					break
				}
				if msg["type"] == "error" {
					t.Fatalf("SSH failed: %v", msg)
				}
			}
		}
	}

	// File listing and terminal input coexist on the same WebSocket.
	var terminalEcho bytes.Buffer
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("pihub-terminal-echo\n")); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteJSON(map[string]any{"type": "file.list", "id": "list1", "path": root}); err != nil {
		t.Fatal(err)
	}
	msg := readWSFileResult(t, ws, "list1", &terminalEcho)
	if msg["type"] != "file.list.result" || msg["path"] != root {
		t.Fatalf("list result: %v", msg)
	}
	entries, _ := msg["entries"].([]any)
	if len(entries) < 4 {
		t.Fatalf("too few entries: %v", msg)
	}
	first, _ := entries[0].(map[string]any)
	if first["name"] != "sub" || first["is_dir"] != true {
		t.Fatalf("directories should sort first: %v", entries[0])
	}
	var sawHello, sawLink bool
	for _, e := range entries {
		m := e.(map[string]any)
		if m["name"] == "hello.txt" && m["is_dir"] == false {
			sawHello = true
		}
		if m["name"] == "link.txt" && m["is_symlink"] == true && m["is_dir"] == false {
			sawLink = true
		}
	}
	if !sawHello || !sawLink {
		t.Fatalf("entries missing hello/link: %v", entries)
	}

	if err := ws.WriteJSON(map[string]any{"type": "file.read", "id": "read1", "path": filepath.Join(root, "hello.txt")}); err != nil {
		t.Fatal(err)
	}
	msg = readWSFileResult(t, ws, "read1", &terminalEcho)
	if msg["type"] != "file.read.result" || msg["content"] != "hello 树莓派\n" {
		t.Fatalf("read result: %v", msg)
	}

	for _, tc := range []struct{ id, typ, path, code string }{
		{"bin", "file.read", filepath.Join(root, "binary.bin"), "binary_file"},
		{"big", "file.read", filepath.Join(root, "large.txt"), "file_too_large"},
		{"dirread", "file.read", filepath.Join(root, "sub"), "is_directory"},
		{"missing", "file.list", filepath.Join(root, "does-not-exist"), "not_found"},
		{"badop", "file.delete", filepath.Join(root, "hello.txt"), "bad_request"},
	} {
		if err := ws.WriteJSON(map[string]any{"type": tc.typ, "id": tc.id, "path": tc.path}); err != nil {
			t.Fatal(err)
		}
		msg := readWSFileResult(t, ws, tc.id, &terminalEcho)
		if msg["type"] != "file.error" || msg["code"] != tc.code {
			t.Fatalf("%s: got %v, want code %s", tc.id, msg, tc.code)
		}
	}

	// Text editing: write existing (with hash conflict detection), create a
	// new file, and verify the on-disk result through file.read.
	helloPath := filepath.Join(root, "hello.txt")
	oldHash, _ := msg["sha256"].(string) // this is the just-read hello.txt result
	if oldHash == "" {
		t.Fatalf("file.read.result missing sha256: %v", msg)
	}
	updated := "updated 树莓派 ✓\n"
	sendFileReq := func(req map[string]any) map[string]any {
		t.Helper()
		if err := ws.WriteJSON(req); err != nil {
			t.Fatal(err)
		}
		id, _ := req["id"].(string)
		return readWSFileResult(t, ws, id, &terminalEcho)
	}
	write1 := sendFileReq(map[string]any{
		"type": "file.write", "id": "write1", "path": helloPath, "content": updated, "base_hash": oldHash,
	})
	if write1["type"] != "file.save.result" || write1["created"] != false || write1["sha256"] == oldHash {
		t.Fatalf("write result: %v", write1)
	}
	read2 := sendFileReq(map[string]any{"type": "file.read", "id": "read2", "path": helloPath})
	if read2["type"] != "file.read.result" || read2["content"] != updated {
		t.Fatalf("read after write: %v", read2)
	}
	newHash, _ := read2["sha256"].(string)
	if newHash == "" || newHash == oldHash {
		t.Fatalf("new hash missing or unchanged: old=%q new=%q", oldHash, newHash)
	}
	conflict := sendFileReq(map[string]any{
		"type": "file.write", "id": "conflict1", "path": helloPath, "content": "stale overwrite\n", "base_hash": oldHash,
	})
	if conflict["type"] != "file.error" || conflict["code"] != "conflict" {
		t.Fatalf("stale write should conflict: %v", conflict)
	}
	read3 := sendFileReq(map[string]any{"type": "file.read", "id": "read3", "path": helloPath})
	if read3["content"] != updated {
		t.Fatalf("conflicting write changed the file: %v", read3)
	}
	binContent := sendFileReq(map[string]any{
		"type": "file.write", "id": "write-bin", "path": helloPath, "content": "bad\x00text", "base_hash": newHash,
	})
	if binContent["type"] != "file.error" || binContent["code"] != "binary_file" {
		t.Fatalf("NUL content should be rejected: %v", binContent)
	}
	missingWrite := sendFileReq(map[string]any{
		"type": "file.write", "id": "write-missing", "path": filepath.Join(root, "missing.txt"), "content": "x",
	})
	if missingWrite["type"] != "file.error" || missingWrite["code"] != "not_found" {
		t.Fatalf("write missing file: %v", missingWrite)
	}

	newPath := filepath.Join(root, "new.txt")
	created := sendFileReq(map[string]any{
		"type": "file.create", "id": "create1", "path": newPath, "content": "created ✓\n",
	})
	if created["type"] != "file.save.result" || created["created"] != true || created["sha256"] == "" {
		t.Fatalf("create result: %v", created)
	}
	exists := sendFileReq(map[string]any{
		"type": "file.create", "id": "create2", "path": newPath, "content": "overwrite attempt\n",
	})
	if exists["type"] != "file.error" || exists["code"] != "already_exists" {
		t.Fatalf("create over existing file should fail: %v", exists)
	}
	readNew := sendFileReq(map[string]any{"type": "file.read", "id": "read4", "path": newPath})
	if readNew["content"] != "created ✓\n" {
		t.Fatalf("created file content: %v", readNew)
	}
	hugeCreate := sendFileReq(map[string]any{
		"type": "file.create", "id": "create-big", "path": filepath.Join(root, "huge.txt"),
		"content": strings.Repeat("x", maxFilePreview+1),
	})
	if hugeCreate["type"] != "file.error" || hugeCreate["code"] != "file_too_large" {
		t.Fatalf("oversized create should be rejected: %v", hugeCreate)
	}

	// The terminal echo may arrive interleaved with file responses; it was
	// buffered by readWSFileResult. Wait for it if it is still in flight.
	echoDeadline := time.Now().Add(6 * time.Second)
	for !strings.Contains(terminalEcho.String(), "pihub-terminal-echo") {
		if time.Now().After(echoDeadline) {
			t.Fatal("terminal echo missing after SFTP ops")
		}
		_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		mt, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("terminal echo missing after SFTP ops: %v", err)
		}
		if mt == websocket.BinaryMessage {
			_, _ = terminalEcho.Write(data)
		}
	}
}
