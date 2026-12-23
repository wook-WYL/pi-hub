//go:build windows

package sharer

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
	"golang.org/x/sys/windows"
)

const (
	winGateway = "192.168.137.1"
	winSubnet  = "192.168.137.0/24"
	winNatName = "PiHubNat"
)

func setBroadcast(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	err = raw.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	})
	if err != nil {
		return err
	}
	return serr
}

type windowsSharer struct {
	baseSharer
	dhcp          *DHCPServer
	createdNat    bool // we created PiHubNat in this process
	addedStaticIP bool // we added 192.168.137.1 in this process
	icsActive     bool
}

func newPlatformSharer(mode string) NetSharer {
	if mode != "ics" {
		mode = "netnat"
	}
	return &windowsSharer{baseSharer: baseSharer{
		mode: mode,
		info: model.ShareInfo{Status: model.ShareStatusOff, Mode: mode, Gateway: winGateway, Subnet: winSubnet},
	}}
}

func isElevated() bool {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

func (s *windowsSharer) Privilege() model.PrivilegeInfo {
	p := model.PrivilegeInfo{Platform: "windows", Elevated: isElevated()}
	if p.Elevated {
		p.Message = "已以管理员身份运行，可配置 NetNat/ICS 与 DHCP。"
	} else {
		p.Warning = "未以管理员身份运行：开启共享需要管理员权限。请关闭 Pi-Hub，右键 pc-server.exe 选择「以管理员身份运行」。设备发现与 SSH 终端不受影响。"
	}
	return p
}

// runPS runs a PowerShell script. Interface names etc. are passed via
// environment variables (PIHUB_*) so user-controlled names can never
// break out of the script text.
func runPS(ctx context.Context, script string, env map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	script = "[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; " +
		"$OutputEncoding=[System.Text.Encoding]::UTF8; " + script
	cmd := exec.CommandContext(ctx, "powershell.exe",
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if ctx.Err() == context.DeadlineExceeded {
			return stdout.String(), fmt.Errorf("PowerShell 执行超时（60s）")
		}
		if msg != "" {
			return stdout.String(), fmt.Errorf("PowerShell: %s", firstLineWin(msg))
		}
		return stdout.String(), fmt.Errorf("PowerShell: %w", err)
	}
	return stdout.String(), nil
}

func firstLineWin(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func (s *windowsSharer) EnableShare(ctx context.Context, uplink, downlink string, force bool) (model.ShareInfo, error) {
	if downlink == "" {
		return s.Status(), fmt.Errorf("请选择下行有线网卡（连接树莓派的那块网卡）")
	}
	if uplink != "" && uplink == downlink {
		return s.Status(), fmt.Errorf("上行与下行不能是同一块网卡")
	}
	if !isElevated() {
		info := model.ShareInfo{Status: model.ShareStatusError, Mode: s.mode,
			Uplink: uplink, Downlink: downlink, Gateway: winGateway, Subnet: winSubnet,
			Message: "需要管理员权限：请关闭 Pi-Hub，右键 pc-server.exe 选择「以管理员身份运行」后再开启共享。"}
		s.setInfo(info)
		return info, fmt.Errorf("%s", info.Message)
	}
	// Starting an already-running share must be idempotent. Without this,
	// a second click on "开启共享" runs the DHCP probe while our own
	// built-in DHCP server is still answering, sees that self-offer
	// (192.168.137.1) and overwrites the status with router_detected even
	// though NetNat/DHCP remain active.
	if st := s.Status(); st.Active {
		if st.Downlink != "" && st.Downlink != downlink {
			return st, fmt.Errorf("共享正在网卡「%s」上运行，请先关闭共享再切换下行网卡", st.Downlink)
		}
		return st, nil
	}
	note, detected, err := probeGate(ctx, downlink, force)
	if err != nil {
		detected.Mode = s.mode
		detected.Uplink = uplink
		s.setInfo(detected)
		return detected, err
	}
	if s.mode == "ics" {
		return s.enableICS(ctx, uplink, downlink, note)
	}
	return s.enableNetNat(ctx, uplink, downlink, note)
}

func (s *windowsSharer) fail(uplink, downlink string, err error) (model.ShareInfo, error) {
	info := model.ShareInfo{Status: model.ShareStatusError, Mode: s.mode,
		Uplink: uplink, Downlink: downlink, Gateway: winGateway, Subnet: winSubnet,
		Message: err.Error()}
	s.setInfo(info)
	return info, err
}

// enableNetNat: static 192.168.137.1/24 on the downlink + NetNat +
// built-in DHCP server (NetNat alone provides no DHCP).
func (s *windowsSharer) enableNetNat(ctx context.Context, uplink, downlink, note string) (model.ShareInfo, error) {
	script := `
$ErrorActionPreference = 'Stop'
$adapter = Get-NetAdapter -Name $env:PIHUB_DOWNLINK -ErrorAction Stop
# 192.168.137.1 may already exist on a *different* adapter (left
# over from a previous Pi-Hub run on another NIC, or from Windows
# ICS / mobile hotspot). New-NetIPAddress then fails with
# "Instance MSFT_NetIPAddress already exists" even though the
# downlink itself is clean, so check every adapter first.
$all = @(Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
  Where-Object { $_.IPAddress -eq '192.168.137.1' })
foreach ($ip in $all) {
  if ($ip.InterfaceAlias -eq $env:PIHUB_DOWNLINK) { continue }
  $other = Get-NetAdapter -InterfaceIndex $ip.InterfaceIndex -ErrorAction SilentlyContinue
  if ($other -and $other.Status -eq 'Up') {
    throw "192.168.137.1 已被网卡「$($ip.InterfaceAlias)」占用（常见原因：Windows 移动热点或 ICS 共享正在使用）。请先关闭移动热点/其它共享，或在管理员 PowerShell 运行 Remove-NetIPAddress -InterfaceAlias '$($ip.InterfaceAlias)' -IPAddress 192.168.137.1 -Confirm:False 后重试。"
  }
  # Stale address on a disconnected adapter: safe to clean up.
  Remove-NetIPAddress -InterfaceIndex $ip.InterfaceIndex -IPAddress '192.168.137.1' -Confirm:$false -ErrorAction SilentlyContinue
  Write-Output 'STATIC_REMOVED_STALE'
}
$existing = @($all | Where-Object { $_.InterfaceAlias -eq $env:PIHUB_DOWNLINK })
if ($existing -and $existing[0].PrefixLength -ne 24) {
  Remove-NetIPAddress -InterfaceAlias $env:PIHUB_DOWNLINK -IPAddress '192.168.137.1' -Confirm:$false
  $existing = @()
}
if (-not $existing) {
  try {
    New-NetIPAddress -InterfaceAlias $env:PIHUB_DOWNLINK -IPAddress '192.168.137.1' -PrefixLength 24 -ErrorAction Stop | Out-Null
    Write-Output 'STATIC_ADDED'
  } catch {
    # The ICS service (SharedAccess) can be auto-started by Windows at
    # the same moment and claim 192.168.137.1 between our check and
    # New-NetIPAddress. If the exact address now exists on the chosen
    # downlink, that race is harmless: reuse it, and do not remove it
    # on cleanup because this process did not create it.
    Start-Sleep -Milliseconds 300
    $raced = @(Get-NetIPAddress -InterfaceAlias $env:PIHUB_DOWNLINK -AddressFamily IPv4 -ErrorAction SilentlyContinue |
      Where-Object { $_.IPAddress -eq '192.168.137.1' -and $_.PrefixLength -eq 24 })
    if ($raced.Count -gt 0) {
      Write-Output 'STATIC_EXISTED_RACE'
    } else {
      throw
    }
  }
} else {
  Write-Output 'STATIC_EXISTED'
}
$nat = Get-NetNat -Name 'PiHubNat' -ErrorAction SilentlyContinue
if ($nat) {
  if ($nat.InternalIPInterfaceAddressPrefix -ne '192.168.137.0/24') {
    throw "已存在名为 PiHubNat 的 NetNat，但网段为 $($nat.InternalIPInterfaceAddressPrefix)，与 Pi-Hub 需要的 192.168.137.0/24 不一致。请先手动 Remove-NetNat -Name PiHubNat。"
  }
  Write-Output 'NAT_EXISTED'
} else {
  New-NetNat -Name 'PiHubNat' -InternalIPInterfaceAddressPrefix '192.168.137.0/24' | Out-Null
  Write-Output 'NAT_CREATED'
}
# Routing between the downlink and uplink must be enabled or the
# NAT has nothing to forward. Best effort: never abort sharing.
try {
  Set-NetIPInterface -InterfaceAlias $env:PIHUB_DOWNLINK -AddressFamily IPv4 -Forwarding Enabled -ErrorAction Stop
  if ($env:PIHUB_UPLINK) {
    Set-NetIPInterface -InterfaceAlias $env:PIHUB_UPLINK -AddressFamily IPv4 -Forwarding Enabled -ErrorAction Stop
  }
} catch { Write-Output "FORWARDING_WARN: $($_.Exception.Message)" }
# Direct-cable networks are usually "Public" profile, so the
# firewall would otherwise drop DHCP requests and agent heartbeats.
# Best effort with netsh fallback; failure only warns (discovery
# also works via active HTTP probing).
foreach ($rule in @(
  @{ Name = 'PiHub-DHCP';      Port = 67;    Remote = '192.168.137.0/24' },
  @{ Name = 'PiHub-Discovery'; Port = 45678; Remote = 'LocalSubnet' }
)) {
  try {
    if (-not (Get-NetFirewallRule -DisplayName $rule.Name -ErrorAction SilentlyContinue)) {
      New-NetFirewallRule -DisplayName $rule.Name -Direction Inbound -Action Allow -Protocol UDP -LocalPort $rule.Port -RemoteAddress $rule.Remote -Profile Any -ErrorAction Stop | Out-Null
    }
  } catch {
    $remote = $rule.Remote
    if ($remote -eq 'LocalSubnet') { $remote = 'localsubnet' }
    netsh advfirewall firewall add rule name="$($rule.Name)" dir=in action=allow protocol=UDP localport=$($rule.Port) remoteip=$remote profile=any | Out-Null
    if ($LASTEXITCODE -ne 0) { Write-Output "FIREWALL_WARN: $($rule.Name): $($_.Exception.Message)" }
  }
}
Write-Output 'FIREWALL_OK'
`
	out, err := runPS(ctx, script, map[string]string{"PIHUB_DOWNLINK": downlink, "PIHUB_UPLINK": uplink})
	if err != nil {
		return s.fail(uplink, downlink, fmt.Errorf("配置 NetNat 失败: %w（请确认 Windows 版本支持 NetNat、WinNAT 服务可用，且没有其它软件占用 192.168.137.0/24）", err))
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "_WARN:") {
			note = strings.TrimSpace(note + "（警告：" + strings.TrimSpace(line) + "）")
		}
	}
	s.addedStaticIP = strings.Contains(out, "STATIC_ADDED")
	s.createdNat = strings.Contains(out, "NAT_CREATED")

	if s.dhcp != nil {
		s.dhcp.Stop()
	}
	dhcpCfg := DefaultWindowsConfig(downlink)
	if dns := uplinkDNS(ctx, uplink); len(dns) > 0 {
		dhcpCfg.DNS = dns
	}
	dhcp, err := NewDHCPServer(dhcpCfg)
	if err != nil {
		return s.fail(uplink, downlink, err)
	}
	if err := dhcp.Start(); err != nil {
		// Roll back what we just created so we don't leave a
		// half-configured NAT without DHCP.
		_ = s.cleanupNetNat(ctx, downlink)
		return s.fail(uplink, downlink, fmt.Errorf("内置 DHCP 服务器启动失败: %w", err))
	}
	s.dhcp = dhcp
	info := model.ShareInfo{
		Active: true, Status: model.ShareStatusOn, Mode: "netnat",
		Uplink: uplink, Downlink: downlink, Gateway: winGateway, Subnet: winSubnet,
		Message: strings.TrimSpace("NetNat 共享已开启，内置 DHCP 地址池 192.168.137.10–100。 " + note),
	}
	s.setInfo(info)
	return info, nil
}

// uplinkDNS reads the DNS servers actually configured on the uplink
// adapter (usually learned from Wi-Fi DHCP). Handing these to the
// downlink client avoids advertising the NetNat gateway as a resolver:
// NetNat has no DNS proxy, so a query to 192.168.137.1 would hang until
// the resolver fell through to the next server.
func uplinkDNS(ctx context.Context, uplink string) []net.IP {
	if uplink == "" {
		return nil
	}
	script := `
Get-DnsClientServerAddress -InterfaceAlias $env:PIHUB_UPLINK -AddressFamily IPv4 -ErrorAction Stop |
  Select-Object -ExpandProperty ServerAddresses |
  Where-Object { $_ -match '^(?:\d{1,3}\.){3}\d{1,3}$' -and $_ -notmatch '^(?:127\.|0\.)' } |
  Select-Object -Unique -First 3 |
  ForEach-Object { Write-Output $_ }
`
	out, err := runPS(ctx, script, map[string]string{"PIHUB_UPLINK": uplink})
	if err != nil {
		log.Printf("uplink DNS lookup failed, using fallback DNS: %v", err)
		return nil
	}
	var dns []net.IP
	seen := map[string]bool{}
	for _, f := range strings.Fields(out) {
		ip := net.ParseIP(strings.TrimSpace(f)).To4()
		if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		dns = append(dns, append(net.IP(nil), ip...))
		if len(dns) >= 3 {
			break
		}
	}
	return dns
}

// enableICS uses the legacy Internet Connection Sharing COM API.
// ICS provides its own DHCP (192.168.137.x), so our DHCP server is
// not started in this mode. We first disable sharing everywhere
// (forced reset) because ICS is notorious for getting stuck.
func (s *windowsSharer) enableICS(ctx context.Context, uplink, downlink, note string) (model.ShareInfo, error) {
	if uplink == "" {
		return s.fail(uplink, downlink, fmt.Errorf("ICS 模式需要同时选择上行（Wi-Fi）与下行（有线）网卡"))
	}
	script := `
$ErrorActionPreference = 'Stop'
$share = New-Object -ComObject HNetCfg.HNetShare
# Forced reset: turn sharing off on every connection first.
foreach ($conn in @($share.EnumEveryConnection)) {
  $cfg = $share.INetSharingConfigurationForINetConnection($conn)
  if ($cfg.SharingEnabled) { $cfg.DisableSharing() }
}
$public = $null; $private = $null
foreach ($conn in @($share.EnumEveryConnection)) {
  $props = $share.NetConnectionProps($conn)
  if ($props.Name -eq $env:PIHUB_UPLINK) { $public = $conn }
  if ($props.Name -eq $env:PIHUB_DOWNLINK) { $private = $conn }
}
if (-not $public) { throw "找不到上行连接: $env:PIHUB_UPLINK" }
if (-not $private) { throw "找不到下行连接: $env:PIHUB_DOWNLINK" }
# 0 = public (shared from), 1 = private (shared to)
$share.INetSharingConfigurationForINetConnection($public).EnableSharing(0)
$share.INetSharingConfigurationForINetConnection($private).EnableSharing(1)
Write-Output 'ICS_ENABLED'
`
	if _, err := runPS(ctx, script, map[string]string{
		"PIHUB_UPLINK": uplink, "PIHUB_DOWNLINK": downlink,
	}); err != nil {
		return s.fail(uplink, downlink, fmt.Errorf("启用 ICS 失败: %w（可改用默认 NetNat 模式：去掉 --share-mode=ics）", err))
	}
	s.icsActive = true
	info := model.ShareInfo{
		Active: true, Status: model.ShareStatusOn, Mode: "ics",
		Uplink: uplink, Downlink: downlink, Gateway: winGateway, Subnet: winSubnet,
		Message: strings.TrimSpace("ICS 共享已开启（Windows 自带 DHCP，设备将获得 192.168.137.x）。 " + note),
	}
	s.setInfo(info)
	return info, nil
}

// cleanupNetNat removes PiHubNat (only when its prefix is ours) and
// the static IP only if this process added it — we never delete a
// static address the user may have configured themselves. If Pi-Hub
// was restarted between enable and disable, the static IP is left in
// place and the README explains how to remove it manually.
func (s *windowsSharer) cleanupNetNat(ctx context.Context, downlink string) error {
	removeStatic := "0"
	if s.addedStaticIP {
		removeStatic = "1"
	}
	script := `
$ErrorActionPreference = 'SilentlyContinue'
$nat = Get-NetNat -Name 'PiHubNat' -ErrorAction SilentlyContinue
if ($nat -and $nat.InternalIPInterfaceAddressPrefix -eq '192.168.137.0/24') {
  Remove-NetNat -Name 'PiHubNat' -Confirm:$false
}
if ($env:PIHUB_REMOVE_STATIC -eq '1' -and $env:PIHUB_DOWNLINK) {
  Remove-NetIPAddress -InterfaceAlias $env:PIHUB_DOWNLINK -IPAddress '192.168.137.1' -Confirm:$false
}
Write-Output 'CLEANED'
`
	_, err := runPS(ctx, script, map[string]string{
		"PIHUB_DOWNLINK": downlink, "PIHUB_REMOVE_STATIC": removeStatic,
	})
	s.createdNat = false
	s.addedStaticIP = false
	return err
}

func (s *windowsSharer) DisableShare(ctx context.Context, downlink string) error {
	if downlink == "" {
		downlink = s.Status().Downlink
	}
	if s.dhcp != nil {
		s.dhcp.Stop()
		s.dhcp = nil
	}
	var err error
	if s.mode == "ics" || s.icsActive {
		script := `
$ErrorActionPreference = 'SilentlyContinue'
$share = New-Object -ComObject HNetCfg.HNetShare
foreach ($conn in @($share.EnumEveryConnection)) {
  $cfg = $share.INetSharingConfigurationForINetConnection($conn)
  if ($cfg.SharingEnabled) { $cfg.DisableSharing() }
}
Write-Output 'ICS_DISABLED'
`
		_, err = runPS(ctx, script, nil)
		s.icsActive = false
	} else {
		err = s.cleanupNetNat(ctx, downlink)
	}
	s.setInfo(model.ShareInfo{Status: model.ShareStatusOff, Mode: s.mode,
		Downlink: downlink, Gateway: winGateway, Subnet: winSubnet,
		Message: "共享已关闭，DHCP 与 NAT 已清理。"})
	return err
}

func (s *windowsSharer) GetLeases(downlink string) ([]model.Lease, error) {
	if s.dhcp != nil {
		return s.dhcp.Leases(), nil
	}
	// ICS mode: Windows does not expose its lease table; devices are
	// still discovered via pi-agent heartbeats.
	return []model.Lease{}, nil
}
