// Command pc-server is the Pi-Hub PC side: a local HTTP/WebSocket
// service that serves the web UI at http://127.0.0.1:8080, manages
// network sharing, discovers devices, proxies Wi-Fi provisioning and
// bridges SSH terminals. Single binary; frontend is embedded.
//
// Double-click friendly: it prints a clear banner, opens the browser
// only after the port is bound, falls back to the next free port when
// 8080 is taken, writes a log file, and pauses on fatal errors so the
// console window does not flash shut before the user can read why.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wook-WYL/pi-hub/internal/config"
	"github.com/wook-WYL/pi-hub/internal/server"
)

var version = "dev"

func main() {
	var (
		listen        = flag.String("listen", "", "listen address (default 127.0.0.1:8080, or config value)")
		noBrowser     = flag.Bool("no-browser", false, "do not auto-open the browser")
		shareMode     = flag.String("share-mode", "", "Windows share mode: netnat (default) or ics")
		configPath    = flag.String("config", "", "config file path (default: user config dir/pi-hub/config.json)")
		knownHosts    = flag.String("known-hosts", "", "known_hosts file for strict SSH host-key policy")
		hostKeyPolicy = flag.String("host-key-policy", "", "SSH host-key policy: tofu (default), strict, insecure")
		showVersion   = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println("pc-server", version)
		return
	}

	logPath := setupLogFile()
	setConsoleTitle("Pi-Hub " + version)

	if *shareMode != "" && *shareMode != "netnat" && *shareMode != "ics" {
		fatalPause("--share-mode must be netnat or ics, got %q", *shareMode)
	}
	if *hostKeyPolicy != "" && *hostKeyPolicy != "tofu" && *hostKeyPolicy != "strict" && *hostKeyPolicy != "insecure" {
		fatalPause("--host-key-policy must be tofu, strict or insecure, got %q", *hostKeyPolicy)
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fatalPause("config: %v", err)
	}
	// Flag overrides are persisted so the UI reflects reality.
	_ = cfg.Patch(func(c *config.Config) {
		if *shareMode != "" {
			c.ShareMode = *shareMode
		}
		if *knownHosts != "" {
			c.KnownHosts = *knownHosts
		}
		if *hostKeyPolicy != "" {
			c.HostKeyPolicy = *hostKeyPolicy
		}
		if *listen != "" {
			c.Listen = *listen
		}
	})
	listenAddr := *listen
	if listenAddr == "" {
		listenAddr = cfg.Get().Listen
	}
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8080"
	}
	if !strings.HasPrefix(listenAddr, "127.0.0.1") && !strings.HasPrefix(listenAddr, "localhost") && !strings.HasPrefix(listenAddr, "[::1]") {
		log.Printf("WARNING: listening on %s exposes Pi-Hub (including SSH terminal and share control) beyond this machine. Only do this on a trusted network.", listenAddr)
	}

	// Bind first, before opening the browser, so a taken port is
	// handled here instead of flashing a dead console window.
	// Port fallback only for the default/config address; an explicit
	// --listen is honoured exactly.
	ln, actualAddr, alreadyRunning, err := bindWithFallback(listenAddr, *listen == "")
	if err != nil {
		fatalPause("无法监听 %s：%v\n可能该端口被其他程序占用，或被防火墙/杀毒软件拦截。", listenAddr, err)
	}
	url := browserURL(actualAddr)
	if alreadyRunning {
		fmt.Printf("\nPi-Hub 已经在运行：%s\n正在为你打开浏览器…\n", url)
		if !*noBrowser {
			_ = openBrowser(url)
		}
		pauseBeforeExit()
		return
	}
	defer ln.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(server.Options{
		Listen:        actualAddr,
		Listener:      ln,
		ShareMode:     cfg.Get().ShareMode,
		KnownHosts:    cfg.Get().KnownHosts,
		HostKeyPolicy: cfg.Get().HostKeyPolicy,
		Version:       version,
	}, cfg)

	fmt.Printf("\n========================================\n")
	fmt.Printf("  Pi-Hub %s 已启动\n", version)
	fmt.Printf("  网页界面：%s\n", url)
	if actualAddr != listenAddr {
		fmt.Printf("  （%s 被占用，已自动改用上面的地址）\n", listenAddr)
	}
	if logPath != "" {
		fmt.Printf("  日志文件：%s\n", logPath)
	}
	fmt.Printf("  请勿关闭此窗口；按 Ctrl+C 退出。\n")
	fmt.Printf("  提示：开启网络共享需要管理员权限，\n")
	fmt.Printf("        若页面提示权限不足，请右键以管理员身份重新运行。\n")
	fmt.Printf("========================================\n\n")

	go func() {
		if err := ensureDiscoveryFirewall(); err != nil {
			log.Printf("添加发现防火墙规则失败（可能未以管理员身份运行，agent 心跳可能被拦截）：%v", err)
		}
	}()

	if !*noBrowser {
		go func() {
			time.Sleep(300 * time.Millisecond)
			if err := openBrowser(url); err != nil {
				log.Printf("自动打开浏览器失败：%v（请手动访问 %s）", err, url)
			}
		}()
	}

	if err := srv.Run(ctx); err != nil {
		fatalPause("pc-server: %v", err)
	}
	log.Println("pc-server stopped")
}

// bindWithFallback binds addr. If the port is taken by another
// Pi-Hub instance it reports alreadyRunning. If taken by something
// else and fallback is allowed, it tries the next 20 ports.
func bindWithFallback(addr string, fallback bool) (ln net.Listener, actual string, alreadyRunning bool, err error) {
	ln, err = net.Listen("tcp", addr)
	if err == nil {
		return ln, addr, false, nil
	}
	firstErr := err
	if isPiHubRunning(addr) {
		return nil, addr, true, nil
	}
	if !fallback {
		return nil, addr, false, firstErr
	}
	host, portStr, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, addr, false, firstErr
	}
	port, convErr := strconv.Atoi(portStr)
	if convErr != nil {
		return nil, addr, false, firstErr
	}
	for p := port + 1; p <= port+20 && p <= 65535; p++ {
		candidate := net.JoinHostPort(host, strconv.Itoa(p))
		ln, err = net.Listen("tcp", candidate)
		if err != nil && isPiHubRunning(candidate) {
			return nil, candidate, true, nil
		}
		if err == nil {
			log.Printf("%s 被占用，改用 %s", addr, candidate)
			return ln, candidate, false, nil
		}
	}
	return nil, addr, false, firstErr
}

// isPiHubRunning reports whether addr already serves a Pi-Hub
// /api/status, i.e. the user double-clicked a second copy.
func isPiHubRunning(addr string) bool {
	client := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get(browserURL(addr) + "/api/status")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body); err != nil {
		return false
	}
	_, hasVersion := body.Data["version"]
	_, hasShare := body.Data["share_state"]
	return hasVersion && hasShare
}

func browserURL(addr string) string {
	if strings.HasPrefix(addr, "0.0.0.0") {
		addr = "127.0.0.1" + strings.TrimPrefix(addr, "0.0.0.0")
	}
	if strings.HasPrefix(addr, "[::]") {
		addr = "[::1]" + strings.TrimPrefix(addr, "[::]")
	}
	return "http://" + addr
}

// setupLogFile tees log output to <user-config-dir>/pi-hub/pc-server.log
// so failures are still readable after the console window closes.
// Returns the log path, or "" if it could not be opened.
func setupLogFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	dir = filepath.Join(dir, "pi-hub")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	path := filepath.Join(dir, "pc-server.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return ""
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
	log.Printf("---- pc-server %s starting (pid %d) ----", version, os.Getpid())
	return path
}

// fatalPause prints the error and, when attached to an interactive
// console (double-click launch), waits for Enter so the message can
// actually be read instead of the window flashing shut.
func fatalPause(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("错误：%s", msg)
	fmt.Fprintf(os.Stderr, "\nPi-Hub 启动失败：%s\n", msg)
	pauseBeforeExit()
	os.Exit(1)
}

func pauseBeforeExit() {
	if !isInteractive() {
		return
	}
	fmt.Print("\n按回车键退出…")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func isInteractive() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
