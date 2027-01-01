# v0.1.7 真机测试记录

日期：2027-01-01（Asia/Shanghai）

## 环境

- PC：Windows 11，WLAN 上行（测试时为 WHUT-ISP）、Realtek 以太网下行；
  `pc-server v0.1.7` 以管理员权限运行在 `http://127.0.0.1:8081`，
  NetNat 共享开启，`auto_share=false`。
- 设备：Raspberry Pi 5 Model B Rev 1.0，Debian GNU/Linux 13 (trixie)，
  `6.18.65+rpt-rpi-2712` aarch64，用户 `wook`，有线 `192.168.137.10`。
  保存的 Wi-Fi 热点 `霸王龙的 iPhone` 在测重连时临时打开，连接后 WLAN 为
  `172.20.10.6`。
- 本机测试构建哈希（不是 GitHub Release 资产哈希）：
  - `pc-server-windows-amd64.exe`：
    `7ce129b09829596c3b34f3af5b2144efebd92c08abf5aee84a3b66194512894d`
  - Pi 上 `/usr/local/bin/pi-agent`：
    `a2b6d887c67620bd11405629412bfa5bbdd117d95cc6c57470a3c13aec71eb3e`

## 自动化检查

- `go test ./...`、`go vet ./...`（本机 Windows 与
  `GOOS=windows GOARCH=amd64` 交叉 vet）通过；新增测试覆盖：
  - `POST /api/wifi/saved/connect` 的参数校验、无 nmcli 的 503、
    `nmcli connection up uuid|id` 参数选择（不包含 password）；
  - PC 代理转发已保存网络重连的 POST 方法、请求体与 token；
  - SFTP `file.read` 的 modified/sha256、`file.write`（含过期基线
    conflict）、`file.create`（含 already_exists/大内容拒绝）、未知
    `file.*` 返回 bad_request。
- `scripts/build.ps1 -Version v0.1.7` 成功生成全部 7 个二进制、
  `README.md`、`install-agent.sh` 与 `SHA256SUMS.txt`。
- 前端 `node --check web/app.js` 通过；`$("id")` 引用与 HTML ID
  无缺失/无重复。
- 使用无头 Edge + CDP 与模拟 agent 的 UI E2E 通过：
  - 已保存 Wi-Fi 列表有「连接/删除」按钮；点连接真正发出
    `POST .../wifi/saved/connect`（`{uuid,name}`），界面显示新 SSID/IP
    并给当前网络显示「当前」徽标。
  - 监控窗口内点「打开 SSH」后两窗口同时可见、不重叠：
    SSH `800×884`，监控 `580×884`；监控轮询在 SSH 打开期间继续，
    关闭监控后轮询停止。
  - 文件编辑器模拟：编辑 dirty 状态、保存请求包含 `base_hash`、
    保存成功后 hash 更新并刷新目录；旧 hash 返回 conflict 时保留编辑内容并
    显示冲突；新建 `file.create` 路径/内容正确；「＋ 新建终端」会准备新的
    独立会话而不是复用当前连接。
  - 页面无运行时异常。

## 真实 Pi 的 SFTP 新建/编辑

通过最终 PC 服务 `/ws/ssh` 连接真实 Pi，对 `/home/wook`：

- 新建 `pihub-v017-test-<时间戳>.md`（49 字节，UTF-8 中文/✓）成功，
  `file.save.result.created=true`，读回内容和 SHA-256 一致；再次对同一路径
  `file.create` 返回 `already_exists`，原文件未被覆盖。
- 用首次读回的 `sha256` 作为基线 `file.write` 更新为 20 字节，保存成功后
  hash 改变，读回为新内容。
- 再用旧 hash 写入被拒绝（`conflict`），文件仍保持新内容。
- 写入含 NUL 的内容返回 `binary_file`；SFTP 操作期间同一 WebSocket 的终端
  仍执行 `uname -m` 并回显 `aarch64`。测试临时文件已清理。

## 真实浏览器端到端（最终 v0.1.7 8081）

- 打开真实监控：CPU 约 0.9%，温度 35.3°C，内存 3.4%，根分区 73.1%，
  4 个核心，约 24 个进程；4 张 Canvas 正常绘制。监控窗口内点「打开 SSH」
  后与 SSH 工作台并排显示（左右各 800/580 宽、884 高、不重叠）。
- 第一个真实终端连接 wook 成功并自动列出 `/home/wook` 31 项。
- 点「＋ 新建终端」并重新输入凭据，创建第二个独立终端到同一主机；
  两个标签均为 connected、各自文件列表均加载。分别向两个终端发送
  `echo PIHUB_TERM_ONE_MARKER` / `echo PIHUB_TERM_TWO_MARKER`，各终端的
  xterm 缓冲区只包含自己的标记，证明 PTY/输入输出独立。
- 通过第二个标签的 × 关闭它后，`state.sshSessions.length=1`，第一个终端仍为
  connected 且成为活动终端。
- 在侧栏点「＋ 新建文件」，输入 `pihub-ui-v017-test.md` 与内容后保存：
  状态显示已保存，新文件出现在目录列表；关闭编辑器后点击该文件可打开，
  修改为 `# UI 更新\n第二次保存 ✓\n` 并保存，SHA-256 基线更新，目录刷新完成。
  随后用 SSH `cat` 核对远端文件内容与界面一致，临时文件已删除。
- 全程监控窗口保持打开；页面运行时错误/未捕获异常/控制台错误均为 0。

## 已保存 Wi-Fi 真机重连

- Pi 的 NetworkManager 已保存唯一 Wi-Fi：`霸王龙的 iPhone`
  （UUID `4dd7b70d-ee59-4297-b8e6-a1fc1956bbc2`）。
- 热点未在范围时扫描只看到 WHUT-ISP/WHUT-DORM；临时打开手机热点后扫描到
  该 SSID（信号 92）。
- 通过 v0.1.7 agent 与 PC 代理调用
  `POST /api/devices/192.168.137.10/wifi/saved/connect`，请求体只有
  `{uuid,name}`，2.63 秒返回：
  `{"ok":true,"data":{"iface":"wlan0","ssid":"霸王龙的 iPhone","wlan_ip":"172.20.10.6"}}`。
- 随后直接读取 Pi `/api/info`：`wlan_ssid=霸王龙的 iPhone`、
  `wlan_ip=172.20.10.6`、`eth_ip=192.168.137.10`，有线管理地址不受影响。
  浏览器不会重新输入或传回 Wi-Fi 密码，nmcli 直接激活已保存 profile。

## 收尾状态与清理

- 最终 8081 运行 `pc-server v0.1.7`（管理员、NetNat sharing、
  `auto_share=false`），Pi 上最终 `pi-agent v0.1.7` active，
  设备 `wook` 在线且心跳性能摘要存在。
- 测试用临时 ed25519 公钥已从 Pi `~/.ssh/authorized_keys` 删除
  （`pihub-automation-v017` 匹配 0 行，文件为 0 行）；本地临时私钥/公钥已删除；
  Pi `/tmp/pihub-pi-agent-v017-*` 与临时文档全部删除。删除后的公钥认证复测为
  `Permission denied (publickey,password)`。
- 测试完成后热点可关闭；Pi 的有线地址与 PC 的 NetNat DHCP 仍正常。

## 已知限制（v0.1.7）

- 每个 SSH 终端是独立连接；切换/新建终端需要重新输入该连接的凭据，密码和
  私钥发送后即从表单清空，不用于自动重连。关闭标签会断开对应 SSH 会话。
- 文件编辑/新建只支持 ≤256 KiB 的 UTF-8 文本，权限由登录用户决定；不支持
  二进制、上传、删除、改权限或创建目录。旧 hash 冲突时不会覆盖，需重新载入。
- 已保存 Wi-Fi 重连依赖 NetworkManager profile 及其保存的密码；网络不在范围
  时失败并返回错误。旧版 pi-agent 返回 404，界面会提示升级。
- 浮动窗口的布局/大小只保存在当前页面内存，刷新后回到默认布局；小屏不够宽时
  改为上下堆叠。
