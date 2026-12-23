//go:build linux

package sharer

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

const (
	linuxShareConn = "pi-hub-share"
	linuxGateway   = "10.42.0.1"
	linuxSubnet    = "10.42.0.0/24"
)

func setBroadcast(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	err = raw.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	})
	if err != nil {
		return err
	}
	return serr
}

type linuxSharer struct {
	baseSharer
}

func newPlatformSharer(mode string) NetSharer {
	return &linuxSharer{baseSharer: baseSharer{
		mode: "nm-shared",
		info: model.ShareInfo{Status: model.ShareStatusOff, Mode: "nm-shared", Gateway: linuxGateway, Subnet: linuxSubnet},
	}}
}

func (s *linuxSharer) Privilege() model.PrivilegeInfo {
	p := model.PrivilegeInfo{Platform: "linux"}
	if os.Geteuid() == 0 {
		p.Elevated = true
		p.Message = "以 root 运行，可直接管理 NetworkManager 连接。"
		return p
	}
	if _, err := exec.LookPath("nmcli"); err != nil {
		p.Warning = "未找到 nmcli：请安装 NetworkManager（sudo apt install network-manager）并确认其正在运行。Pi-Hub 在 Linux 上通过 NetworkManager 实现共享。"
		return p
	}
	// Non-root can often still manage NM via polkit; we cannot know
	// for sure without trying, so report "not elevated" with guidance
	// rather than blocking.
	p.Message = "当前为普通用户：若 NetworkManager 的 polkit 策略允许，可直接开启共享；若开启失败，请用 sudo 运行 pc-server，或为当前用户配置 polkit 规则（见 README）。"
	return p
}

// nmcli runs nmcli with an argument array and a timeout, returning a
// readable error that includes nmcli's own message.
func nmcli(ctx context.Context, args ...string) (string, error) {
	if _, err := exec.LookPath("nmcli"); err != nil {
		return "", fmt.Errorf("未找到 nmcli：请安装 NetworkManager（Debian/Ubuntu: sudo apt install network-manager；Fedora: sudo dnf install NetworkManager）")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nmcli", args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if ctx.Err() == context.DeadlineExceeded {
			return stdout.String(), fmt.Errorf("nmcli %s 超时（NetworkManager 可能在等待 polkit 授权）", strings.Join(args, " "))
		}
		if msg != "" {
			return stdout.String(), fmt.Errorf("nmcli %s: %s", strings.Join(args, " "), firstLine(msg))
		}
		return stdout.String(), fmt.Errorf("nmcli %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func (s *linuxSharer) EnableShare(ctx context.Context, uplink, downlink string, force bool) (model.ShareInfo, error) {
	if downlink == "" {
		return s.Status(), fmt.Errorf("请选择下行有线网卡（连接树莓派的那块网卡）")
	}
	if uplink != "" && uplink == downlink {
		return s.Status(), fmt.Errorf("上行与下行不能是同一块网卡")
	}
	if _, err := InterfaceByName(downlink); err != nil {
		return s.Status(), err
	}
	note, detected, err := probeGate(ctx, downlink, force)
	if err != nil {
		detected.Mode = "nm-shared"
		detected.Uplink = uplink
		s.setInfo(detected)
		return detected, err
	}

	// Create the shared connection if needed, then (re)apply settings
	// so switching downlink interfaces just works.
	if _, err := nmcli(ctx, "-t", "-f", "NAME", "connection", "show", linuxShareConn); err != nil {
		if _, err := nmcli(ctx, "connection", "add",
			"type", "ethernet",
			"ifname", downlink,
			"con-name", linuxShareConn,
			"ipv4.method", "shared",
			"ipv4.addresses", linuxGateway+"/24",
			"ipv6.method", "ignore",
			"connection.autoconnect", "no",
		); err != nil {
			return s.fail(uplink, downlink, err)
		}
	}
	if _, err := nmcli(ctx, "connection", "modify", linuxShareConn,
		"connection.interface-name", downlink,
		"ipv4.method", "shared",
		"ipv4.addresses", linuxGateway+"/24",
		"ipv6.method", "ignore",
		"connection.autoconnect", "no",
	); err != nil {
		return s.fail(uplink, downlink, err)
	}
	if _, err := nmcli(ctx, "connection", "up", linuxShareConn); err != nil {
		return s.fail(uplink, downlink, fmt.Errorf("启动共享连接失败: %w（常见原因：权限不足，请尝试 sudo 运行；或网线未插好）", err))
	}
	info := model.ShareInfo{
		Active: true, Status: model.ShareStatusOn, Mode: "nm-shared",
		Uplink: uplink, Downlink: downlink,
		Gateway: linuxGateway, Subnet: linuxSubnet,
		Message: strings.TrimSpace("已通过 NetworkManager 共享（ipv4.method shared），设备将获得 10.42.0.x 地址。 " + note),
	}
	s.setInfo(info)
	return info, nil
}

func (s *linuxSharer) fail(uplink, downlink string, err error) (model.ShareInfo, error) {
	info := model.ShareInfo{
		Status: model.ShareStatusError, Mode: "nm-shared",
		Uplink: uplink, Downlink: downlink,
		Gateway: linuxGateway, Subnet: linuxSubnet, Message: err.Error(),
	}
	s.setInfo(info)
	return info, err
}

func (s *linuxSharer) DisableShare(ctx context.Context, downlink string) error {
	// `con down` is the documented stop; the profile is kept so the
	// next enable is instant. "not active" is not an error for us.
	_, err := nmcli(ctx, "connection", "down", linuxShareConn)
	info := model.ShareInfo{Status: model.ShareStatusOff, Mode: "nm-shared",
		Downlink: downlink, Gateway: linuxGateway, Subnet: linuxSubnet,
		Message: "共享已关闭。"}
	s.setInfo(info)
	if err != nil && !strings.Contains(err.Error(), "not an active connection") &&
		!strings.Contains(err.Error(), "unknown connection") {
		return err
	}
	return nil
}

// GetLeases parses NetworkManager's dnsmasq lease files:
// /var/lib/NetworkManager/dnsmasq-<iface>.leases, lines of
// "<expiry-unix> <mac> <ip> <hostname> <client-id>".
func (s *linuxSharer) GetLeases(downlink string) ([]model.Lease, error) {
	patterns := []string{"/var/lib/NetworkManager/dnsmasq-*.leases", "/var/lib/misc/dnsmasq.leases"}
	var leases []model.Lease
	seen := map[string]bool{}
	for _, pattern := range patterns {
		files, _ := filepath.Glob(pattern)
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				continue // permission etc.: leases are best-effort
			}
			for _, lease := range ParseDnsmasqLeases(string(data)) {
				lease.Interface = downlink
				key := lease.MAC + "|" + lease.IP
				if !seen[key] {
					seen[key] = true
					leases = append(leases, lease)
				}
			}
		}
	}
	if leases == nil {
		leases = []model.Lease{}
	}
	return leases, nil
}

// ParseDnsmasqLeases parses dnsmasq lease-file content. Exported for tests.
func ParseDnsmasqLeases(content string) []model.Lease {
	var out []model.Lease
	for _, line := range strings.Split(content, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 3 {
			continue
		}
		expiry, _ := strconv.ParseInt(f[0], 10, 64)
		hostname := ""
		if len(f) >= 4 && f[3] != "*" {
			hostname = f[3]
		}
		if net.ParseIP(f[2]) == nil {
			continue
		}
		out = append(out, model.Lease{
			IP: f[2], MAC: strings.ToLower(f[1]),
			Hostname: hostname, ExpiresAt: expiry,
		})
	}
	return out
}
