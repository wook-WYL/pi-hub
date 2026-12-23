//go:build !linux && !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

func openBrowser(url string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", url).Start()
	}
	return fmt.Errorf("unsupported platform %s", runtime.GOOS)
}

func setConsoleTitle(string) {}

func ensureDiscoveryFirewall() error { return nil }
