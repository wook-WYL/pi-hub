//go:build linux

package main

import "os/exec"

func openBrowser(url string) error {
	return exec.Command("xdg-open", url).Start()
}

func setConsoleTitle(string) {}

func ensureDiscoveryFirewall() error { return nil }
