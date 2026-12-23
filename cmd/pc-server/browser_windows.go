//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	shell32              = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleTitleW = kernel32.NewProc("SetConsoleTitleW")
)

// openBrowser uses ShellExecute, the same path Explorer uses for a
// double-clicked link. The previous rundll32 url.dll approach fails
// silently in some contexts (notably elevated processes), which made
// "run as administrator" appear to do nothing.
func openBrowser(url string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	file, _ := syscall.UTF16PtrFromString(url)
	ret, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0, 0,
		1, // SW_SHOWNORMAL
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecute failed with code %d", ret)
	}
	return nil
}

func setConsoleTitle(title string) {
	t, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	procSetConsoleTitleW.Call(uintptr(unsafe.Pointer(t)))
}

// ensureDiscoveryFirewall adds an inbound UDP 45678 rule so agent
// heartbeats are not dropped on "Public" profile direct-cable
// networks. Needs administrator rights; failure is logged by the
// caller and sharing setup retries it. Falls back to netsh, which
// succeeds on some systems where New-NetFirewallRule fails.
func ensureDiscoveryFirewall() error {
	script := "[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; " +
		"try { if (-not (Get-NetFirewallRule -DisplayName 'PiHub-Discovery' -ErrorAction SilentlyContinue)) { " +
		"New-NetFirewallRule -DisplayName 'PiHub-Discovery' -Direction Inbound -Action Allow -Protocol UDP " +
		"-LocalPort 45678 -RemoteAddress LocalSubnet -Profile Any -ErrorAction Stop | Out-Null } } " +
		"catch { netsh advfirewall firewall add rule name=\"PiHub-Discovery\" dir=in action=allow " +
		"protocol=UDP localport=45678 remoteip=localsubnet profile=any | Out-Null; " +
		"if ($LASTEXITCODE -ne 0) { throw $_ } }"
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}
