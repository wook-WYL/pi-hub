# Pi-Hub

跨平台（Windows / Linux）网页版嵌入式设备直连与配网工具。解决开发树莓派 / 嵌入式设备时的经典痛点：

- 网线直连共享 PC 的 Wi-Fi 又繁琐又不稳定；
- 不知道设备拿到了什么 IP；
- SSH 连接要开一堆工具；
- 切换无线配网要给设备接显示器键盘；
- 想快速查看树莓派负载、温度、磁盘、网络和占用资源的程序；
- 想一边在网页终端操作，一边浏览远端目录、编辑/新建文本文件、执行常用只读命令。

Pi-Hub 在 PC 上跑一个本地轻量 HTTP/WebSocket 服务，自动打开浏览器访问
`http://127.0.0.1:8080`；设备上跑一个小 agent，广播心跳并提供 Wi-Fi 配网 API。
不用 Electron/Qt/Tauri，PC 端单二进制（前端已 `//go:embed` 内置），设备端仅依赖
系统自带的 `nmcli`（NetworkManager）。

## 架构

```
┌──────────────────────── PC (Windows / Linux) ────────────────────────┐
│  pc-server (Go 单二进制)                                              │
│  ├─ Web UI (原生 HTML/CSS/JS + xterm.js, embed 内置)                  │
│  ├─ 网络共享 sharer                                                   │
│  │    Windows: NetNat + 内置 DHCP (默认) / ICS (回退)                 │
│  │    Linux:   nmcli ipv4.method shared (10.42.0.1/24)              │
│  │    开启前 DHCP Discover 探测, 发现外部路由器则拒绝 (可强制)          │
│  ├─ 设备发现 discovery: UDP 45678 心跳 + DHCP 租约合并 + SSH 探测      │
│  └─ SSH 代理: WebSocket <-> SSH PTY (密码/私钥, host key 策略)        │
└───────────────┬──────────────────────────────────┬───────────────────┘
           网线直连 (下行)                     Wi-Fi (上行, 有外网)
                │                                  │
┌───────────────▼──────────────────────────────────────────────────────┐
│  树莓派 / 嵌入式设备 (Raspberry Pi OS Bookworm/Trixie 等)               │
│  pi-agent (Go 单二进制, systemd 自启)                                  │
│  ├─ 每 3 秒 UDP 广播心跳 JSON (端口 45678)                             │
│  └─ HTTP API :18080  状态 / Wi-Fi 扫描·连接·已保存 (nmcli)            │
└──────────────────────────────────────────────────────────────────────┘
```

## 快速开始

### 1. PC 端

从发布包 `dist/` 里取对应平台的 `pc-server`，或自行编译（见下文）。

**Windows**：右键 `pc-server-windows-amd64.exe` →「以管理员身份运行」
（开启共享需要管理员权限；不提权也能打开页面做设备发现和 SSH，但页面顶部会明确提示）。
浏览器会自动打开 `http://127.0.0.1:8080`。

**Linux**：

```sh
chmod +x pc-server-linux-amd64
./pc-server-linux-amd64          # 普通用户可先试; 若开启共享报权限错误, 用 sudo
# sudo ./pc-server-linux-amd64
```

常用参数：

```
--listen 127.0.0.1:8080     监听地址 (默认 127.0.0.1:8080)
--no-browser                不自动打开浏览器
--share-mode netnat|ics     Windows 共享模式 (默认 netnat)
--config PATH               配置文件 (默认用户配置目录/pi-hub/config.json)
--known-hosts PATH          strict host key 策略用的 known_hosts
--host-key-policy tofu|strict|insecure   SSH host key 策略 (默认 tofu)
--version
```

### 2. 设备端（树莓派）

把发布包里的 `pi-agent-linux-arm64`（64 位系统）或 `pi-agent-linux-armv7`
（32 位系统）和 `install-agent.sh` 拷到树莓派上（U 盘 / scp 均可），然后：

```sh
chmod +x install-agent.sh
sudo ./install-agent.sh                 # 自动按架构选二进制, 装 systemd 并自启
# 可选: 给 agent API 加 token (推荐在不可信网络中使用)
sudo ./install-agent.sh --token '换成你的随机字符串'
```

脚本是幂等的：重复运行即升级二进制并重启服务。卸载：

```sh
sudo systemctl disable --now pi-agent
sudo rm /etc/systemd/system/pi-agent.service /usr/local/bin/pi-agent /etc/pi-hub-agent.env
sudo systemctl daemon-reload
```

也可以不用脚本直接前台运行调试：`./pi-agent-linux-arm64 --listen :18080`
（参数：`--token` / 环境变量 `PI_HUB_TOKEN`（兼容旧名 `PIHUB_TOKEN`）、`--broadcast-port`、`--interval`、
`--no-broadcast`、`--device-id`）。

### 3. 直连 + 配网流程

1. PC 连上 Wi-Fi（上行），用网线把树莓派接到 PC 的有线网卡（下行）。
2. 打开 Pi-Hub 页面，确认上行/下行网卡选择无误，点「开启共享」。
   - 开启前 Pi-Hub 会在下行网卡上发 DHCP Discover 探测 1.5 秒；如果已有路由器
     在发 DHCP（说明网线可能插到了真实局域网），会拒绝开启并说明原因，
     你确认无误后可二次确认强制开启。
3. 设备拿到地址后（Windows: `192.168.137.x`；Linux: `10.42.0.x`），
   pi-agent 的心跳会让它出现在「已发现设备」列表里，含型号、有线/Wi-Fi IP、SSH 是否可达。
   没装 agent 的设备只要拿到 DHCP 地址或出现在 ARP 表里也会出现
   （`has_agent=false`，可 SSH，配网按钮置灰并提示安装方式）。
4. 点设备卡片上的「Wi-Fi 配网」：扫描 → 选择 SSID → 输入密码 → 连接。
   agent 在设备上用 nmcli 连接并轮询 IP，成功后页面显示设备的 Wi-Fi IP。
   之后设备就可以拔掉网线、靠 Wi-Fi 独立工作了。
5. 点「SSH 终端」直接在浏览器里登录设备（密码或私钥，xterm.js 终端，支持窗口 resize）。

勾选「插线自动开启共享」后，Pi-Hub 会监听下行网卡链路（2 秒防抖），
插线自动开启、拔线自动关闭。所选网卡、模式等偏好保存在本地配置文件中，
下次启动自动恢复。

## 平台说明

### Windows：NetNat（默认）与 ICS（回退）

- **NetNat 模式**：给下行网卡配静态 IP `192.168.137.1/24`，通过 PowerShell
  检查/创建 `New-NetNat -Name "PiHubNat" -InternalIPInterfaceAddressPrefix "192.168.137.0/24"`，
  并在该接口启动 Pi-Hub 内置的轻量 DHCP 服务器（地址池 `192.168.137.10`–`192.168.137.100`，
  下发网关与 DNS）。NetNat 本身不带 DHCP，所以需要内置服务器。Windows 上
  DHCP 与外部 DHCP 探测通过 `IP_PKTINFO` 显式绑定选定的下行网卡，避免多宿主
  机器的默认路由把 DHCP 流量送到 Wi-Fi；DHCP 改为下发上行网卡真实的 DNS
  服务器（不把 NetNat 网关 `192.168.137.1` 当 DNS，NetNat 并不代理 DNS）。
- **ICS 模式**（`--share-mode=ics`）：调用 Windows 经典的 Internet Connection
  Sharing（COM `HNetCfg.HNetShare`），上行设为 public、下行设为 private；
  启用前会先把所有连接的共享关掉做一次强制重置，应对 ICS「假死」。
  ICS 自带 DHCP（同样是 `192.168.137.x`），此时 Pi-Hub 不启动自己的 DHCP；
  缺点是 Windows 不暴露 ICS 的租约表，设备发现依赖 agent 心跳、ARP 和主动 HTTP 探测。
- 两种模式都**需要管理员权限**；未提权时页面顶部和 API 都会明确提示，
  不会静默失败。
- Pi-Hub 发起的 agent 探测、配网代理和网页 SSH 会绑定下行网卡的本地 IPv4
  地址，避免 Windows 在多网卡下把直连网段流量误送给 Wi-Fi 默认路由。设备
  列表只合并已配置下行接口上的单播 ARP 邻居项。
- 关闭共享时的清理：停止内置 DHCP；删除名为 `PiHubNat` 且网段为
  `192.168.137.0/24` 的 NetNat；静态 IP `192.168.137.1` **只删除本进程
  自己添加的那一个**，避免误删你手动配的地址。注意：如果你开启共享后
  重启了 pc-server 再点关闭，静态 IP 可能残留（NAT 和 DHCP 仍会清理），
  可手动删除：
  `Remove-NetIPAddress -InterfaceAlias "以太网" -IPAddress 192.168.137.1`（管理员 PowerShell）。
- NetNat 与 ICS 不能同时使用；如果系统里已有其它软件创建的 NetNat 占用，
  Windows 可能拒绝新建，报错信息会显示在页面上。Hyper-V / WSL2 / Docker
  的虚拟网卡会被自动过滤，不会出现在网卡选择列表里。

### Linux：NetworkManager shared

- 通过 `nmcli` 管理名为 `pi-hub-share` 的连接：`ipv4.method shared`、
  地址 `10.42.0.1/24`（NetworkManager 自带 dnsmasq 发 DHCP），
  关闭共享执行 `nmcli con down pi-hub-share`（连接配置保留，下次开启更快）。
- 租约从 `/var/lib/NetworkManager/dnsmasq-*.leases` 解析并合并进设备列表。
- 权限：root 可直接操作；普通用户能否管理 NetworkManager 系统连接取决于
  polkit 策略。桌面版 Ubuntu/Debian/Fedora 通常允许当前登录用户；
  若开启失败并提示权限不足，可用 `sudo ./pc-server-linux-amd64` 运行，
  或为当前用户添加 polkit 规则允许
  `org.freedesktop.NetworkManager.settings.modify.system`。
- 未安装 NetworkManager 时（例如纯 netplan/systemd-networkd 环境），
  开启共享会明确报错并给出安装命令；设备发现、配网代理、SSH 仍可用。

### 设备端要求

- Raspberry Pi OS Bookworm/Trixie（arm64/armv7），或任何使用
  NetworkManager + systemd 的 Linux 嵌入式系统。
- 仅依赖 `nmcli` 做 Wi-Fi 操作；没有 nmcli 时 `/api/wifi/*` 返回
  `503 nmcli_unavailable` 并说明原因，心跳与状态接口仍工作。
- 性能监控/进程列表只读取 Linux 标准 `/proc` 与 `/sys`，不依赖 `top`、`ps`、
  Python 或额外软件包。文件浏览使用远端 OpenSSH 自带的 SFTP 子系统。
- agent 以 root 运行（systemd unit 中 `User=root`），因为 nmcli 修改
  系统连接需要权限。介意的话可改 unit 为普通用户并配 polkit 规则。

## 性能监控与 SSH 工作台

### 性能监控（只读）

- 设备卡片显示心跳摘要：CPU、温度、内存、根分区占用。
- 点击「性能监控」打开面板：CPU 总占用/各核心/负载/频率、温度、内存/Swap、
  根分区容量与整盘读写速率、网卡状态/IP/实时收发送速率、运行时长与进程数。
- 最近 **10 分钟**曲线（2 秒采样）由 agent 在内存中保留，不落盘、不新增数据库；
  agent 重启后历史清空。
- 进程表显示 PID、程序名、可执行文件基名、所属 systemd 服务、CPU%、内存、
  状态、线程数与运行时间，可按 CPU/内存排序、搜索、分页（每页最多 100）。
  **不返回完整命令行参数**，避免把参数里的 Token/密码暴露到界面。
- 浏览器只在监控面板打开时轮询（约 2 秒）；关闭面板或页面不可见时暂停。

### SSH 多终端与浮动窗口

- 原有 xterm.js 终端保留，弹窗改为大尺寸工作台：连接设置可折叠，终端工具栏
  支持复制选中、粘贴、清屏、字体缩放、全屏；左侧栏可隐藏/拖动调宽。
- 支持同一主机同时开多个独立终端标签：点「＋ 新建终端」打开连接设置并输入该会话
  凭据后连接，标签上的 × 关闭对应终端；其它标签保持运行。每个终端是独立的 SSH
  连接与 PTY，不共享命令历史；关闭窗口只隐藏窗口，不主动断开已有终端。
- 性能监控和 SSH 是两个可同时存在的浮动窗口：可从监控窗口点「打开 SSH」或从 SSH
  窗口点「性能监控」打开另一个，自动左右并排；标题栏可拖动、拖动边角可调整大小，
  窗口会按点击自动置顶，且各自的「全屏」仍可用。关闭一个不会关闭另一个。
- **文件**页签通过同一个已认证 SSH 连接按需打开 SFTP 子系统（不再次输入密码、
  不额外开放端口），支持目录浏览、面包屑、快捷目录、显示隐藏文件、符号链接目标、
  文件大小/时间/权限与文本阅读/编辑。
  - 点文件在编辑器中打开；可修改后点「保存」（或 Ctrl+S），也可点「＋ 新建文件」
    在当前目录新建 UTF-8 文本文件。新建使用独占创建，遇到同名文件会拒绝覆盖。
  - 文本上限 **256 KiB**；二进制/非 UTF-8 文件拒绝打开或保存；单目录最多返回
    1000 项。保存时携带打开时的 SHA-256 基线，若远端已被其它程序修改则提示冲突并
    拒绝覆盖（可「重新载入」）；没有上传、删除、改权限、创建目录或二进制编辑。
- **指令**页签与终端底部快捷条提供内置只读指令：系统信息、温度、内存、磁盘、
  网络、进程 Top、失败服务、Pi-Hub Agent 状态/日志、当前目录；点击直接发送到
  当前活动终端。
- 自定义指令保存在本机浏览器 `localStorage`（不保存密码/密钥/Token），支持
  上移/下移/删除；默认勾选「执行前确认」，内置只读指令不需确认。
- 配网弹窗的已保存网络每项都有「连接」按钮（当前网络显示「重新连接」），通过
  NetworkManager 直接激活已保存配置，不需要重新输入或传回 Wi-Fi 密码。

## SSH 与安全模型

- pc-server 默认只监听 `127.0.0.1:8080`，同源访问、无 CORS。
  若用 `--listen 0.0.0.0:8080` 暴露到局域网，等于把 SSH 终端和共享控制
  暴露给同网段所有人，启动时会打印警告——只在可信网络这样做。
- SSH 密码/私钥经浏览器 WebSocket 首帧 JSON 传给本机 pc-server，
  只在内存中使用：**不落盘、不写日志、不存 localStorage**，发送后前端立即清空输入框。
  Wi-Fi 密码同理，只经本机服务转发给设备 agent，再由 agent 以参数数组方式
  传给 `nmcli`（防命令注入），不写日志。
- Host key 策略（`--host-key-policy`，页面上也可切换）：
  - `tofu`（默认）：首次连接接受并把 SHA256 指纹显示在页面上、固定到
    浏览器 localStorage；之后指纹变化会**中止连接**并告警
    （设备重装系统或中间人）。确认是重装后，按页面提示清除固定指纹再连。
  - `strict`：用 `--known-hosts`（默认 `~/.ssh/known_hosts`）严格校验，
    文件不存在时明确报错，不会降级。
  - `insecure`：不校验，页面有醒目警告；仅建议在隔离的直连网线环境临时使用。
- agent token：`--token` / 环境变量 `PI_HUB_TOKEN`（兼容 `PIHUB_TOKEN`）
  设置后，`/api/*` 需要 `Authorization: Bearer <token>` 头
  （也接受 `X-PiHub-Token`），心跳里 `token_required=true`。
  配网弹窗里填的 token 只存浏览器 sessionStorage 并经 pc-server 转发，
  不持久化到服务端配置。`/healthz` 始终免鉴权（只返回状态与 device_id）。
- 配网代理防 SSRF：`/api/devices/{ip}/wifi/...?port=` 中的 IP 必须是
  已发现设备（心跳/租约/ARP）的地址，或位于当前共享网段内，且为
  私有/回环/链路本地地址，port 有界（1–65535）；无法代理到任意内网地址。
- 性能/进程代理沿用相同的设备与网段校验；新端点均为只读，并受 agent token 鉴权。
  SFTP 文件浏览/编辑复用终端已经认证的 SSH `ssh.Client`，不额外保存凭据；写入权限
  完全由远端 SSH 登录用户决定（不 sudo 提权），仅支持 ≤256 KiB 的 UTF-8 文本，
  新建不覆盖已有文件，保存带 SHA-256 冲突检测。文件名与编辑内容按纯文本处理；
  自定义快捷指令只存浏览器本地，可能含敏感信息时请勿写入。
- 已保存 Wi-Fi 重连只把 `uuid`/`name` 发给 agent，由 agent 以参数数组执行
  `nmcli connection up uuid|id ...`；密码由 NetworkManager 从已有配置中读取，
  不经过浏览器，也不写入日志。
- 配置文件（`config.json`，权限 0600）只存网卡选择、模式、SSH 用户名等偏好，
  不存任何密码、密钥或 token。

## API 概览

统一响应信封：`{"ok":true,"data":{...}}` 或
`{"ok":false,"error":{"code":"...","message":"..."}}`（错误时 data 可能仍带详情）。

### pc-server

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/status` | 平台、管理员/root 权限、上行/下行、自动共享、`share_state`（idle/sharing/router_detected/error）、错误信息 |
| GET | `/api/interfaces` | 物理网卡列表（虚拟网卡已过滤，含建议角色） |
| GET | `/api/devices` | 已发现设备（心跳 + 租约合并，含在线/SSH 可达） |
| GET/PUT | `/api/config` | 读取/保存偏好（网卡、模式、自动共享等） |
| POST | `/api/share/config` | 保存并应用 `{uplink, downlink, auto_share, share_mode}`（共享中不可切换 share_mode） |
| POST | `/api/share/start` | `{uplink, downlink, force}` 手动开启共享；检测到外部路由器返回 `409 router_detected` |
| POST | `/api/share/stop` | 手动关闭共享并清理 |
| POST | `/api/share/enable` / `/api/share/disable` | start/stop 的别名 |
| GET | `/api/share/leases` | 当前 DHCP 租约 |
| GET | `/api/devices/{ip}/wifi/scan?port=18080` | 代理到设备 agent 扫描 Wi-Fi（也接受 device_id 代替 ip） |
| POST | `/api/devices/{ip}/wifi/connect?port=18080` | `{ssid, password}` 代理连接，返回 `wlan_ip` |
| GET | `/api/devices/{ip}/wifi/saved?port=18080` | 已保存 Wi-Fi 列表 |
| DELETE | `/api/devices/{ip}/wifi/saved?port=18080&name=` | 删除已保存网络 |
| POST | `/api/devices/{ip}/wifi/saved/connect?port=18080` | `{uuid,name}` 激活已保存 Wi-Fi 配置（无需重新输入密码） |
| WS | `/ws/events` | 实时推送 `{type:"state",status,devices}`（状态变化时推送，前端断开自动重连+轮询兜底） |
| WS | `/ws/ssh?host=<ip>&port=22&user=<user>` | SSH 终端：首帧鉴权 JSON `{password}` 或 `{private_key}`，之后二进制=终端 IO，文本 JSON=`resize` / `input` / `file.list` / `file.read` / `file.write` / `file.create`；删除/上传/任意命令类型返回 `file.error` |
| GET | `/api/devices/{ip}/metrics?port=18080` | 代理到 agent 的最新性能快照 |
| GET | `/api/devices/{ip}/metrics/history?port=18080&minutes=10` | 代理到 agent 的内存历史曲线（1–10 分钟） |
| GET | `/api/devices/{ip}/processes?port=18080&sort=cpu&limit=30&offset=0&q=` | 代理到 agent 的进程列表（只返回程序名/可执行文件基名，不含命令行参数） |

### pi-agent（设备 :18080）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/healthz` | 健康检查（免 token） |
| GET | `/api/info` | 主机名、型号、双网卡 IP/MAC、当前 Wi-Fi SSID、CPU 温度（`cpu_temp_c`，读不到为 null）、运行时长 |
| GET | `/api/status` | `/api/info` 的别名 |
| GET | `/api/wifi/scan` | nmcli 扫描（去重、按信号排序） |
| POST | `/api/wifi/connect` | `{ssid, password}` 连接并轮询 IP（超时报错） |
| GET | `/api/wifi/saved` | 已保存 Wi-Fi 配置 |
| DELETE | `/api/wifi/saved?uuid=&name=` | 删除已保存配置 |
| POST | `/api/wifi/saved/connect` | `{uuid,name}`：激活已保存的 Wi-Fi profile（NetworkManager 使用其已保存密码） |
| GET | `/api/metrics` | 最新性能快照：CPU/各核/负载/频率/温度、内存、根分区/整盘 I/O、网络速率 |
| GET | `/api/metrics/history?minutes=10` | 最近 10 分钟（2 秒采样，内存环形缓冲）历史点 |
| GET | `/api/processes?sort=cpu&limit=30&offset=0&q=` | 进程列表；`sort=cpu|mem`、`limit` 1–100、支持程序/服务/PID 搜索 |

心跳协议：agent 每 3 秒向所有激活 IPv4 网卡的广播地址 UDP `45678` 发送 JSON：
`device_id, hostname, model, eth_ip, eth_mac, wlan_ip, wlan_ssid,
agent_port, token_required, timestamp, metrics（可选摘要）`。`metrics` 包含
`cpu_percent, memory_percent, disk_percent, temperature_c`，用于设备卡片快速显示；
旧版 agent 不带该字段时仍兼容。PC 端合并策略：UDP 心跳 + DHCP 租约表 +
ARP/邻居表扫描（Linux 读 `/proc/net/arp`；Windows 用 PowerShell
`Get-NetNeighbor` 结构化输出）+ TCP :22 探测，按 MAC/IP 合并为统一设备列表，
以 `has_agent` 区分是否装了 agent；共享开启时还会对共享网段做受控 ARP 探测
（每主机一个 UDP 包触发邻居解析）。PC 端以心跳来源 IP 校正设备地址，
超过 10 秒无心跳判离线（卡片淡出），10 分钟后从列表移除。

## 排障

- **页面顶部提示需要管理员权限（Windows）**：关掉 pc-server，右键
  「以管理员身份运行」。发现/SSH 不受影响，只有开启共享需要。
- **开启共享提示检测到路由器**：下行网卡所在网段已有 DHCP 服务器。
  确认网线是直连设备而不是插在交换机/路由器上；确认无误可二次确认强制开启。
- **Windows 开启共享失败 / NetNat 报错**：检查是否已有其它 NetNat
  （`Get-NetNat`）、WinNAT 服务是否可用、是否有软件占用 `192.168.137.0/24`；
  实在不行试 `--share-mode=ics`。ICS 假死时重启 ICS 服务或改回 NetNat。
- **Linux 开启共享报 nmcli 权限/超时**：用 sudo 运行，或配置 polkit；
  确认 NetworkManager 正在运行（`systemctl status NetworkManager`）。
- **设备不出现在列表**：确认共享已开启且设备拿到 IP；设备上
  `systemctl status pi-agent`、`journalctl -u pi-agent -f`。
  Pi-Hub 会尝试创建 `PiHub-DHCP`（UDP 67）与 `PiHub-Discovery`（UDP 45678）
  两条入站规则；若创建失败仍会继续开启共享，但入站 DHCP/心跳可能被过滤。
  `New-NetFirewallRule` 报“终结点映射器中没有更多的终结点可用（1753）”时，
  通常不是 Pi-Hub 权限问题，而是 Windows Defender Firewall 服务（`MpsSvc`）
  未运行或服务注册损坏；用 `Get-Service MpsSvc`、`sc qc mpssvc` 检查。
  修复前仍可通过主动 HTTP 扫描发现已拿到 IP 的设备，但 DHCP 需要放行 UDP 67。
- **配网扫描/连接失败**：设备上手动试 `nmcli device wifi list`；
  无 nmcli 会返回 `nmcli_unavailable`；密码错误时 nmcli 报错会原样显示；
  连接成功但拿不到 IP 多半是路由器 DHCP 问题。
- **SSH 连不上**：看设备卡片上 SSH 是否可达；确认设备已开启 SSH
  （树莓派：`sudo systemctl enable --now ssh`）；指纹不匹配见上文 TOFU 说明。
- **端口被占**：`--listen 127.0.0.1:18080` 换端口；agent 用 `--listen :18081`
  时心跳会自动带上新端口。

## 已知限制

- 共享后端仅 Windows 与 Linux（NetworkManager）；macOS 上 pc-server 可运行，
  设备发现/配网/SSH 可用，但开启共享返回不支持。
- Windows ICS 模式下拿不到 DHCP 租约表，未装 agent 的设备不会被发现。
- DHCP 探测在无特权时可能绑定不到 UDP/68 而降级为临时端口，个别路由器
  只回复 68 端口，探测可能漏报；此时仍可通过页面状态人工判断。
- 内置 DHCP 服务器租约只存内存，pc-server 重启后租约表清空
  （设备续租/重连后会重新出现）。
- Wi-Fi 配网只支持 NetworkManager 管理的无线网卡；隐藏 SSID 需手动输入 SSID 连接。
- Windows NetNat 当前只做 IPv4 NAT，不提供 IPv6 转发；从设备访问公网 IPv6
  会失败（支持 Happy Eyeballs 的程序通常会自动回退 IPv4）。
- 若 PC 和 Pi 所在 Wi-Fi 开启了客户端隔离（AP isolation，常见于校园网），
  拔掉网线后 PC 仍无法直连 Pi 的无线 IP；Pi 自身可以通过无线正常上网。此时
  请换用不隔离的网络或手机热点验证“拔线后网页访问”。
- SSH 多终端的每个终端都是独立连接；切换或新建终端需要重新输入该连接的凭据，
  密码/私钥发送后都会从表单清空，不用于自动重连。关闭终端标签会断开该终端对应的
  SSH 会话。
- SFTP 编辑/新建仅支持 ≤256 KiB 的 UTF-8 文本，由登录用户的文件权限决定能否
  保存或新建；不支持二进制编辑、目录创建、删除、上传或改权限。打开后远端文件被
  改动时保存会返回冲突而不覆盖，需要重新载入。
- 已保存 Wi-Fi 重连依赖 NetworkManager 已有的 profile 和其中保存的密码；目标
  网络不在范围、凭据失效或 profile 损坏时会返回明确错误，仍可在配网弹窗重新输入
  密码连接。新接口需要 v0.1.7 及以上的 pi-agent。
- 浮动窗口布局和大小仅在当前页面内存中保留，刷新后回到默认并排/居中布局；小屏
  宽度不足并排时会改为上下堆叠，可手动拖动/调整大小。

## 开发与构建

需要 Go 1.22+。前端是原生 HTML/CSS/JS，无 Node 构建链；
xterm.js 5.5.0 与 xterm-addon-fit 0.10.0 已 vendored 在 `web/vendor/`
（来源与许可证见 `web/vendor/README.md`），运行时不依赖 CDN；
仅当 vendor 文件被人为删除时，前端才会回退到 jsDelivr CDN 并在页面提示。
PC 端文件浏览使用纯 Go 客户端 `github.com/pkg/sftp v1.13.9`（不引入 CGO 或额外
系统依赖），曲线为原生 Canvas 绘制。

```sh
go mod tidy
gofmt -l .
go vet ./...
go test ./...

# 本地运行
go run ./cmd/pc-server --no-browser
go run ./cmd/pi-agent --no-broadcast --listen :18080

# 交叉编译全部发布二进制到 dist/（含 SHA256SUMS.txt）
./scripts/build.sh            # Linux/macOS
.\scripts\build.ps1           # Windows PowerShell
```

目录结构：

```
pi-hub/
├── cmd/pc-server/     PC 端入口（参数、开浏览器、HTTP/WS 服务）
├── cmd/pi-agent/      设备端入口（心跳 + Wi-Fi API）
├── internal/
│   ├── model/         共享数据结构与 API 信封
│   ├── sharer/        跨平台共享接口、DHCP 探测/服务器、Win/Linux 实现
│   ├── discovery/     UDP 心跳监听、租约合并、SSH 探测
│   ├── sshproxy/      WebSocket <-> SSH PTY 代理
│   ├── sysmon/        设备端 /proc /sys 只读性能与进程采集（Linux，含 stub）
│   ├── wifi/          nmcli 封装（扫描/连接/已保存/删除）
│   ├── agent/         pi-agent 核心（状态采集、心跳、HTTP API）
│   ├── server/        pc-server 核心（REST、agent 代理、静态资源）
│   └── config/        本地 JSON 配置持久化
├── web/               前端（embed 内置，vendor/ 为 xterm.js）
└── scripts/           install-agent.sh / build.sh / build.ps1
```

## 通过 GitHub 部署

仓库：<https://github.com/wook-WYL/pi-hub>

- **CI**（`.github/workflows/ci.yml`）：每次 push 到 `main` 或提 PR 时自动跑
  `gofmt` 检查、`go vet`（含 Windows 目标）、`go test ./...`，并交叉编译
  Linux/Windows amd64 的 pc-server 与 arm64/armv7 的 pi-agent。
- **Release**（`.github/workflows/release.yml`）：推送 `v*` 标签（或在
  Actions 页面手动运行并填版本号）后，自动构建全部 7 个二进制并发布为
  GitHub Release，附 Linux tar.gz / Windows zip 打包与 `SHA256SUMS.txt`。

发布新版本：

```sh
git tag v0.1.0
git push origin v0.1.0
# 然后到仓库 Releases 页面下载对应平台的包即可
```

树莓派上可直接从 Release 下载 agent 并安装（以 arm64 为例）：

```sh
curl -LO https://github.com/wook-WYL/pi-hub/releases/latest/download/pi-agent-linux-arm64
curl -LO https://github.com/wook-WYL/pi-hub/releases/latest/download/install-agent.sh
chmod +x install-agent.sh
sudo ./install-agent.sh
```

## 真机验证

Windows + Raspberry Pi 5 的测试记录：

- v0.1.7：多终端、已保存 Wi-Fi 重连、SFTP 文本新建/编辑、监控/SSH 双窗口 —
  [docs/REAL_DEVICE_TEST_v0.1.7.md](docs/REAL_DEVICE_TEST_v0.1.7.md)
- v0.1.6：性能监控、进程/服务列表、SSH SFTP 文件浏览与快捷指令 —
  [docs/REAL_DEVICE_TEST_v0.1.6.md](docs/REAL_DEVICE_TEST_v0.1.6.md)
- v0.1.5：NetNat/ICS、DHCP、发现与 Wi-Fi 配网修复 —
  [docs/REAL_DEVICE_TEST_v0.1.5.md](docs/REAL_DEVICE_TEST_v0.1.5.md)

## License

MIT，见 `LICENSE`。`web/vendor/` 内第三方库为各自的 MIT 许可证。
