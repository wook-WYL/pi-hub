// Command pc-server is the Pi-Hub PC side: a local HTTP/WebSocket
// service that serves the web UI at http://127.0.0.1:8080, manages
// network sharing, discovers devices, proxies Wi-Fi provisioning and
// bridges SSH terminals. Single binary; frontend is embedded.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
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
	if *shareMode != "" && *shareMode != "netnat" && *shareMode != "ics" {
		log.Fatalf("--share-mode must be netnat or ics, got %q", *shareMode)
	}
	if *hostKeyPolicy != "" && *hostKeyPolicy != "tofu" && *hostKeyPolicy != "strict" && *hostKeyPolicy != "insecure" {
		log.Fatalf("--host-key-policy must be tofu, strict or insecure, got %q", *hostKeyPolicy)
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(server.Options{
		Listen:        listenAddr,
		ShareMode:     cfg.Get().ShareMode,
		KnownHosts:    cfg.Get().KnownHosts,
		HostKeyPolicy: cfg.Get().HostKeyPolicy,
		Version:       version,
	}, cfg)

	if !*noBrowser {
		go func() {
			// Give the listener a moment to come up.
			time.Sleep(600 * time.Millisecond)
			url := "http://" + listenAddr
			if strings.HasPrefix(listenAddr, "0.0.0.0") {
				url = "http://127.0.0.1" + strings.TrimPrefix(listenAddr, "0.0.0.0")
			}
			if err := openBrowser(url); err != nil {
				log.Printf("open browser: %v (visit %s manually)", err, url)
			}
		}()
	}

	if err := srv.Run(ctx); err != nil {
		log.Fatalf("pc-server: %v", err)
	}
	log.Println("pc-server stopped")
}
