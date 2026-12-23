//go:build !linux && !windows

package sharer

import (
	"context"
	"fmt"
	"net"
	"runtime"
	"syscall"

	"github.com/wook-WYL/pi-hub/internal/model"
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

type stubSharer struct{ baseSharer }

func newPlatformSharer(mode string) NetSharer {
	return &stubSharer{baseSharer: baseSharer{
		mode: mode,
		info: model.ShareInfo{Status: model.ShareStatusOff, Mode: mode,
			Message: fmt.Sprintf("当前平台 %s 不支持网络共享后端；设备发现、Wi-Fi 配网代理与 SSH 终端仍可使用。", runtime.GOOS)},
	}}
}

func (s *stubSharer) Privilege() model.PrivilegeInfo {
	return model.PrivilegeInfo{Platform: runtime.GOOS,
		Warning: "此平台没有 Pi-Hub 共享后端（仅 Windows / Linux）。"}
}

func (s *stubSharer) EnableShare(ctx context.Context, uplink, downlink string, force bool) (model.ShareInfo, error) {
	return s.Status(), ErrUnsupported
}

func (s *stubSharer) DisableShare(ctx context.Context, downlink string) error {
	return ErrUnsupported
}

func (s *stubSharer) GetLeases(downlink string) ([]model.Lease, error) {
	return []model.Lease{}, nil
}
