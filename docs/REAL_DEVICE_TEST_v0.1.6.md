# v0.1.6 真机测试记录

日期：2026-12-23（Asia/Shanghai）

## 环境

- PC：Windows 11，WLAN 上行、Realtek 以太网下行；最终 `pc-server v0.1.6`
  以管理员权限运行在 `http://127.0.0.1:8081`（8080 被其它软件占用），
  NetNat 共享开启，自动共享关闭。
- 设备：Raspberry Pi 5 Model B Rev 1.0，Debian GNU/Linux 13 (trixie)，
  `6.18.65+rpt-rpi-2712` aarch64，用户 `wook`，有线地址 `192.168.137.10`，
  无线地址 `172.20.10.6`。
- 最终 Windows 二进制 `pc-server-windows-amd64.exe` SHA256：
  `7d237dce5b53a0675dba3a7d7d0767024efec8434451980cebb5434eba22b2a9`
  （修复只读未知 `file.*` 消息处理后重新构建并部署）。
- Pi 上 `/usr/local/bin/pi-agent` SHA256：
  `4d1787c3e0c8babea6fea453a1ade408c2af29747925ca74b9ebd0016fd31e30`。

## 自动化检查

- `gofmt -w cmd internal web`、`go test ./...`、`go vet ./...` 全部通过；
  额外对 `GOOS=linux CGO_ENABLED=0` 运行了 `go vet ./...`。
- `scripts/build.ps1 -Version v0.1.6` 生成全部 7 个二进制：
  Windows amd64/arm64、Linux amd64/arm64 的 pc-server，以及 Linux
  arm64/armv7/amd64 的 pi-agent，并生成 `SHA256SUMS.txt`。
- 前端 `node --check web/app.js` 通过；脚本中全部 `$("id")` 引用与
  `web/index.html` 的 ID 对应（无缺失、无重复）。
- agent/server 单测覆盖性能/进程端点的 token 401、正常 200、参数校验、
  不返回命令行参数；server 测代理转发查询参数和未知 IP 拒绝。
- sshproxy 单测覆盖路径清理、二进制/非 UTF-8 检测；Linux CI 路径包含
  in-process SFTP 集成测试。Windows 本机跳过该 in-process SFTP 测试，
  由真实 Pi 的 SFTP 验证补足。

## 真机性能/进程验证

升级 pi-agent 后读取真实 `/api/metrics`、`/api/metrics/history`、
`/api/processes`，并与 Pi 的 `/proc`、`free -b`、`df -B1 /`、`nproc`、
`ps`、`/sys` 对照：

- CPU 4 核（per-core 0.5/2/0/1 等动态值），总占用与负载随采样变化；
  频率 1500–1700 MHz（`scaling_cur_freq` 动态变化）；温度 40.8–42.5°C，
  与 `/sys/class/thermal/thermal_zone0/temp` 一致（例如 40.8°C ↔ 41900）。
- 内存 total `8453816320` 字节与 `free -b` 一致，used/percent 与
  `total-available` 的计算一致（例如 281 MB、3.3%，随时间小幅波动）。
- 根分区 total `30805991424`、used `21562552320`、free `7947243520`
  与 `df -B1 /` 完全一致，API 百分比 73.07%（`df` 四舍五入为 74%）。
- 运行时长约 1300–1900 秒，与 `/proc/uptime` 一致；userland 进程数约
  23–24（内核线程不计入）。
- 历史环形缓冲按 2 秒增长（重启 agent 后重新累积，实测 9→11 点），
  `interval_ms=2000`。历史只存在 agent 内存，不落盘。
- 进程列表排序/搜索/分页工作；真实返回包含 `pi-agent`（所属
  `pi-agent.service`）、NetworkManager、systemd 等，含 CPU%、RSS、线程数、
  运行时间；响应结构没有 `cmdline` 字段，也不采集完整命令行参数。
- PC v0.1.6 代理 `GET /api/devices/192.168.137.10/metrics|metrics/history|processes`
  正常转发并返回同样数据；最终设备心跳摘要含
  `cpu_percent, memory_percent, disk_percent, temperature_c`，卡片在线。

## SSH 工作台与 SFTP 真机验证

通过最终 8081 服务的 `/ws/ssh` 连接真实 Pi（临时 ed25519 测试密钥，
TOFU 指纹 `SHA256:AXjXZEY0i8hOLayg1Jg1kA2oYUwAGHbKv8MZrBE0iq4`）：

- `file.list` 空路径返回 home `/home/wook`，30 项；目录优先、隐藏文件
  存在（如 `.cache`、`.config`、`.docker`），带权限/大小/修改时间。
- `file.list /etc` 返回 183 项；`os-release` 以符号链接形式返回
  `is_symlink=true`, `target="../usr/lib/os-release"`。
- `file.read /etc/os-release` 返回 286 字节文本，含
  `PRETTY_NAME="Debian GNU/Linux 13 (trixie)"`；符号链接被正确跟随。
- `file.read /usr/bin/ls` 返回 `file.error code=binary_file`；
  `file.read /etc` 返回 `is_directory`；不存在的路径返回 `not_found`。
- 文件请求期间同一 WebSocket 的二进制终端输入/输出正常：执行
  `printf ...; uname -m` 收到 `aarch64` 回显。SFTP 使用同一个已认证
  `ssh.Client` 惰性打开，不二次登录、不新增监听端口。
- 协议只实现 `file.list` 和 `file.read`；没有上传、写文件、删除、
  改权限或远端执行消息。单目录最多 1000 项、预览上限 256 KiB，
  二进制/非 UTF-8 拒绝。

## 浏览器 UI 真实操作（无头 Edge + CDP）

- 对真实 Pi 打开监控面板：显示实际 CPU（约 0.1%）、温度 41.4°C、
  内存 3.3%、根分区 73.1%、4 个核心、约 24 个进程；4 张 Canvas
  均有绘制数据。
- 在真实 SSH 工作台用私钥登录成功（未保存私钥）：状态「已连接」，
  自动列出 `/home/wook` 30 项；点 `/etc` 快捷目录后点击 `os-release`
  预览显示 286 B 与 Debian 13 内容；关闭预览后点击内置「系统信息」，
  xterm 缓冲中出现 `Linux ... aarch64` 和 Debian 发行版信息。
- 页面运行时错误/未捕获异常/控制台错误均为 0。
- 另用本机 fake agent（65 个模拟进程、动态指标/历史和进程）做 UI
  边界测试：进程总数 65、分页 3 页、搜索 `proc-12` 命中 1 项、
  按内存排序首项 `proc-0`、下一页为第 2/3 页；关闭监控弹窗后轮询计数
  停止增长（面板隐藏时不轮询）。
- SSH 工作台边界：9 个内置只读指令快捷条与侧栏列表、添加自定义指令
  （`confirm=true` 写入 localStorage）、上移/下移/删除、默认确认取消时
  不发送、确认后以 `\r` 发送到当前会话；文件列表目录优先、隐藏文件
  开关（2→3 项）、只读预览内容以 `textContent` 渲染
  （测试内容 `<script>alert(1)</script>` 未被执行）；指令按钮在未连接
  时禁用。
- 未知的 `file.*` 类型（例如测试用 `file.write`）统一返回
  `file.error code=bad_request`，不会静默、不会执行任何写入。

## 本轮发现并修复的共享回归

在旧 v0.1.5 已开启共享时再次点击「开启共享」，DHCP 探测会收到
Pi-Hub 自己内置 DHCP 服务器（地址 `192.168.137.1`）的 Offer，误报
`router_detected`，但 NetNat 与 DHCP 仍在运行，状态不一致。

修复：

1. Windows `EnableShare` 在共享已 active 时幂等返回当前状态；若 active
   但下行网卡不同则提示先关闭共享，不再自探测。
2. `ProbeDHCP` 忽略 OfferFrom 属于本网卡自身 IPv4 的应答，避免其它残留
   的 ICS DHCP 端点误触发。

在最终 v0.1.6 上验证：干净启动 NetNat 返回 200/on；共享中再次调用
`/api/share/start` 仍返回 200 且 `share_state=sharing`；执行受控网卡
重置后内置 DHCP 成功发放租约 `192.168.137.10`（MAC
`2c:cf:67:77:b5:4b`, hostname `wook`）。

## 收尾状态与临时凭据清理

- 最终 8081 运行 `pc-server v0.1.6`，管理员权限，NetNat `sharing`，
  `auto_share=false`，设备 `wook` 在线且 metric 摘要存在，租约有效。
- Pi 上最终 `pi-agent v0.1.6` active，安装后哈希与构建产物一致。
- 测试用临时 ed25519 公钥已从 Pi `~/.ssh/authorized_keys` 删除
  （`pihub-automation-v016` 匹配 0 行，文件恢复 0 行）；本地临时私钥/公钥
  已删除；Pi `/tmp/pihub-pi-agent-v016*` 测试二进制已删除。删除后的
  公钥认证复测为 `Permission denied (publickey,password)`。

## 已知限制（v0.1.6）

- 性能与进程采集只支持 Linux agent；Windows 上 test stub 为空数据。
- 进程数只统计 userland 进程（跳过内核线程）；单进程 CPU% 以单核 100%
  为基准，可能超过 100%；采样窗口约 2 秒。
- 只有 10 分钟内存历史，agent/PC 重启后不保留；没有告警或持久化。
- SFTP 依赖远端 OpenSSH 的 sftp 子系统与登录用户权限；只读浏览/预览，
  不提供上传、编辑、下载、删除或执行远端文件；单目录最多 1000 项，
  文本预览最多 256 KiB。
- 自定义快捷指令保存在所在浏览器的 localStorage，不会跨浏览器/设备同步；
  命令由用户自行确认和承担后果，不要写入密码/Token。
