// Command pi-agent runs on the Raspberry Pi / embedded device:
// UDP heartbeat discovery + HTTP Wi-Fi provisioning API.
// Only runtime dependency beyond the binary is nmcli (NetworkManager).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wook-WYL/pi-hub/internal/agent"
)

var version = "dev"

func main() {
	var (
		listen      = flag.String("listen", ":18080", "HTTP listen address")
		token       = flag.String("token", "", "optional API token (or env PIHUB_TOKEN)")
		broadcast   = flag.Int("broadcast-port", 45678, "UDP heartbeat broadcast port")
		interval    = flag.Duration("interval", 3*time.Second, "heartbeat interval")
		noBroadcast = flag.Bool("no-broadcast", false, "disable UDP heartbeat broadcast (testing)")
		deviceID    = flag.String("device-id", "", "override device ID (default: derived from machine-id/MAC)")
		showVersion = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println("pi-agent", version)
		return
	}
	if *token == "" {
		*token = os.Getenv("PI_HUB_TOKEN")
	}
	if *token == "" {
		*token = os.Getenv("PIHUB_TOKEN") // legacy alias
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a := agent.New(agent.Config{
		ListenAddr:    *listen,
		Token:         *token,
		BroadcastPort: *broadcast,
		Interval:      *interval,
		NoBroadcast:   *noBroadcast,
		DeviceID:      *deviceID,
	})
	if err := a.Run(ctx); err != nil {
		log.Fatalf("pi-agent: %v", err)
	}
	log.Println("pi-agent stopped")
}
