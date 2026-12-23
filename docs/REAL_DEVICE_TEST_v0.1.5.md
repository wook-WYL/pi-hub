# Pi-Hub v0.1.5 Windows + Raspberry Pi 5 真机测试记录

测试日期：2026-12-23。测试对象为 Windows PC 通过网线直连 Raspberry Pi 5。

## 环境

- **PC**：Windows 11（build 26300），Realtek PCIe GbE 有线网卡（下行），RZ616 Wi‑Fi（上行）。
  `127.0.0.1:8080` 被 National Instruments 的 `NI Application Web Server` 占用，
  因此 Pi-Hub 自动使用 `http://127.0.0.1:8081`。
- **设备**：Raspberry Pi 5 Model B Rev 1.0，Debian GNU/Linux 13 (trixie)，
  内核 `6.18.65+rpt-rpi-2712`，aarch64；`pi-agent` 以 systemd 服务运行。
  有线地址 `192.168.137.10`，网卡 MAC `2c:cf:67:77:b5:4b`。
- **连接方式**：PC Wi‑Fi 联网；PC 有线网口与 Pi 网口直连。

## 本轮发现并修复的问题

### 1. Windows 多网卡下 DHCP/探测流量被错误路由（核心问题）

**现象**：树莓派已发送 `0.0.0.0:68 → 255.255.255.255:67` 的 DHCP Discover，
但内置 DHCP 收不到/回包到不了设备；主动 HTTP 探测也从 Wi‑Fi 发出。

**根因**：Windows 上多网卡主机上，绑定 `0.0.0.0` 的 UDP socket 将 DHCP 广播回包
发往默认路由（Wi‑Fi）；直连网段 `192.168.137.0/24` 虽然存在于路由表，OS 的
出站选择仍可能走 Wi‑Fi 默认路由。

**修复**：
- Windows 上通过 `IP_PKTINFO`（`WSACMSGHDR`/`IN_PKTINFO`）为 DHCP 回包和
  DHCP 探测指定下行接口与源地址；接收时按 control message 中的接口索引过滤。
- agent HTTP 探测、配网代理、网页 SSH 与 SSH 可达性探测绑定下行网卡的本地 IPv4 地址。
- 绑定只针对配置的下行网卡同网段目标，其它网络流量不受影响。

### 2. Windows 防火墙服务注册损坏（环境问题，已在主机上修复）

**现象**：`New-NetFirewallRule`/`Get-NetFirewallProfile` 报 1753
“终结点映射器中没有更多的终结点可用”；抓包显示 DHCP Discover 到达 TCP/IP 层后
被 WFP 以 `INET: receive inspection` / `Inspection drop` 丢弃。

**根因**：`MpsSvc` 服务注册缺少 `ImagePath`，事件日志 7000 报“系统找不到指定的路径”，
导致服务无法启动、Pi-Hub 规则无法创建，同时入站 DHCP 仍被过滤。

**主机修复**（经用户同意，备份后执行）：
- 备份：`mpssvc-service-before-repair.reg`（未提交版本库）。
- 补回 `ImagePath = %SystemRoot%\System32\svchost.exe -k LocalServiceNoNetworkFirewall -p`。
- 本机原 `LocalServiceNoNetworkFirewall` 宿主进程无法原地重载，启动 `MpsSvc` 报
  service SID 类型不兼容；因此保留 restricted SID，新建独立 svchost 组
  `LocalServiceNoNetworkFirewallPiHub` 仅承载 `mpssvc`。
- 修复后 `MpsSvc` Running，`Get-NetFirewallProfile` 正常，Pi-Hub 创建了
  `PiHub-DHCP`（UDP 67）与 `PiHub-Discovery`（UDP 45678）两条入站 Allow 规则。

### 3. 链路波动时手动共享被自动关闭

未勾选“插线自动共享”时，关闭或重启有线网卡仍会触发 `DisableShare`，导致 DHCP/NAT
在设备最需要地址时被拆掉。现在链路监听只在 `auto_share=true` 时执行自动开/关；
手动共享可跨网卡重协商、设备重启存活。已补测试覆盖。

### 4. 设备卡片重复

DHCP/ARP/主动探测先生成的占位卡片被标成“已装 Agent”后，首次 UDP 心跳因 device_id
不同而新建第二张卡片。现心跳会按 MAC/IP 合并占位卡片并更新为真实 `rpi-*` ID。
最终列表只保留一张在线卡片。

### 5. 设备发现混入无关 ARP/虚拟网卡

Windows `Get-NetNeighbor` 返回 WAN 网关、组播/广播和 VMware 网段条目，曾被当成设备；
中文 Windows 的 `本地连接* 9/10`（Wi-Fi Direct 虚拟适配器）也出现在网卡下拉框。
现在：
- 只合并已配置下行网卡上的条目；解析器无接口名时只接受下行同网段地址。
- 拒绝组播/广播/全零 MAC 与组播/广播/环回/未指定 IP。
- 虚拟网卡名称过滤补充 `本地连接*`。

### 6. NetNat 配置竞态

`New-NetIPAddress` 偶尔与 Windows 自动恢复的 ICS/`SharedAccess` 抢占
`192.168.137.1`，报 `Instance MSFT_NetIPAddress already exists`。现在创建失败后复核
目标网卡上是否已出现精确的 `192.168.137.1/24`，存在则复用；只有本进程实际创建的
地址才会在关闭共享时删除。

### 7. DNS 延迟（约 5 秒）

DHCP 原先下发的首个 DNS 是 NetNat 网关 `192.168.137.1`，但 NetNat 不提供 DNS 代理，
导致每次先超时再回退。现在从上行网卡读取真实 DNS 服务器写入 DHCP option 6
（读取失败时有公共 DNS 回退）。实测 Pi 解析耗时由 **5.05 s → 0.035 s**。

### 8. agent 上报的 Wi‑Fi SSID 错误

`nmcli device status` 的 CONNECTION 是配置名（如 `netplan-wlan0-WHUT-ISP`），不是 SSID。
现在从 `nmcli device wifi list` 的 in-use 行取真实 SSID，找不到时才回退配置名。
实测由 `netplan-wlan0-WHUT-ISP` 修正为 `WHUT-ISP`。

## 最终验证结果（v0.1.5）

| 场景 | 结果 |
|---|---|
| NetNat 共享从空状态开启 | 200；`share_state=sharing`、`mode=netnat`，消息无防火墙警告 |
| DHCP（NetNat 内置服务器） | 收到 Discover→Offer→Request→Ack；租约 `192.168.137.10`，主机名 `wook` |
| PC→Pi Ping / TCP 22 / TCP 18080 | 正常；agent 返回 Pi 5 / Debian 13 / aarch64 |
| 设备发现 | 一张在线卡片 `rpi-05de6f5c`，`has_agent=true`、`ssh_reachable=true`，Wi‑Fi SSID 正确 |
| Pi 经 Windows NetNat 上网 | 默认路由 `eth0 via 192.168.137.1 metric 100`；HTTPS 200，Windows 有 Pi 的 NAT 会话 |
| Pi DNS | 直接使用上行 DNS，解析约 0.035 s |
| 网页 SSH WebSocket | 经 `/ws/ssh` 使用私钥登录，PTY 执行成功，返回 `PIHUB_WS_OK aarch64`、`wook`、`SHA256` 指纹 |
| 手动 IP 注册卡片 | `POST /api/devices/manual` 返回 `agent_found=true`，不产生重复卡片；公网 IP 被拒 |
| Wi‑Fi 扫描 | `GET /api/devices/…/wifi/scan` 返回信号、安全类型、信道 |
| Wi‑Fi 配网（开放 SSID） | Pi-Hub 代理连接成功；同 SSID 重连、切换到另一开放 SSID（新 IP 生效）再切回原 SSID 均成功 |
| 已保存 Wi‑Fi 删除 | 通过 Pi-Hub DELETE 删除临时配置；仅保留原 `netplan-wlan0-WHUT-ISP` 配置 |
| 模拟拔线 | 禁用 PC 有线网卡期间共享保持 active；Pi 删除有线默认路由并改走 Wi‑Fi，约数秒后 HTTPS 恢复；重新插线后自动重新 DHCP 并恢复 Ping/Agent/SSH |
| 自动共享 | 开启 auto_share → 断链后共享自动关闭；恢复链路后自动重新开启并重新拿到租约；随后恢复用户原 `auto_share=false` 偏好且保持共享开启 |
| ICS 回退模式 | 启用成功（HTTP 200）；网卡重协商后 Pi 仍能 Ping/SSH/上网，`dhcp_server_identifier=192.168.137.1` 来自 Windows ICS，DNS 也由 ICS 正常代理 |
| 工具链 | `go test ./...`、`go vet ./...`、`gofmt -l` 全部通过；7 个发布二进制构建成功 |

## 未验证 / 环境限制

- **Linux 作为 PC 侧共享主机**：本轮只有 Windows PC，未运行 Linux `nmcli ipv4.method shared` 实测。
- **WPA2/WPA3 密码成功路径、隐藏 SSID**：本轮使用现场两个开放 SSID 完成完整 API/UI 流程；没有可用的加密热点凭据。
  错误密码提示路径未在真机刻意触发。
- **拔线后 PC 通过 Wi‑Fi 直连 Pi**：现场 Wi‑Fi 疑似开启客户端隔离（PC 到 Pi 的 Wi‑Fi IP
  Ping/18080 均超时）。拔线期间 Pi 自身通过 Wi‑Fi 上网仍成功；在不隔离的网络/热点下
  拔线后网页访问预计可用，但本网络无法验证最后一跳。
- **IPv6**：Windows NetNat 只做 IPv4，Pi 访问 IPv6 目标失败；支持 Happy Eyeballs 的应用会回退 IPv4。
- **8080 端口**：被本机 National Instruments 服务占用，本轮未停止该第三方服务；
  Pi-Hub 运行在 8081。
- **ICS 租约表**：Windows 不暴露，只验证了租约续期及续网行为，UI/API 租约列表为空属已知行为。

## 清理与当前状态

- Pi 上临时测试公钥已从 `/home/wook/.ssh/authorized_keys` 删除（文件恢复为 0 行），
  本地临时私钥已删除；`/tmp` 测试脚本/二进制已清理。未修改 Pi 上的 `netplan` 配置或原 Wi‑Fi 配置。
- 测试期间切到 ICS 的共享已关闭，配置恢复为默认 `share_mode=netnat`、`auto_share=false`；
  Pi-Hub 最终版本 v0.1.5 保持运行，NetNat 共享开启，Pi 已连接并获得租约。
- 主机防火墙服务修复保留（用户同意），备份文件未提交仓库。PC 的 `127.0.0.1:8081` 可用。
