"use strict";
/* Pi-Hub frontend: vanilla JS, no build chain.
   Secrets policy:
   - SSH/Wi-Fi passwords and private keys: form fields + memory only,
     never localStorage/sessionStorage, cleared after sending.
   - Agent token: sessionStorage only (cleared when the tab closes).
   - localStorage: theme, pinned SSH host fingerprints, SSH username. */

const $ = (id) => document.getElementById(id);
const state = {
  status: null,
  devices: [],
  interfaces: [],
  wifiDevice: null,
  wsConnected: false,
  sshSessions: [],       // [{id,label,host,port,user,term,fit,ws,pane}]
  activeSessionId: null,
  sessionSeq: 0,
};
const monitor = {
  device: null,
  timer: null,
  historyTimer: null,
  busy: false,
  procBusy: false,
  historyBusy: false,
  latest: null,
  history: [],
  sort: "cpu",
  offset: 0,
  limit: 30,
  query: "",
  total: 0,
  authBlocked: false,
  unavailable: false,
};
const SSH_CMDS_KEY = "pihub-quick-commands-v1";
const SSH_SIDEBAR_KEY = "pihub-ssh-sidebar-width";
const SSH_FONT_KEY = "pihub-ssh-font-size";
let sshReqSeq = 0;
let sshForceNew = false;
let sshEditor = null;
let sshMaximized = false;
let sshRestoreGeometry = null;

/* ---------- theme ---------- */
function applyTheme(theme) {
  if (theme === "light" || theme === "dark") document.documentElement.dataset.theme = theme;
  else delete document.documentElement.dataset.theme;
}
applyTheme(localStorage.getItem("pihub-theme") || "auto");
$("themeBtn").addEventListener("click", () => {
  const cur = localStorage.getItem("pihub-theme") || "auto";
  const next = cur === "auto" ? "dark" : cur === "dark" ? "light" : "auto";
  localStorage.setItem("pihub-theme", next);
  applyTheme(next);
  toast("主题：" + (next === "auto" ? "跟随系统" : next === "dark" ? "深色" : "浅色"));
});

/* ---------- helpers ---------- */
function toast(msg, isError) {
  const el = document.createElement("div");
  el.className = "toast" + (isError ? " error" : "");
  el.textContent = msg;
  $("toasts").appendChild(el);
  setTimeout(() => el.remove(), isError ? 8000 : 4000);
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
    ...opts,
  });
  let body = null;
  try { body = await res.json(); } catch (_) { /* non-JSON */ }
  if (!res.ok || (body && body.ok === false)) {
    const err = new Error((body && body.error && body.error.message) || ("HTTP " + res.status));
    err.code = body && body.error && body.error.code;
    err.data = body && body.data;
    err.status = res.status;
    throw err;
  }
  if (!body) return null;
  return body.data !== undefined ? body.data : body; // agent connect returns flat {ok,ssid,wlan_ip}
}

function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function fmtSeen(unix) {
  if (!unix) return "—";
  const diff = Math.max(0, Math.floor(Date.now() / 1000) - unix);
  if (diff < 5) return "刚刚";
  if (diff < 60) return diff + " 秒前";
  if (diff < 3600) return Math.floor(diff / 60) + " 分钟前";
  return new Date(unix * 1000).toLocaleTimeString();
}

function setBusy(btn, busy, label) {
  if (busy) {
    btn.dataset.label = btn.textContent;
    btn.textContent = label || "处理中…";
    btn.disabled = true;
  } else {
    if (btn.dataset.label) btn.textContent = btn.dataset.label;
    btn.disabled = false;
  }
}

function fmtNum(v, digits = 0) {
  const n = Number(v);
  return Number.isFinite(n) ? n.toFixed(digits) : "—";
}
function fmtPct(v) {
  const n = Number(v);
  return Number.isFinite(n) ? n.toFixed(1) + "%" : "—";
}
function fmtBytes(n) {
  n = Number(n);
  if (!Number.isFinite(n) || n < 0) return "—";
  if (n < 1024) return Math.round(n) + " B";
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let v = n / 1024, i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return (v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)) + " " + units[i];
}
function fmtRate(n) {
  const b = fmtBytes(n);
  return b === "—" ? b : b + "/s";
}
function fmtDuration(seconds) {
  const s = Math.max(0, Math.floor(Number(seconds) || 0));
  if (s >= 86400) return `${Math.floor(s / 86400)}天 ${Math.floor((s % 86400) / 3600)}小时`;
  if (s >= 3600) return `${Math.floor(s / 3600)}小时 ${Math.floor((s % 3600) / 60)}分`;
  if (s >= 60) return `${Math.floor(s / 60)}分 ${s % 60}秒`;
  return `${s}秒`;
}
function fmtShortAge(seconds) {
  const s = Math.max(0, Math.floor(Number(seconds) || 0));
  if (s >= 86400) return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`;
  if (s >= 3600) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
  if (s >= 60) return `${Math.floor(s / 60)}m`;
  return `${s}s`;
}
function fmtClock(unix) {
  if (!unix) return "—";
  return new Date(unix * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}
function fmtFileTime(unix) {
  if (!unix) return "";
  const d = new Date(unix * 1000);
  return d.toLocaleDateString([], { month: "2-digit", day: "2-digit" }) + " " +
    d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}
function joinRemotePath(dir, name) {
  if (!dir || dir === "/") return "/" + name;
  return dir.replace(/\/+$/, "") + "/" + name;
}
function agentToken() { return sessionStorage.getItem("pihub-agent-token") || ""; }
function agentAuthHeaders() {
  const t = agentToken();
  return t ? { Authorization: "Bearer " + t } : {};
}

function agentIP(d) { return d.source_ip || d.eth_ip || d.wlan_ip || ""; }

/* ---------- modals ---------- */
function openModal(id) {
  const el = $(id);
  if (el.classList.contains("window-layer")) openFloatingWindow(id);
  else el.classList.remove("hidden");
}
function closeModal(id) {
  const el = $(id);
  if (id === "sshModal") {
    if (sshEditor && sshEditor.saving) { toast("文件正在保存，请稍候", true); return; }
    if (sshEditor && sshEditorHasUnsaved() &&
        !window.confirm("SSH 文件编辑器有未保存的修改，确定关闭窗口？")) return;
  }
  el.classList.add("hidden");
  if (id === "metricsModal") stopMonitoring();
  if (id === "sshModal") {
    $("sshModal").classList.remove("ssh-fullscreen");
    $("sshFullscreenBtn").textContent = "⛶ 全屏";
    sshMaximized = false;
    sshRestoreGeometry = null;
    resetSSHEditor();
  }
  if (el.classList.contains("window-layer")) layoutFloatingWindows();
}
document.querySelectorAll("[data-close]").forEach((b) =>
  b.addEventListener("click", () => closeModal(b.dataset.close)));
document.querySelectorAll(".modal").forEach((m) =>
  m.addEventListener("click", (e) => {
    if (e.target === m && !m.classList.contains("window-layer")) closeModal(m.id);
  }));

function confirmForce(text) {
  return new Promise((resolve) => {
    $("confirmText").textContent = text;
    openModal("confirmModal");
    const yes = $("confirmYesBtn"), no = $("confirmNoBtn");
    const done = (v) => { closeModal("confirmModal"); yes.onclick = no.onclick = null; resolve(v); };
    yes.onclick = () => done(true);
    no.onclick = () => done(false);
  });
}

$("installGuideBtn").addEventListener("click", () => openModal("installModal"));
$("copyInstallBtn").addEventListener("click", () => {
  navigator.clipboard?.writeText($("installCmd").textContent);
  toast("安装命令已复制");
});

/* ---------- status / interfaces / devices ---------- */
async function loadStatus() {
  try {
    state.status = await api("/api/status");
    renderStatus();
  } catch (e) {
    toast("无法连接 Pi-Hub 服务：" + e.message, true);
  }
}

function renderStatus() {
  const st = state.status;
  if (!st) return;
  $("versionLabel").textContent = st.version ? "v" + st.version : "";
  const banner = $("privilegeBanner");
  const warn = st.privilege && st.privilege.warning;
  if (warn) {
    banner.textContent = "⚠️ " + warn;
    banner.classList.remove("hidden");
  } else {
    banner.classList.add("hidden");
  }
  const share = st.share || {};
  const badge = $("shareBadge");
  // Spec badge vocabulary.
  if (share.active) {
    badge.textContent = "共享运行中 · " + (share.gateway || "");
    badge.className = "badge on";
  } else if (share.status === "router_detected") {
    badge.textContent = "检测到路由器已跳过";
    badge.className = "badge warn";
  } else if (warn) {
    badge.textContent = "权限不足";
    badge.className = "badge warn";
  } else if (share.status === "error") {
    badge.textContent = "开启失败";
    badge.className = "badge warn";
  } else {
    badge.textContent = "未连接";
    badge.className = "badge off";
  }
  $("shareMessage").textContent = share.message || "";
  $("disableBtn").disabled = !share.active;
  const modeText = { netnat: "Windows NetNat + 内置 DHCP", ics: "Windows ICS", "nm-shared": "Linux NetworkManager shared" };
  $("shareModeLabel").textContent = "模式：" + (modeText[share.mode] || share.mode || "—") +
    (share.subnet ? " · 网段 " + share.subnet : "");
  if (st.config) {
    $("autoShareChk").checked = !!st.config.auto_share;
    if (st.config.host_key_policy) $("sshPolicy").value = st.config.host_key_policy;
    updatePolicyWarn();
  }
  const savedUser = localStorage.getItem("pihub-ssh-user") ||
    (st.config && st.config.ssh_user) || "";
  if (savedUser && !$("sshUser").value) $("sshUser").value = savedUser;
}

function ifaceLabel(i) {
  const kind = i.kind === "wifi" ? "Wi-Fi" : i.kind === "ethernet" ? "有线" : i.kind;
  const ip = i.ips && i.ips.length ? " · " + i.ips.join(", ") : " · 无 IP";
  return `${i.name}（${kind}${i.is_up ? "" : "，未启用"}${ip}）`;
}

async function loadInterfaces() {
  try {
    const data = await api("/api/interfaces");
    state.interfaces = data.interfaces || [];
    const cfg = (state.status && state.status.config) || {};
    const fill = (sel, role, selected) => {
      const cur = sel.value || selected || "";
      sel.innerHTML = "";
      const sorted = [...state.interfaces].sort((a, b) =>
        (b.suggested_role === role) - (a.suggested_role === role));
      for (const i of sorted) {
        const opt = document.createElement("option");
        opt.value = i.name;
        opt.textContent = ifaceLabel(i);
        sel.appendChild(opt);
      }
      if (cur && sorted.some((i) => i.name === cur)) sel.value = cur;
      else {
        const sug = sorted.find((i) => i.suggested_role === role && i.is_up) ||
                    sorted.find((i) => i.suggested_role === role);
        if (sug) sel.value = sug.name;
      }
    };
    fill($("uplinkSel"), "uplink", cfg.uplink);
    fill($("downlinkSel"), "downlink", cfg.downlink);
    if ($("uplinkSel").value === $("downlinkSel").value && state.interfaces.length > 1) {
      const other = state.interfaces.find((i) => i.name !== $("uplinkSel").value && i.kind === "ethernet");
      if (other) $("downlinkSel").value = other.name;
    }
  } catch (e) {
    toast("读取网卡失败：" + e.message, true);
  }
}

/* Save share-related preferences via the spec endpoint. */
async function saveShareConfig(patch) {
  try {
    const st = await api("/api/share/config", {
      method: "POST",
      body: JSON.stringify({
        uplink: $("uplinkSel").value,
        downlink: $("downlinkSel").value,
        auto_share: $("autoShareChk").checked,
        ...patch,
      }),
    });
    state.status = st;
    renderStatus();
  } catch (e) {
    toast("保存配置失败：" + e.message, true);
  }
}

async function loadDevices() {
  try {
    const data = await api("/api/devices");
    state.devices = data.devices || [];
    renderDevices();
  } catch (e) { /* transient; next poll/WS push retries */ }
}

function renderDevices() {
  const grid = $("devicesGrid");
  $("devicesEmpty").classList.toggle("hidden", state.devices.length > 0);
  $("deviceCount").textContent = state.devices.length ? `（${state.devices.length} 台）` : "";
  const user = $("sshUser").value.trim() || "pi";
  grid.innerHTML = state.devices.map((d) => {
    const sshIP = d.eth_ip || d.wlan_ip || "";
    const m = d.metrics;
    const metricChips = m ? `<div class="device-metrics">
        <span class="metric-chip ${m.cpu_percent >= 90 ? "warn" : ""}">CPU ${fmtPct(m.cpu_percent)}</span>
        <span class="metric-chip ${m.temperature_c >= 80 ? "warn" : ""}">${m.temperature_c == null ? "温度 —" : "温度 " + fmtNum(m.temperature_c, 1) + "°C"}</span>
        <span class="metric-chip ${m.memory_percent >= 90 ? "warn" : ""}">内存 ${fmtPct(m.memory_percent)}</span>
        <span class="metric-chip ${m.disk_percent >= 90 ? "warn" : ""}">根分区 ${fmtPct(m.disk_percent)}</span>
      </div>` : (d.has_agent && d.online ? `<div class="kv small">性能数据等待心跳…</div>` : "");
    return `<article class="device ${d.online ? "" : "offline"}">
      <h3><span class="dot ${d.online ? "online" : ""}"></span>${esc(d.hostname)}
        <span class="badge">${d.online ? "在线" : "离线"}</span>
        <span class="badge">${d.has_agent ? "已装 Agent" : "未装 Agent"}</span></h3>
      ${d.model ? `<div class="kv">型号 <b>${esc(d.model)}</b></div>` : ""}
      <div class="kv">有线 IP <b>${esc(d.eth_ip || "—")}</b>${d.eth_mac ? " · MAC " + esc(d.eth_mac) : ""}</div>
      <div class="kv">无线 IP <b>${esc(d.wlan_ip || "—")}</b> · Wi-Fi <b>${esc(d.wlan_ssid || "未连接")}</b></div>
      <div class="kv">来源 ${esc(d.source)} · SSH ${d.ssh_reachable ? "✅ 可达" : "未探测/不可达"} · 最后心跳 ${fmtSeen(d.last_heartbeat || d.last_seen)}</div>
      ${metricChips}
      ${d.token_required ? `<div class="kv">🔒 Agent 需要 Token</div>` : ""}
      <div class="row wrap">
        <button class="btn small" data-act="metrics" data-id="${esc(d.device_id)}"
          ${d.has_agent ? "" : "disabled title=\"需要 pi-agent\""}>性能监控</button>
        <button class="btn small primary" data-act="wifi" data-id="${esc(d.device_id)}"
          ${d.has_agent ? "" : "disabled title=\"未装 Agent，无法配网；点「安装 Agent」查看方法\""}>配置 Wi-Fi</button>
        <button class="btn small" data-act="ssh" data-id="${esc(d.device_id)}" ${sshIP ? "" : "disabled"}>网页 SSH</button>
        ${sshIP ? `<button class="btn small ghost" data-act="copyssh" data-ip="${esc(sshIP)}">复制 SSH 命令</button>` : ""}
        ${d.has_agent ? "" : `<button class="btn small ghost" data-act="install">安装 Agent</button>`}
      </div>
      ${d.has_agent ? "" : `<div class="kv small">未装 Agent：可 SSH，但 Wi-Fi 配网需要 agent。</div>`}
    </article>`;
  }).join("");
  grid.querySelectorAll("button[data-act]").forEach((b) => {
    b.addEventListener("click", () => {
      const d = state.devices.find((x) => x.device_id === b.dataset.id);
      if (b.dataset.act === "wifi" && d) openWifi(d);
      if (b.dataset.act === "ssh" && d) openSSH(d);
      if (b.dataset.act === "metrics" && d) openMonitoring(d);
      if (b.dataset.act === "install") openModal("installModal");
      if (b.dataset.act === "copyssh") {
        const cmd = `ssh ${user}@${b.dataset.ip}`;
        navigator.clipboard?.writeText(cmd);
        toast("已复制：" + cmd);
      }
    });
  });
}

/* ---------- /ws/events realtime push + polling fallback ---------- */
let eventsRetryMs = 1000;
function connectEvents() {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  const ws = new WebSocket(`${proto}//${location.host}/ws/events`);
  ws.onopen = () => { state.wsConnected = true; eventsRetryMs = 1000; };
  ws.onmessage = (ev) => {
    try {
      const msg = JSON.parse(ev.data);
      if (msg.type === "state") {
        if (msg.status) { state.status = msg.status; renderStatus(); }
        if (Array.isArray(msg.devices)) { state.devices = msg.devices; renderDevices(); }
      }
    } catch (_) { /* ignore malformed push */ }
  };
  ws.onclose = () => {
    state.wsConnected = false;
    setTimeout(connectEvents, eventsRetryMs);
    eventsRetryMs = Math.min(eventsRetryMs * 2, 15000);
  };
  ws.onerror = () => { try { ws.close(); } catch (_) {} };
}

/* ---------- sharing controls ---------- */
async function enableShare(force) {
  const uplink = $("uplinkSel").value;
  const downlink = $("downlinkSel").value;
  if (!downlink) { toast("请先选择下行有线网卡", true); return; }
  if (uplink === downlink) { toast("上行与下行不能是同一块网卡", true); return; }
  const btn = $("enableBtn");
  setBusy(btn, true, "开启中…");
  try {
    await saveShareConfig({});
    const info = await api("/api/share/start", {
      method: "POST",
      body: JSON.stringify({ uplink, downlink, force: !!force }),
    });
    toast(info.message || "共享已开启");
    await loadStatus(); await loadDevices();
  } catch (e) {
    if (e.code === "router_detected" && !force) {
      const yes = await confirmForce(
        e.message + "\n\n强制开启会在该网段再启动一个 DHCP 服务器，可能干扰现有设备上网。仅当你确认网线是直连设备（例如设备本身在发 DHCP）时才继续。");
      if (yes) { setBusy(btn, false); return enableShare(true); }
    } else {
      toast(e.message, true);
    }
    await loadStatus();
  } finally {
    setBusy(btn, false);
  }
}

$("enableBtn").addEventListener("click", () => enableShare(false));
$("disableBtn").addEventListener("click", async () => {
  const btn = $("disableBtn");
  setBusy(btn, true, "关闭中…");
  try {
    await api("/api/share/stop", {
      method: "POST",
      body: JSON.stringify({ downlink: $("downlinkSel").value }),
    });
    toast("共享已关闭");
  } catch (e) { toast(e.message, true); }
  setBusy(btn, false);
  await loadStatus();
});
$("refreshIfaceBtn").addEventListener("click", loadInterfaces);
$("refreshDevicesBtn").addEventListener("click", async () => { await loadStatus(); await loadDevices(); });
$("autoShareChk").addEventListener("change", (e) => {
  saveShareConfig({});
  toast(e.target.checked ? "已开启插线自动共享" : "已关闭插线自动共享");
});
for (const id of ["uplinkSel", "downlinkSel"]) {
  $(id).addEventListener("change", () => saveShareConfig({}));
}

/* ---------- Wi-Fi provisioning ---------- */
function wifiHeaders() {
  const token = $("wifiToken").value;
  if (token) sessionStorage.setItem("pihub-agent-token", token); else sessionStorage.removeItem("pihub-agent-token");
  if ($("metricsToken")) $("metricsToken").value = token;
  return agentAuthHeaders();
}
function wifiURL(device, action) {
  const ip = agentIP(device);
  const port = device.agent_port || 18080;
  return `/api/devices/${encodeURIComponent(ip)}/wifi/${action}?port=${port}`;
}

function openWifi(device) {
  state.wifiDevice = device;
  $("wifiTitle").textContent = "Wi-Fi 配网 · " + device.hostname;
  $("wifiDeviceInfo").textContent =
    `设备 ${agentIP(device)}${device.wlan_ssid ? " · 当前 Wi-Fi：" + device.wlan_ssid : ""}`;
  $("wifiList").innerHTML = "";
  $("wifiSavedList").innerHTML = "";
  $("wifiMsg").textContent = "";
  $("wifiPassword").value = "";
  $("wifiToken").value = sessionStorage.getItem("pihub-agent-token") || "";
  openModal("wifiModal");
  scanWifi();
  loadSavedWifi();
}

async function scanWifi() {
  const d = state.wifiDevice;
  if (!d) return;
  const btn = $("wifiScanBtn");
  setBusy(btn, true, "扫描中…");
  $("wifiScanState").textContent = "正在让设备扫描周边 Wi-Fi…";
  try {
    const data = await api(wifiURL(d, "scan"), { headers: wifiHeaders() });
    const nets = data.networks || [];
    $("wifiScanState").textContent = nets.length ? `发现 ${nets.length} 个网络` : "未发现网络";
    $("wifiList").innerHTML = nets.map((n) => `
      <li data-ssid="${esc(n.ssid)}" class="${n.in_use ? "selected" : ""}">
        <span><b>${esc(n.ssid)}</b> ${n.in_use ? "（当前连接）" : ""}
          <span class="muted small">${esc(n.security || "开放")} · ${n.channel ? "信道 " + n.channel : ""}</span></span>
        <span class="muted">${signalBars(n.signal)} ${n.signal}%</span>
      </li>`).join("");
    $("wifiList").querySelectorAll("li").forEach((li) =>
      li.addEventListener("click", () => {
        $("wifiSsid").value = li.dataset.ssid;
        $("wifiList").querySelectorAll("li").forEach((x) => x.classList.remove("selected"));
        li.classList.add("selected");
        $("wifiPassword").focus();
      }));
  } catch (e) {
    $("wifiScanState").textContent = "";
    toast("扫描失败：" + e.message, true);
  } finally {
    setBusy(btn, false);
  }
}

function signalBars(s) {
  if (s >= 75) return "▂▄▆█";
  if (s >= 50) return "▂▄▆_";
  if (s >= 25) return "▂▄__";
  return "▂___";
}

async function loadSavedWifi() {
  const d = state.wifiDevice;
  if (!d) return;
  try {
    const data = await api(wifiURL(d, "saved"), { headers: wifiHeaders() });
    const saved = data.saved || [];
    const currentSSID = state.wifiDevice?.wlan_ssid || "";
    $("wifiSavedList").innerHTML = saved.length ? saved.map((s) => {
      const current = currentSSID && s.name === currentSSID;
      return `<li>
        <span><b>${esc(s.name)}</b> ${current ? '<span class="badge on">当前</span>' : ""} <span class="muted small">${s.autoconnect ? "自动连接" : ""}</span></span>
        <span class="row" style="margin:0;gap:.3rem">
          <button class="btn small primary" data-saved-act="connect" data-uuid="${esc(s.uuid)}" data-name="${esc(s.name)}">${current ? "重新连接" : "连接"}</button>
          <button class="btn small danger" data-saved-act="delete" data-uuid="${esc(s.uuid)}" data-name="${esc(s.name)}">删除</button>
        </span></li>`;
    }).join("")
      : `<li class="muted">暂无已保存网络</li>`;
    $("wifiSavedList").querySelectorAll("button[data-saved-act]").forEach((b) =>
      b.addEventListener("click", async () => {
        if (b.dataset.savedAct === "connect") { connectSavedWifi(d, b, b.dataset.uuid, b.dataset.name); return; }
        if (!confirm(`删除已保存网络「${b.dataset.name}」？`)) return;
        try {
          const q = new URLSearchParams({ uuid: b.dataset.uuid, name: b.dataset.name });
          await api(`${wifiURL(d, "saved")}&${q}`, { method: "DELETE", headers: wifiHeaders() });
          toast("已删除 " + b.dataset.name);
          loadSavedWifi();
        } catch (e) { toast("删除失败：" + e.message, true); }
      }));
  } catch (e) {
    $("wifiSavedList").innerHTML = `<li class="muted">读取已保存网络失败：${esc(e.message)}</li>`;
  }
}

async function connectSavedWifi(device, btn, uuid, name) {
  if (!device || btn.disabled) return;
  const label = name || "已保存网络";
  const oldText = btn.textContent;
  btn.disabled = true;
  btn.textContent = "连接中…";
  const started = Date.now();
  $("wifiMsg").textContent = `正在激活已保存网络 ${label}…`;
  const timer = setInterval(() => {
    const sec = Math.floor((Date.now() - started) / 1000);
    $("wifiMsg").textContent = `正在激活已保存网络 ${label} 并等待获取无线 IP…（${sec}s）`;
  }, 500);
  try {
    const data = await api(wifiURL(device, "saved/connect"), {
      method: "POST",
      headers: wifiHeaders(),
      body: JSON.stringify({ uuid: uuid || "", name: name || "" }),
    });
    const ssid = data.ssid || label;
    if (state.wifiDevice && (state.wifiDevice === device || state.wifiDevice.device_id === device.device_id)) {
      state.wifiDevice.wlan_ssid = ssid;
      if (data.wlan_ip) state.wifiDevice.wlan_ip = data.wlan_ip;
    }
    $("wifiMsg").textContent = `✅ 已激活已保存网络 ${ssid}${data.wlan_ip ? "，无线 IP：" + data.wlan_ip : ""}`;
    toast(`已连接 ${ssid}${data.wlan_ip ? "（" + data.wlan_ip + "）" : ""}`);
    loadSavedWifi();
    loadDevices();
  } catch (e) {
    $("wifiMsg").textContent = "";
    if (e.status === 404) {
      toast("设备上的 pi-agent 版本较旧，请升级 agent 后再使用已保存网络重连", true);
    } else {
      toast("重连失败：" + e.message, true);
    }
  } finally {
    clearInterval(timer);
    btn.disabled = false;
    btn.textContent = oldText;
  }
}

$("wifiScanBtn").addEventListener("click", scanWifi);
$("wifiConnectBtn").addEventListener("click", async () => {
  const d = state.wifiDevice;
  const ssid = $("wifiSsid").value.trim();
  if (!d || !ssid) { toast("请先选择或输入 SSID", true); return; }
  const btn = $("wifiConnectBtn");
  setBusy(btn, true, "连接中…");
  const started = Date.now();
  const timer = setInterval(() => {
    const sec = Math.floor((Date.now() - started) / 1000);
    $("wifiMsg").textContent = `正在连接 ${ssid} 并等待设备获取无线 IP…（${sec}s）`;
  }, 500);
  try {
    const data = await api(wifiURL(d, "connect"), {
      method: "POST",
      headers: wifiHeaders(),
      body: JSON.stringify({ ssid, password: $("wifiPassword").value }),
    });
    $("wifiPassword").value = "";
    $("wifiMsg").textContent =
      `✅ 已连接 ${data.ssid}，无线 IP：${data.wlan_ip}。此时可拔掉网线，并通过无线 IP ${data.wlan_ip} 连接设备。`;
    toast(`配网成功：${data.ssid}（${data.wlan_ip}）`);
    loadSavedWifi();
    loadDevices();
  } catch (e) {
    $("wifiMsg").textContent = "";
    toast("连接失败：" + e.message, true);
  } finally {
    clearInterval(timer);
    setBusy(btn, false);
  }
});

/* ---------- SSH terminal (multi-session tabs) ---------- */
function updatePolicyWarn() {
  $("sshPolicyWarn").classList.toggle("hidden", $("sshPolicy").value !== "insecure");
}
$("sshPolicy").addEventListener("change", updatePolicyWarn);
$("sshAuthType").addEventListener("change", (e) => {
  const key = e.target.value === "key";
  $("sshPasswordWrap").classList.toggle("hidden", key);
  $("sshKeyWrap").classList.toggle("hidden", !key);
  $("sshPassphraseWrap").classList.toggle("hidden", !key);
});

function openSSH(device) {
  sshForceNew = false;
  $("sshHost").value = device.eth_ip || device.wlan_ip || "";
  $("sshTitle").textContent = "SSH 终端 · " + device.hostname;
  openModal("sshModal");
  const existing = state.sshSessions.find((s) => s.host === $("sshHost").value);
  if (existing) {
    activateSession(existing.id);
    $("sshConnectDetails").open = !existing.ws;
  } else {
    if (sshEditor) {
      if (sshEditor.saving) { toast("文件正在保存，请稍候", true); return; }
      if (sshEditorHasUnsaved() && !window.confirm("切换连接会关闭未保存的文件编辑，确定继续？")) return;
      resetSSHEditor();
    }
    // Start a new target without showing another host's terminal.
    state.activeSessionId = null;
    for (const s of state.sshSessions) s.pane.style.display = "none";
    $("sshHost").value = device.eth_ip || device.wlan_ip || "";
    $("sshUser").value = localStorage.getItem("pihub-ssh-user") ||
      (state.status?.config?.ssh_user) || $("sshUser").value || "pi";
    syncSSHChrome();
    $("sshConnectDetails").open = true;
    renderTabs();
  }
  applySSHLayoutPrefs();
}

function prepareNewSSHTerminal() {
  const cur = activeSSH();
  if (cur) {
    $("sshHost").value = cur.host;
    $("sshPort").value = cur.port;
    $("sshUser").value = cur.user;
  }
  $("sshConnectDetails").open = true;
  $("sshPassword").value = "";
  $("sshPassphrase").value = "";
  sshForceNew = true;
  $("sshHost").focus();
  $("sshHost").select();
  toast("已准备新建终端：输入密码或私钥后点击「连接」，将创建新的终端标签页");
}

function openMetricsForActiveSSH() {
  const s = activeSSH();
  if (!s) { toast("请先连接一个 SSH 终端，再打开性能监控", true); return; }
  const device = state.devices.find((d) =>
    agentIP(d) === s.host || d.eth_ip === s.host || d.wlan_ip === s.host || d.source_ip === s.host);
  if (!device) {
    toast(`设备列表中未找到 ${s.host}；请从设备卡片的「性能监控」打开`, true);
    return;
  }
  openMonitoring(device);
}

async function ensureXterm() {
  if (typeof Terminal !== "undefined") return true;
  // Local vendor files are embedded normally; CDN is only a fallback
  // if web/vendor was stripped from a custom build.
  $("sshStatus").textContent = "本地 xterm.js 未找到，尝试从 CDN 加载…";
  try {
    await loadScript("https://cdn.jsdelivr.net/npm/@xterm/xterm@5.5.0/lib/xterm.js");
    await loadScript("https://cdn.jsdelivr.net/npm/@xterm/addon-fit@0.10.0/lib/addon-fit.js");
    return typeof Terminal !== "undefined";
  } catch (_) {
    $("sshStatus").textContent = "xterm.js 加载失败：请检查 web/vendor 是否完整，或联网后重试。";
    return false;
  }
}

function loadScript(src) {
  return new Promise((resolve, reject) => {
    const s = document.createElement("script");
    s.src = src; s.onload = resolve; s.onerror = reject;
    document.head.appendChild(s);
  });
}

function renderTabs() {
  const bar = $("sshTabs");
  bar.innerHTML = state.sshSessions.map((s) => `
    <button type="button" class="ssh-tab ${s.id === state.activeSessionId ? "active" : ""}" data-id="${s.id}">
      ${esc(s.label)}${s.ws && s.status === "connected" ? "" : "（已断开）"}<span class="close" data-close-id="${s.id}" title="关闭此终端">✕</span>
    </button>`).join("");
  bar.querySelectorAll(".ssh-tab").forEach((tab) => {
    tab.addEventListener("click", (e) => {
      const closeId = e.target.dataset.closeId;
      if (closeId) { closeSession(Number(closeId)); return; }
      activateSession(Number(tab.dataset.id));
    });
  });
}

function activateSession(id) {
  if (sshEditor && sshEditor.sessionId !== id) {
    if (sshEditor.saving) { toast("文件正在保存，请稍候", true); return; }
    if (sshEditorHasUnsaved() && !window.confirm("切换终端会关闭未保存的文件编辑，确定切换？")) return;
    resetSSHEditor();
  }
  state.activeSessionId = id;
  if (!sshEditor) $("sshFilePreview")?.classList.add("hidden");
  for (const s of state.sshSessions) {
    s.pane.style.display = s.id === id ? "block" : "none";
  }
  const active = state.sshSessions.find((s) => s.id === id);
  if (active) {
    if (!active.file) active.file = newSSHFileState();
    $("sshHost").value = active.host;
    $("sshPort").value = active.port;
    $("sshUser").value = active.user;
    syncSSHChrome();
    if (active.ws && active.ws.readyState === WebSocket.OPEN &&
        !active.file.loaded && !active.file.loading && !active.file.error) {
      requestFileList(active, active.file.path || "");
    }
    setTimeout(() => { active.fit?.fit(); active.term.focus(); }, 50);
  } else {
    state.activeSessionId = null;
    syncSSHChrome();
  }
  renderTabs();
}

function closeSession(id) {
  if (sshEditor && sshEditor.sessionId === id) {
    if (sshEditor.saving) { toast("文件正在保存，请稍候", true); return; }
    if (sshEditorHasUnsaved() && !window.confirm("该终端正在编辑的文件有未保存修改，确定关闭终端？")) return;
    resetSSHEditor();
  }
  const idx = state.sshSessions.findIndex((s) => s.id === id);
  if (idx < 0) return;
  const [s] = state.sshSessions.splice(idx, 1);
  try { s.ws?.close(); } catch (_) {}
  s.term.dispose();
  s.pane.remove();
  if (state.activeSessionId === id) {
    const next = state.sshSessions[state.sshSessions.length - 1];
    state.activeSessionId = next ? next.id : null;
    if (next) activateSession(next.id);
    else syncSSHChrome();
  }
  renderTabs();
}

function pinnedFingerprint(host, port) {
  return localStorage.getItem(`pihub-fp-${host}:${port}`) || "";
}

$("sshConnectBtn").addEventListener("click", async () => {
  if (!(await ensureXterm())) return;
  const host = $("sshHost").value.trim();
  const port = parseInt($("sshPort").value, 10) || 22;
  const user = $("sshUser").value.trim();
  if (!host || !user) { toast("请填写主机和用户名", true); return; }
  const policy = $("sshPolicy").value;
  localStorage.setItem("pihub-ssh-user", user); // username only, never the password
  api("/api/config", {
    method: "PUT",
    body: JSON.stringify({ ...(state.status?.config || {}), ssh_user: user, host_key_policy: policy }),
  }).catch(() => {});

  // Reuse a disconnected session pane for the same host (reconnect), unless
  // the user explicitly asked for a new terminal. Always create a fresh tab
  // for a new connection so multiple terminals can stay open together.
  const forceNew = sshForceNew;
  sshForceNew = false;
  let session = forceNew ? null : state.sshSessions.find((s) => s.host === host && s.port === port && !s.ws);
  if (!session) {
    const pane = document.createElement("div");
    pane.className = "term-pane";
    $("terminal").appendChild(pane);
    const term = new Terminal({
      cursorBlink: true, fontSize: parseInt(localStorage.getItem(SSH_FONT_KEY), 10) || 14,
      fontFamily: "ui-monospace, Consolas, 'Courier New', monospace",
      theme: { background: "#000000", foreground: "#e8eef2" },
    });
    const FitCtor = (window.FitAddon && window.FitAddon.FitAddon) || window.FitAddon;
    const fit = FitCtor ? new FitCtor() : null;
    if (fit) term.loadAddon(fit);
    term.open(pane);
    session = {
      id: ++state.sessionSeq, label: `${user}@${host}`, host, port, user,
      term, fit, ws: null, pane, status: "connecting", fingerprint: "", fpNote: "",
      policy, file: newSSHFileState(),
    };
    state.sshSessions.push(session);
    term.onData((data) => {
      if (session.ws && session.ws.readyState === WebSocket.OPEN) {
        session.ws.send(new TextEncoder().encode(data));
      }
    });
    term.onResize(({ cols, rows }) => {
      if (session.ws && session.ws.readyState === WebSocket.OPEN) {
        session.ws.send(JSON.stringify({ type: "resize", cols, rows }));
      }
    });
    new ResizeObserver(() => { if (session.id === state.activeSessionId) fit?.fit(); })
      .observe($("terminal"));
  }
  session.user = user;
  session.label = `${user}@${host}`;
  session.policy = policy;
  session.status = "connecting";
  session.fingerprint = "";
  session.fpNote = "";
  session.file = newSSHFileState(session.file?.path || "");
  activateSession(session.id);
  const term = session.term;
  term.reset();
  term.writeln(`Connecting to ${user}@${host}:${port} …`);
  $("sshFilePreview").classList.add("hidden");

  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  const q = new URLSearchParams({ host, port: String(port), user });
  const ws = new WebSocket(`${proto}//${location.host}/ws/ssh?${q}`);
  ws.binaryType = "arraybuffer";
  session.ws = ws;
  syncSSHChrome();
  renderTabs();

  ws.onopen = () => {
    // First frame: auth JSON only (host/port/user are in the query).
    const req = {
      type: "connect",
      cols: term.cols, rows: term.rows,
      host_key_policy: policy,
      expected_fingerprint: policy === "tofu" ? pinnedFingerprint(host, port) : "",
    };
    if ($("sshAuthType").value === "key") {
      req.private_key = $("sshKey").value;
      req.passphrase = $("sshPassphrase").value;
    } else {
      req.password = $("sshPassword").value;
    }
    ws.send(JSON.stringify(req));
    $("sshPassword").value = "";   // scrub secrets once sent
    $("sshPassphrase").value = "";
    $("sshKey").value = "";
    if (session.id === state.activeSessionId) syncSSHChrome();
  };
  ws.onmessage = (ev) => {
    if (typeof ev.data === "string") {
      let msg;
      try { msg = JSON.parse(ev.data); } catch (_) { term.write(ev.data); return; }
      if (typeof msg.type === "string" && msg.type.startsWith("file.")) {
        handleSSHFileMessage(session, msg);
        return;
      }
      if (msg.type === "connected") {
        session.status = "connected";
        session.fingerprint = msg.fingerprint || "";
        const pinned = pinnedFingerprint(host, port);
        session.fpNote = policy === "tofu" && !pinned ? "首次连接，已固定" : "";
        if (msg.fingerprint) {
          if (policy === "tofu" && !pinned) {
            localStorage.setItem(`pihub-fp-${host}:${port}`, msg.fingerprint);
          }
        }
        if (session.id === state.activeSessionId) {
          $("sshConnectDetails").open = false;
          syncSSHChrome();
          requestFileList(session, session.file.path || "");
        }
        session.fit?.fit();
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
        }
        term.focus();
        renderTabs();
      } else if (msg.type === "error") {
        session.status = "error";
        if (session.id === state.activeSessionId) syncSSHChrome();
        term.writeln("\r\n\x1b[31m" + msg.message + "\x1b[0m");
        if (/fingerprint mismatch/i.test(msg.message)) {
          term.writeln("如确认设备重装过系统，可在浏览器控制台执行 " +
            `localStorage.removeItem('pihub-fp-${host}:${port}') 后重连。`);
        }
        toast(msg.message, true);
      } else if (msg.type === "closed") {
        session.status = "closed";
        if (session.id === state.activeSessionId) syncSSHChrome();
        renderTabs();
      }
    } else {
      term.write(new Uint8Array(ev.data));
    }
  };
  ws.onclose = () => {
    if (session.ws === ws) session.ws = null;
    if (session.status !== "error") session.status = "disconnected";
    session.file.loading = false;
    session.file.pendingListID = null;
    session.file.pendingReadID = null;
    if (session.id === state.activeSessionId) syncSSHChrome();
    renderTabs();
  };
  ws.onerror = () => toast("WebSocket 连接出错", true);
});

$("sshDisconnectBtn").addEventListener("click", () => {
  const s = state.sshSessions.find((x) => x.id === state.activeSessionId);
  if (sshEditor && sshEditor.sessionId === state.activeSessionId && !closeSSHEditor()) return;
  if (s?.ws) {
    const ws = s.ws;
    s.ws = null;
    try { ws.close(); } catch (_) {}
  }
  if (s) s.status = "disconnected";
  syncSSHChrome();
  renderTabs();
});

/* ---------- SSH workbench: files, preview, quick commands ---------- */
const BUILTIN_COMMANDS = [
  { id: "sysinfo", label: "系统信息", cmd: "uname -a; cat /etc/os-release | head -n 6; uptime" },
  { id: "temp", label: "温度", cmd: 'if command -v vcgencmd >/dev/null 2>&1; then vcgencmd measure_temp; else for f in /sys/class/thermal/thermal_zone*/temp; do printf "%s: " "$f"; cat "$f" 2>/dev/null; echo; done; fi' },
  { id: "memory", label: "内存", cmd: "free -h" },
  { id: "disk", label: "磁盘", cmd: "df -hT" },
  { id: "network", label: "网络", cmd: "ip -4 -br addr; echo ---; ip route" },
  { id: "procs", label: "进程 Top", cmd: "ps -eo pid,user,pcpu,pmem,etime,args --sort=-pcpu | head -n 21" },
  { id: "failed", label: "失败服务", cmd: "systemctl --no-pager --failed" },
  { id: "agent", label: "Agent 日志", cmd: "systemctl --no-pager status pi-agent; journalctl --no-pager -u pi-agent -n 50" },
  { id: "cwd", label: "当前目录", cmd: "pwd; ls -lah --color=never" },
];

function activeSSH() {
  return state.sshSessions.find((s) => s.id === state.activeSessionId) || null;
}
function newSSHFileState(path = "") {
  return {
    path, home: "", parent: "/", entries: [], total: 0, truncated: false,
    loaded: false, loading: false, error: "", hidden: false,
    pendingListID: null, pendingReadID: null,
  };
}
function applySSHLayoutPrefs() {
  const width = parseInt(localStorage.getItem(SSH_SIDEBAR_KEY) || "", 10);
  if (width >= 220 && width <= 480) {
    $("sshWorkspace").style.setProperty("--ssh-sidebar-width", width + "px");
  }
}
function fitActiveSSH() {
  setTimeout(() => { activeSSH()?.fit?.fit(); }, 80);
}
function setSSHSide(side) {
  const files = side !== "commands";
  $("sshFilesPane").classList.toggle("hidden", !files);
  $("sshCommandsPane").classList.toggle("hidden", files);
  $("sshTabFiles").classList.toggle("active", files);
  $("sshTabCommands").classList.toggle("active", !files);
}
function loadCustomCommands() {
  try {
    const raw = JSON.parse(localStorage.getItem(SSH_CMDS_KEY) || "[]");
    if (!Array.isArray(raw)) return [];
    return raw.filter((c) => c && typeof c.name === "string" && typeof c.cmd === "string" &&
      c.name.trim() && c.cmd.trim()).slice(0, 30).map((c) => ({
        id: String(c.id || ("c" + Math.random().toString(36).slice(2))),
        name: c.name.trim().slice(0, 40), cmd: c.cmd.trim().slice(0, 500),
        confirm: c.confirm !== false,
      }));
  } catch (_) { return []; }
}
let sshCustomCommands = loadCustomCommands();
function saveCustomCommands() {
  try { localStorage.setItem(SSH_CMDS_KEY, JSON.stringify(sshCustomCommands)); }
  catch (_) { toast("无法保存自定义指令：浏览器本地存储不可用", true); }
}
function sshCanSend() {
  const s = activeSSH();
  return !!(s && s.ws && s.ws.readyState === WebSocket.OPEN && s.status === "connected");
}
function sendSSHCommand(cmd) {
  const s = activeSSH();
  if (!sshCanSend()) { toast("当前没有已连接的 SSH 会话", true); return false; }
  try {
    s.ws.send(new TextEncoder().encode(cmd.replace(/\r?\n/g, "\r") + "\r"));
    s.term.focus();
    return true;
  } catch (e) { toast("命令发送失败：" + e.message, true); return false; }
}
function runBuiltinCommand(id) {
  const c = BUILTIN_COMMANDS.find((x) => x.id === id);
  if (c) sendSSHCommand(c.cmd);
}
function runCustomCommand(id) {
  const c = sshCustomCommands.find((x) => x.id === id);
  if (!c) return;
  if (c.confirm && !window.confirm("执行自定义指令「" + c.name + "」？\n\n" + c.cmd)) return;
  sendSSHCommand(c.cmd);
}
function renderCommandPanels(s) {
  const disabled = s && s.ws && s.ws.readyState === WebSocket.OPEN && s.status === "connected" ? "" : "disabled";
  const builtins = BUILTIN_COMMANDS.map((c) => `
    <div class="cmd-row">
      <div class="cmd-main"><span class="cmd-label">${esc(c.label)}</span><span class="cmd-text" title="${esc(c.cmd)}">${esc(c.cmd)}</span></div>
      <div class="cmd-buttons"><button class="btn tiny primary" type="button" data-builtin="${esc(c.id)}" ${disabled}>执行</button></div>
    </div>`).join("");
  $("sshBuiltinCmds").innerHTML = builtins;
  $("sshQuickBar").innerHTML = BUILTIN_COMMANDS.map((c) =>
    `<button type="button" class="quick-chip" data-quick-id="${esc(c.id)}" title="${esc(c.cmd)}" ${disabled}>${esc(c.label)}</button>`).join("");
  $("sshBuiltinCmds").querySelectorAll("button[data-builtin]").forEach((b) =>
    b.addEventListener("click", () => runBuiltinCommand(b.dataset.builtin)));
  $("sshQuickBar").querySelectorAll("button[data-quick-id]").forEach((b) =>
    b.addEventListener("click", () => runBuiltinCommand(b.dataset.quickId)));
  if (!sshCustomCommands.length) {
    $("sshCustomCmds").innerHTML = '<div class="muted small">暂无自定义指令；在下方添加。</div>';
  } else {
    $("sshCustomCmds").innerHTML = sshCustomCommands.map((c, i) => `
      <div class="cmd-row">
        <div class="cmd-main"><span class="cmd-label">${esc(c.name)}</span><span class="cmd-text" title="${esc(c.cmd)}">${esc(c.cmd)}</span></div>
        <div class="cmd-buttons">
          <button class="btn tiny primary" type="button" data-custom-act="run" data-id="${esc(c.id)}" ${disabled}>执行</button>
          <button class="btn tiny ghost" type="button" data-custom-act="up" data-id="${esc(c.id)}" ${i === 0 ? "disabled" : ""} title="上移">↑</button>
          <button class="btn tiny ghost" type="button" data-custom-act="down" data-id="${esc(c.id)}" ${i === sshCustomCommands.length - 1 ? "disabled" : ""} title="下移">↓</button>
          <button class="btn tiny ghost" type="button" data-custom-act="del" data-id="${esc(c.id)}" title="删除">✕</button>
        </div>
      </div>`).join("");
    $("sshCustomCmds").querySelectorAll("button[data-custom-act]").forEach((b) =>
      b.addEventListener("click", () => {
        const i = sshCustomCommands.findIndex((x) => x.id === b.dataset.id);
        if (i < 0) return;
        const act = b.dataset.customAct;
        if (act === "run") runCustomCommand(b.dataset.id);
        else if (act === "del") { sshCustomCommands.splice(i, 1); saveCustomCommands(); renderCommandPanels(activeSSH()); }
        else if (act === "up" && i > 0) { [sshCustomCommands[i - 1], sshCustomCommands[i]] = [sshCustomCommands[i], sshCustomCommands[i - 1]]; saveCustomCommands(); renderCommandPanels(activeSSH()); }
        else if (act === "down" && i < sshCustomCommands.length - 1) { [sshCustomCommands[i + 1], sshCustomCommands[i]] = [sshCustomCommands[i], sshCustomCommands[i + 1]]; saveCustomCommands(); renderCommandPanels(activeSSH()); }
      }));
  }
}
function syncSSHChrome() {
  const s = activeSSH();
  const pill = $("sshStatus");
  let text = "未连接", cls = "";
  if (s) {
    if (s.status === "connected") { text = "已连接"; cls = "ok"; }
    else if (s.status === "connecting") { text = "连接中…"; cls = "warn"; }
    else if (s.status === "error") { text = "连接失败"; cls = "warn"; }
    else if (s.status === "closed") { text = "会话已结束"; }
    else { text = "已断开"; }
  }
  pill.textContent = text;
  pill.className = "status-pill " + cls;
  $("sshDisconnectBtn").disabled = !(s && s.ws);
  $("sshFingerprint").textContent = s && s.fingerprint
    ? `Host key 指纹${s.fpNote ? "（" + s.fpNote + "）" : ""}：${s.fingerprint}` : "";
  renderSSHFiles(s);
  renderCommandPanels(s);
}
function renderSSHFiles(s) {
  const list = $("sshFileList"), bc = $("sshFileBreadcrumb"), status = $("sshFileStatus");
  $("sshFileUpBtn").disabled = !(s && s.file && s.file.loaded && s.file.path !== "/");
  $("sshFileRefreshBtn").disabled = !(s && s.ws && s.status === "connected");
  $("sshFileNewBtn").disabled = !(s && s.ws && s.status === "connected" && s.file && s.file.loaded);
  if (!s) {
    bc.innerHTML = '<span class="muted small">连接后显示目录</span>';
    list.innerHTML = '<div class="muted small">尚未连接</div>';
    status.textContent = "";
    return;
  }
  const f = s.file || newSSHFileState();
  $("sshFileHidden").checked = !!f.hidden;
  if (!s.ws || s.status !== "connected") {
    bc.innerHTML = '<span class="muted small">连接后显示目录</span>';
    list.innerHTML = '<div class="muted small">会话未连接</div>';
    status.textContent = "";
    return;
  }
  if (f.error) {
    bc.innerHTML = '<span class="muted small">' + esc(f.path || "") + "</span>";
    list.innerHTML = '<div class="muted small">' + esc(f.error) + "</div>";
    status.textContent = "";
    return;
  }
  if (!f.loaded) {
    list.innerHTML = '<div class="muted small">' + (f.loading ? "正在读取目录…" : "等待目录数据…") + "</div>";
    status.textContent = f.loading ? "加载中…" : "";
    return;
  }
  const parts = (f.path || "/").split("/").filter(Boolean);
  let crumbs = `<button type="button" class="crumb" data-crumb-path="/">/</button>`;
  let acc = "";
  for (const p of parts) {
    acc += "/" + p;
    crumbs += `<span class="crumb-sep">›</span><button type="button" class="crumb" data-crumb-path="${esc(acc)}">${esc(p)}</button>`;
  }
  bc.innerHTML = crumbs;
  const entries = f.entries.filter((e) => f.hidden || !e.name.startsWith("."));
  if (!entries.length) {
    list.innerHTML = '<div class="muted small">' + (f.entries.length ? "隐藏文件已隐藏；勾选上方可显示" : "空目录") + "</div>";
  } else {
    list.innerHTML = entries.map((e) => `
      <button type="button" class="file-row ${e.is_dir ? "is-dir" : ""} ${e.is_symlink ? "is-link" : ""}" data-file-name="${esc(e.name)}" title="${esc(e.permissions + (e.target ? " → " + e.target : ""))}">
        <span class="file-icon">${e.is_dir ? "📁" : e.is_symlink ? "🔗" : "📄"}</span>
        <span class="file-name">${esc(e.name)}${e.is_dir ? "/" : ""}${e.is_symlink ? `<span class="file-name-note">→ ${esc(e.target || "?")}</span>` : ""}</span>
        <span class="file-meta">${e.is_dir ? "目录" : esc(fmtBytes(e.size))}<br>${esc(fmtFileTime(e.modified))}</span>
      </button>`).join("");
  }
  let note = "";
  if (f.truncated) note = `仅显示前 ${f.entries.length} 项，共 ${f.total} 项；请用终端或缩小目录筛选。`;
  else if (f.hidden) note = `共 ${f.total} 项`;
  status.textContent = note;
}
function requestFileList(s, path, force = false) {
  if (!s || !s.ws || s.ws.readyState !== WebSocket.OPEN || s.status !== "connected") {
    if (s && s.id === state.activeSessionId) renderSSHFiles(s);
    return;
  }
  if (!s.file) s.file = newSSHFileState();
  if (s.file.loading && !force) return;
  const f = s.file;
  const id = "fl-" + (++sshReqSeq);
  f.pendingListID = id;
  f.loading = true;
  f.error = "";
  try {
    s.ws.send(JSON.stringify({ type: "file.list", id, path: path || "" }));
  } catch (e) {
    f.loading = false; f.pendingListID = null; f.error = "发送目录请求失败：" + e.message;
  }
  if (s.id === state.activeSessionId) renderSSHFiles(s);
}
function requestFilePreview(s, entry) {
  if (!s || !s.ws || s.ws.readyState !== WebSocket.OPEN || s.status !== "connected") {
    toast("当前没有已连接的 SSH 会话", true); return;
  }
  const f = s.file;
  const id = "fr-" + (++sshReqSeq);
  f.pendingReadID = id;
  $("sshPreviewName").textContent = entry.name;
  $("sshPreviewMeta").textContent = joinRemotePath(f.path, entry.name) + " · 正在读取…";
  $("sshPreviewContent").value = "";
  $("sshPreviewContent").disabled = true;
  $("sshEditorNewRow").classList.add("hidden");
  $("sshPreviewSave").disabled = true;
  $("sshPreviewReload").classList.add("hidden");
  $("sshPreviewDirty").textContent = "";
  $("sshPreviewFootMeta").textContent = "";
  $("sshFilePreview").classList.remove("hidden");
  try { s.ws.send(JSON.stringify({ type: "file.read", id, path: joinRemotePath(f.path, entry.name) })); }
  catch (e) {
    f.pendingReadID = null;
    $("sshFilePreview").classList.add("hidden");
    $("sshPreviewContent").disabled = false;
    toast("读取文件失败：" + e.message, true);
  }
}
function remoteDirname(p) {
  const i = (p || "").lastIndexOf("/");
  return i <= 0 ? "/" : p.slice(0, i);
}
function sshEditorHasUnsaved() {
  if (!sshEditor) return false;
  const contentDirty = $("sshPreviewContent").value !== sshEditor.savedValue;
  if (sshEditor.created) return contentDirty || $("sshNewFileName").value.trim() !== sshEditor.initialName;
  return contentDirty;
}
function updateSSHEditorChrome() {
  if (!sshEditor) return;
  const content = $("sshPreviewContent").value;
  const dirty = content !== sshEditor.savedValue;
  const bytes = new TextEncoder().encode(content).length;
  $("sshPreviewMeta").textContent = sshEditor.created
    ? `新建文件 · 将保存到 ${activeSSH()?.file?.path || "/"}`
    : `${sshEditor.path} · ${fmtBytes(bytes)} · 文本编辑`;
  $("sshPreviewSave").disabled = !!sshEditor.saving;
  $("sshPreviewSave").textContent = sshEditor.saving ? "保存中…" : "保存";
  $("sshPreviewReload").classList.toggle("hidden", sshEditor.created);
  const dirtyEl = $("sshPreviewDirty");
  if (sshEditor.saving) {
    dirtyEl.textContent = "正在保存…";
    dirtyEl.className = "";
  } else if (sshEditor.conflict) {
    dirtyEl.textContent = "保存冲突：文件已被修改，请重新载入";
    dirtyEl.className = "dirty";
  } else {
    dirtyEl.textContent = dirty ? "● 有未保存修改" : "已保存";
    dirtyEl.className = dirty ? "dirty" : "";
  }
  $("sshPreviewFootMeta").textContent = "UTF-8 文本上限 256 KiB · Ctrl+S 保存";
}
function openSSHEditorFromRead(session, msg) {
  sshEditor = {
    sessionId: session.id, path: msg.path, name: (msg.path || "").split("/").pop() || msg.path,
    created: false, initialName: "", baseHash: msg.sha256 || "", modified: msg.modified || 0,
    savedValue: msg.content || "", saving: false, pendingSaveID: null, pendingContent: null, conflict: false,
  };
  $("sshEditorNewRow").classList.add("hidden");
  $("sshPreviewName").textContent = sshEditor.name;
  $("sshPreviewContent").disabled = false;
  $("sshPreviewContent").value = sshEditor.savedValue;
  $("sshPreviewContent").scrollTop = 0;
  $("sshFilePreview").classList.remove("hidden");
  updateSSHEditorChrome();
}
function startNewSSHFile() {
  const s = activeSSH();
  if (!s || !s.ws || s.ws.readyState !== WebSocket.OPEN || s.status !== "connected" || !s.file?.loaded) {
    toast("请先连接 SSH 并打开一个目录，再新建文件", true); return;
  }
  if (sshEditor && sshEditor.saving) { toast("文件正在保存，请稍候", true); return; }
  if (sshEditorHasUnsaved() && !window.confirm("当前文件有未保存修改，放弃并新建文件？")) return;
  sshEditor = {
    sessionId: s.id, path: "", name: "", created: true, initialName: "untitled.txt",
    baseHash: "", modified: 0, savedValue: "", saving: false, pendingSaveID: null,
    pendingContent: null, conflict: false,
  };
  $("sshNewFileName").value = sshEditor.initialName;
  $("sshPreviewContent").value = "";
  $("sshPreviewContent").disabled = false;
  $("sshEditorNewRow").classList.remove("hidden");
  $("sshPreviewName").textContent = "新建文件";
  $("sshPreviewReload").classList.add("hidden");
  $("sshFilePreview").classList.remove("hidden");
  updateSSHEditorChrome();
  setTimeout(() => { const el = $("sshNewFileName"); el.focus(); el.select(); }, 0);
}
function saveSSHEditor() {
  if (!sshEditor || sshEditor.saving) return;
  const ed = sshEditor;
  const s = state.sshSessions.find((x) => x.id === ed.sessionId);
  if (!s || !s.ws || s.ws.readyState !== WebSocket.OPEN || s.status !== "connected") {
    toast("保存失败：该 SSH 会话已断开", true); return;
  }
  const content = $("sshPreviewContent").value;
  const bytes = new TextEncoder().encode(content).length;
  if (bytes > 256 * 1024) { toast(`内容 ${fmtBytes(bytes)}，超过 256 KiB 编辑上限`, true); return; }
  let req;
  if (ed.created) {
    const name = $("sshNewFileName").value.trim();
    if (!name) { toast("请填写新文件名", true); $("sshNewFileName").focus(); return; }
    if (name === "." || name === ".." || name.includes("/") || name.includes("\\") || name.includes("\x00")) {
      toast("文件名不能是 . 或 ..，也不能包含 / 或反斜杠", true); return;
    }
    req = { type: "file.create", path: joinRemotePath(s.file.path, name), content };
  } else {
    req = { type: "file.write", path: ed.path, content, base_hash: ed.baseHash };
  }
  const id = "fs-" + (++sshReqSeq);
  req.id = id;
  ed.saving = true; ed.pendingSaveID = id; ed.pendingContent = content; ed.conflict = false;
  try {
    s.ws.send(JSON.stringify(req));
  } catch (e) {
    ed.saving = false; ed.pendingSaveID = null; ed.pendingContent = null;
    toast("保存请求发送失败：" + e.message, true);
  }
  updateSSHEditorChrome();
}
function reloadSSHEditor() {
  if (!sshEditor || sshEditor.created) return;
  if (sshEditor.saving) { toast("文件正在保存，请稍候", true); return; }
  if (sshEditorHasUnsaved() && !window.confirm("放弃未保存的修改并重新载入？")) return;
  const s = state.sshSessions.find((x) => x.id === sshEditor.sessionId);
  if (!s || !s.ws || s.ws.readyState !== WebSocket.OPEN || s.status !== "connected") {
    toast("重新载入失败：该 SSH 会话已断开", true); return;
  }
  const id = "fr-" + (++sshReqSeq);
  s.file.pendingReadID = id;
  $("sshPreviewMeta").textContent = `${sshEditor.path} · 正在重新载入…`;
  $("sshPreviewSave").disabled = true;
  try {
    s.ws.send(JSON.stringify({ type: "file.read", id, path: sshEditor.path }));
  } catch (e) {
    s.file.pendingReadID = null;
    toast("重新载入请求发送失败：" + e.message, true);
    updateSSHEditorChrome();
  }
}
function resetSSHEditor() {
  sshEditor = null;
  $("sshFilePreview").classList.add("hidden");
  $("sshPreviewContent").value = "";
  $("sshPreviewContent").disabled = false;
  $("sshEditorNewRow").classList.add("hidden");
  $("sshPreviewDirty").textContent = "";
  $("sshPreviewFootMeta").textContent = "";
  $("sshNewFileName").value = "";
  $("sshPreviewSave").disabled = false;
  $("sshPreviewSave").textContent = "保存";
}
function closeSSHEditor(force = false) {
  if (!sshEditor) { $("sshFilePreview").classList.add("hidden"); return true; }
  if (!force) {
    if (sshEditor.saving) { toast("文件正在保存，请稍候", true); return false; }
    if (sshEditorHasUnsaved() && !window.confirm("文件有未保存的修改，确定关闭编辑器？")) return false;
  }
  resetSSHEditor();
  return true;
}
function handleSSHFileMessage(session, msg) {
  const f = session.file || newSSHFileState();
  if (msg.type === "file.list.result") {
    if (msg.id !== f.pendingListID) return;
    f.pendingListID = null; f.loading = false;
    f.path = msg.path; f.parent = msg.parent; f.home = msg.home;
    f.entries = msg.entries || []; f.total = msg.total || 0; f.truncated = !!msg.truncated;
    f.loaded = true; f.error = "";
    if (session.id === state.activeSessionId) renderSSHFiles(session);
  } else if (msg.type === "file.read.result") {
    if (msg.id !== f.pendingReadID) return;
    f.pendingReadID = null;
    if (session.id === state.activeSessionId) openSSHEditorFromRead(session, msg);
  } else if (msg.type === "file.save.result") {
    if (!sshEditor || msg.id !== sshEditor.pendingSaveID) return;
    const ed = sshEditor;
    const content = ed.pendingContent ?? $("sshPreviewContent").value;
    ed.pendingSaveID = null; ed.pendingContent = null; ed.saving = false; ed.conflict = false;
    ed.path = msg.path; ed.name = (msg.path || "").split("/").pop() || msg.path;
    ed.created = false; ed.initialName = ""; ed.baseHash = msg.sha256 || ""; ed.modified = msg.modified || 0;
    ed.savedValue = content;
    $("sshEditorNewRow").classList.add("hidden");
    $("sshPreviewName").textContent = ed.name;
    updateSSHEditorChrome();
    toast((msg.created ? "已新建 " : "已保存 ") + ed.name);
    if (session.file && msg.path && remoteDirname(msg.path) === (session.file.path || "")) {
      requestFileList(session, session.file.path, true);
    }
  } else if (msg.type === "file.error") {
    if (sshEditor && msg.id === sshEditor.pendingSaveID) {
      const ed = sshEditor;
      ed.pendingSaveID = null; ed.pendingContent = null; ed.saving = false;
      if (msg.code === "conflict") {
        ed.conflict = true;
        updateSSHEditorChrome();
        toast("保存冲突：" + msg.message, true);
      } else {
        updateSSHEditorChrome();
        toast("保存失败：" + msg.message, true);
      }
    } else if (msg.id === f.pendingReadID) {
      f.pendingReadID = null;
      if (sshEditor && sshEditor.sessionId === session.id) {
        toast("重新载入失败：" + msg.message, true);
        updateSSHEditorChrome();
      } else {
        $("sshFilePreview").classList.add("hidden");
        $("sshPreviewContent").disabled = false;
        toast("文件打开失败：" + msg.message, true);
      }
    } else if (msg.id === f.pendingListID) {
      f.pendingListID = null; f.loading = false; f.loaded = false; f.error = msg.message || "读取目录失败";
      if (session.id === state.activeSessionId) renderSSHFiles(session);
    }
  }
}

function initSSHWorkbench() {
  applySSHLayoutPrefs();
  if (window.innerWidth <= 760) $("sshWorkspace").classList.add("sidebar-collapsed");
  $("sshNewTerminalBtn").addEventListener("click", prepareNewSSHTerminal);
  $("sshOpenMetricsBtn").addEventListener("click", openMetricsForActiveSSH);
  $("sshTabFiles").addEventListener("click", () => setSSHSide("files"));
  $("sshTabCommands").addEventListener("click", () => setSSHSide("commands"));
  $("sshSidebarToggleBtn").addEventListener("click", () => {
    $("sshWorkspace").classList.toggle("sidebar-collapsed");
    fitActiveSSH();
  });
  $("sshFileQuick").addEventListener("click", (e) => {
    const b = e.target.closest("button[data-file-path]");
    const s = activeSSH();
    if (!b || !s) return;
    requestFileList(s, b.dataset.filePath || "", true);
  });
  $("sshFileUpBtn").addEventListener("click", () => {
    const s = activeSSH();
    if (s?.file?.loaded) requestFileList(s, s.file.parent || "/", true);
  });
  $("sshFileRefreshBtn").addEventListener("click", () => {
    const s = activeSSH();
    if (s) requestFileList(s, s.file?.path || "", true);
  });
  $("sshFileNewBtn").addEventListener("click", startNewSSHFile);
  $("sshFileHidden").addEventListener("change", (e) => {
    const s = activeSSH();
    if (s) { s.file.hidden = e.target.checked; renderSSHFiles(s); }
  });
  $("sshFileBreadcrumb").addEventListener("click", (e) => {
    const b = e.target.closest("button[data-crumb-path]");
    const s = activeSSH();
    if (b && s) requestFileList(s, b.dataset.crumbPath, true);
  });
  $("sshFileList").addEventListener("click", (e) => {
    const b = e.target.closest("button[data-file-name]");
    const s = activeSSH();
    if (!b || !s) return;
    const entry = s.file.entries.find((x) => x.name === b.dataset.fileName);
    if (!entry) return;
    if (entry.is_dir) requestFileList(s, joinRemotePath(s.file.path, entry.name), true);
    else requestFilePreview(s, entry);
  });
  $("sshPreviewClose").addEventListener("click", () => closeSSHEditor());
  $("sshPreviewSave").addEventListener("click", saveSSHEditor);
  $("sshPreviewReload").addEventListener("click", reloadSSHEditor);
  $("sshPreviewContent").addEventListener("input", updateSSHEditorChrome);
  $("sshNewFileName").addEventListener("input", updateSSHEditorChrome);
  for (const editorId of ["sshPreviewContent", "sshNewFileName"]) {
    $(editorId).addEventListener("keydown", (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") {
        e.preventDefault();
        saveSSHEditor();
      }
      if (editorId === "sshPreviewContent" && e.key === "Tab" && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault();
        const el = e.currentTarget;
        el.setRangeText("  ", el.selectionStart, el.selectionEnd, "end");
        el.dispatchEvent(new Event("input", { bubbles: true }));
      }
    });
  }
  $("sshCmdForm").addEventListener("submit", (e) => {
    e.preventDefault();
    const name = $("sshCmdName").value.trim();
    const cmd = $("sshCmdText").value.trim();
    if (!name || !cmd) { toast("请填写指令名称和命令", true); return; }
    sshCustomCommands.push({
      id: "c" + Date.now().toString(36) + Math.random().toString(36).slice(2, 6),
      name: name.slice(0, 40), cmd: cmd.slice(0, 500), confirm: $("sshCmdConfirm").checked,
    });
    saveCustomCommands();
    $("sshCmdName").value = ""; $("sshCmdText").value = ""; $("sshCmdConfirm").checked = true;
    renderCommandPanels(activeSSH());
    toast("已添加自定义指令：" + name);
  });
  $("sshFullscreenBtn").addEventListener("click", toggleSSHMaximizeWindow);
  $("sshCopyBtn").addEventListener("click", async () => {
    const s = activeSSH();
    const text = s?.term?.getSelection?.() || "";
    if (!text) { toast("请先在终端中选中要复制的文本"); return; }
    try { await navigator.clipboard.writeText(text); toast("已复制终端选中文本"); }
    catch (_) { toast("复制失败：浏览器未授予剪贴板权限", true); }
  });
  $("sshPasteBtn").addEventListener("click", async () => {
    const s = activeSSH();
    if (!sshCanSend()) { toast("当前没有已连接的 SSH 会话", true); return; }
    try {
      const text = await navigator.clipboard.readText();
      if (text) { s.ws.send(new TextEncoder().encode(text)); s.term.focus(); }
    } catch (_) { toast("浏览器拒绝读取剪贴板，请在终端中按 Ctrl+Shift+V 粘贴", true); }
  });
  $("sshClearBtn").addEventListener("click", () => {
    const s = activeSSH();
    if (s) { s.term.clear(); s.term.focus(); }
  });
  const changeFont = (delta) => {
    const s = activeSSH(); if (!s) return;
    const cur = Number(s.term.options.fontSize) || 14;
    const next = Math.max(10, Math.min(24, cur + delta));
    s.term.options.fontSize = next;
    localStorage.setItem(SSH_FONT_KEY, String(next));
    s.fit?.fit();
    setTimeout(() => s.fit?.fit(), 80);
  };
  $("sshFontDownBtn").addEventListener("click", () => changeFont(-1));
  $("sshFontUpBtn").addEventListener("click", () => changeFont(1));

  let resizing = false, resizeX = 0, resizeW = 0;
  $("sshResizer").addEventListener("pointerdown", (e) => {
    if (window.innerWidth <= 760 || $("sshWorkspace").classList.contains("sidebar-collapsed")) return;
    resizing = true; resizeX = e.clientX; resizeW = $("sshSidebar").getBoundingClientRect().width;
    e.preventDefault();
    try { $("sshResizer").setPointerCapture(e.pointerId); } catch (_) {}
  });
  $("sshResizer").addEventListener("pointermove", (e) => {
    if (!resizing) return;
    const w = Math.max(220, Math.min(480, Math.round(resizeW + e.clientX - resizeX)));
    $("sshWorkspace").style.setProperty("--ssh-sidebar-width", w + "px");
    localStorage.setItem(SSH_SIDEBAR_KEY, String(w));
  });
  const stopResize = () => { if (resizing) { resizing = false; fitActiveSSH(); } };
  $("sshResizer").addEventListener("pointerup", stopResize);
  $("sshResizer").addEventListener("pointercancel", stopResize);
  syncSSHChrome();
}

/* ---------- performance monitoring ---------- */
function metricsURL(device, endpoint, params = {}) {
  const q = new URLSearchParams(params);
  q.set("port", String(device.agent_port || 18080));
  return `/api/devices/${encodeURIComponent(agentIP(device))}/${endpoint}?${q.toString()}`;
}
function clearMonitoringTimers() {
  if (monitor.timer) clearInterval(monitor.timer);
  if (monitor.historyTimer) clearInterval(monitor.historyTimer);
  monitor.timer = null; monitor.historyTimer = null;
}
function stopMonitoring() {
  clearMonitoringTimers();
  monitor.device = null;
  monitor.busy = false; monitor.procBusy = false; monitor.historyBusy = false;
}
function monitorNotice(text) {
  const el = $("metricsNotice");
  if (!text) { el.classList.add("hidden"); el.textContent = ""; return; }
  el.textContent = text; el.classList.remove("hidden");
}
function handleMonitorError(e) {
  if (e.status === 401) {
    monitor.authBlocked = true;
    monitorNotice("🔒 该 agent 启用了 Token。请在上方填写 Agent Token（只保存在当前标签页的 sessionStorage）。填写后会自动重试。");
    $("metricsLoading").classList.add("hidden");
  } else if (e.status === 404) {
    monitor.unavailable = true;
    monitorNotice("⚠️ 设备上的 pi-agent 版本较旧，不支持性能监控。升级 agent 并重启服务后重新打开此面板。");
    $("metricsLoading").textContent = "当前 agent 不支持性能监控";
    $("metricsLoading").classList.remove("hidden");
    $("metricsBody").classList.add("hidden");
  } else {
    monitorNotice("⚠️ " + (e.message || "读取监控失败") + "（将自动重试）");
  }
}
function openMonitoring(device) {
  if (!device || !device.has_agent) {
    toast("该设备未运行 pi-agent，无法读取性能监控", true);
    return;
  }
  stopMonitoring();
  monitor.device = device;
  monitor.latest = null; monitor.history = []; monitor.total = 0;
  monitor.sort = "cpu"; monitor.offset = 0; monitor.query = "";
  monitor.authBlocked = false; monitor.unavailable = false;
  $("metricsTitle").textContent = "性能监控 · " + (device.hostname || agentIP(device));
  $("metricsSubtitle").textContent = `${agentIP(device)}:${device.agent_port || 18080} · 2 秒采样 · 只读监控`;
  $("metricsUpdated").textContent = "";
  $("metricsToken").value = agentToken();
  $("metricProcSearch").value = "";
  $("metricProcSort").value = "cpu";
  $("metricsNotice").classList.add("hidden");
  $("metricsLoading").textContent = "正在读取设备监控…";
  $("metricsLoading").classList.remove("hidden");
  $("metricsBody").classList.add("hidden");
  $("metricProcBody").innerHTML = '<tr><td colspan="7" class="muted">加载中…</td></tr>';
  openModal("metricsModal");
  clearMonitoringTimers();
  pollMetrics();
  pollHistory();
  pollProcesses();
  monitor.timer = setInterval(() => {
    if (document.hidden) return;
    pollMetrics();
    pollProcesses();
  }, 2000);
  monitor.historyTimer = setInterval(() => { if (!document.hidden) pollHistory(); }, 30000);
}
async function pollMetrics() {
  if (!monitor.device || monitor.busy || monitor.authBlocked || monitor.unavailable) return;
  const device = monitor.device;
  monitor.busy = true;
  try {
    const snap = await api(metricsURL(device, "metrics"), { headers: agentAuthHeaders() });
    if (monitor.device !== device) return;
    monitor.latest = snap;
    monitorNotice("");
    $("metricsLoading").classList.add("hidden");
    $("metricsBody").classList.remove("hidden");
    mergeHistoryPoint(snap);
    renderMetrics();
  } catch (e) {
    if (monitor.device === device) handleMonitorError(e);
  } finally { monitor.busy = false; }
}
async function pollHistory() {
  if (!monitor.device || monitor.historyBusy || monitor.authBlocked || monitor.unavailable) return;
  const device = monitor.device;
  monitor.historyBusy = true;
  try {
    const data = await api(metricsURL(device, "metrics/history", { minutes: "10" }), { headers: agentAuthHeaders() });
    if (monitor.device !== device) return;
    monitor.history = Array.isArray(data.points) ? data.points : [];
    drawMetricCharts();
  } catch (e) {
    if (monitor.device === device && (e.status === 401 || e.status === 404)) handleMonitorError(e);
  } finally { monitor.historyBusy = false; }
}
async function pollProcesses() {
  if (!monitor.device || monitor.procBusy || monitor.authBlocked || monitor.unavailable) return;
  const device = monitor.device;
  const params = { sort: monitor.sort, limit: String(monitor.limit), offset: String(monitor.offset) };
  if (monitor.query) params.q = monitor.query;
  monitor.procBusy = true;
  try {
    const data = await api(metricsURL(device, "processes", params), { headers: agentAuthHeaders() });
    if (monitor.device !== device) return;
    monitor.total = data.total || 0;
    renderProcesses(data);
  } catch (e) {
    if (monitor.device === device) {
      if (e.status === 401 || e.status === 404) handleMonitorError(e);
      else if (!monitor.total) $("metricProcBody").innerHTML = '<tr><td colspan="7" class="muted">' + esc(e.message || "读取进程失败") + "</td></tr>";
    }
  } finally { monitor.procBusy = false; }
}
function snapshotToPoint(snap) {
  let rx = 0, tx = 0;
  for (const n of (snap.network || [])) { rx += n.rx_bytes_per_sec || 0; tx += n.tx_bytes_per_sec || 0; }
  return {
    timestamp: snap.timestamp, cpu_percent: snap.cpu?.percent || 0,
    temperature_c: snap.cpu?.temperature_c ?? null,
    memory_percent: snap.memory?.percent || 0,
    disk_read_bytes_per_sec: snap.disk?.read_bytes_per_sec || 0,
    disk_write_bytes_per_sec: snap.disk?.write_bytes_per_sec || 0,
    network_rx_bytes_per_sec: rx, network_tx_bytes_per_sec: tx,
  };
}
function mergeHistoryPoint(snap) {
  const p = snapshotToPoint(snap);
  const cutoff = Math.floor(Date.now() / 1000) - 10 * 60;
  monitor.history = monitor.history.filter((x) => x.timestamp >= cutoff && x.timestamp !== p.timestamp);
  monitor.history.push(p);
  monitor.history.sort((a, b) => a.timestamp - b.timestamp);
}
function renderMetrics() {
  const s = monitor.latest;
  if (!s) return;
  const cpu = s.cpu || {}, mem = s.memory || {}, disk = s.disk || {};
  $("metricCpu").textContent = fmtPct(cpu.percent);
  $("metricCpuSub").textContent = `${fmtNum(cpu.frequency_mhz, 0)} MHz · 负载 ${fmtNum(cpu.load1, 2)} / ${fmtNum(cpu.load5, 2)} / ${fmtNum(cpu.load15, 2)}`;
  $("metricTemp").textContent = cpu.temperature_c == null ? "—" : fmtNum(cpu.temperature_c, 1) + "°C";
  $("metricTempSub").textContent = cpu.temperature_c == null ? "未发现温度传感器" : "SoC / CPU 温度";
  $("metricMem").textContent = fmtPct(mem.percent);
  $("metricMemSub").textContent = `${fmtBytes(mem.used_bytes)} / ${fmtBytes(mem.total_bytes)} · Swap ${fmtPct(mem.swap_percent)}`;
  $("metricDisk").textContent = fmtPct(disk.percent);
  $("metricDiskSub").textContent = `${fmtBytes(disk.used_bytes)} / ${fmtBytes(disk.total_bytes)} · 读 ${fmtRate(disk.read_bytes_per_sec)} · 写 ${fmtRate(disk.write_bytes_per_sec)}`;
  $("metricUptime").textContent = fmtDuration(s.uptime_seconds);
  $("metricUptimeSub").textContent = `${s.process_count || 0} 个进程`;
  $("metricsUpdated").textContent = "更新于 " + fmtClock(s.timestamp);
  const cores = cpu.per_core || [];
  if (!cores.length) {
    $("metricCores").innerHTML = '<div class="muted small">暂无核心数据</div>';
  } else {
    $("metricCores").innerHTML = cores.map((v, i) => {
      const pct = Math.max(0, Math.min(100, Number(v) || 0));
      return `<div class="core-row"><span>Core ${i}</span><span class="bar-track"><span class="bar-fill" style="width:${pct}%"></span></span><span class="core-pct">${fmtPct(pct)}</span></div>`;
    }).join("");
  }
  const nets = s.network || [];
  $("metricNetRows").innerHTML = nets.length ? nets.map((n) => `
    <tr><td class="mono">${esc(n.name)}</td><td>${n.up ? "在线" : "离线"}</td><td class="mono">${esc((n.ipv4 || []).join(", ") || "—")}</td><td class="num">${esc(fmtRate(n.rx_bytes_per_sec))}</td><td class="num">${esc(fmtRate(n.tx_bytes_per_sec))}</td></tr>`).join("")
    : '<tr><td colspan="5" class="muted">无网络接口数据</td></tr>';
  drawMetricCharts();
}
function renderProcesses(data) {
  const list = data.processes || [];
  const states = { R: "运行", S: "睡眠", D: "磁盘等待", Z: "僵尸", T: "暂停", I: "空闲", t: "跟踪停止" };
  if (!list.length) {
    $("metricProcBody").innerHTML = `<tr><td colspan="7" class="muted">${monitor.query ? "没有匹配的运行程序" : "当前没有可显示的进程"}</td></tr>`;
  } else {
    $("metricProcBody").innerHTML = list.map((p) => `
      <tr>
        <td class="num">${p.pid}</td>
        <td><div class="proc-name"><strong>${esc(p.name)}</strong>${p.exe ? `<span class="proc-exe" title="${esc(p.exe)}">${esc(p.exe)}</span>` : ""}</div></td>
        <td class="mono">${esc(p.service || "—")}</td>
        <td class="num">${fmtNum(p.cpu_percent, 1)}%</td>
        <td class="num" title="${esc(fmtBytes(p.memory_bytes))}">${fmtBytes(p.memory_bytes)}<br><span class="muted tiny">${fmtNum(p.memory_percent, 1)}%</span></td>
        <td>${esc(states[p.state] || p.state || "—")}</td>
        <td class="num">${esc(fmtShortAge(p.uptime_seconds))}</td>
      </tr>`).join("");
  }
  const total = data.total || 0;
  $("metricProcCount").textContent = `（${total} 个${monitor.query ? "匹配" : ""}进程）`;
  const pages = Math.max(1, Math.ceil(total / monitor.limit));
  const page = Math.floor(monitor.offset / monitor.limit) + 1;
  $("metricProcPage").textContent = total ? `第 ${page} / ${pages} 页` : "0 项";
  $("metricProcPrevBtn").disabled = monitor.offset <= 0;
  $("metricProcNextBtn").disabled = monitor.offset + monitor.limit >= total;
}
function chartColor(name, fallback) {
  const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return v || fallback;
}
function drawLineChart(canvas, data, series, opts = {}) {
  if (!canvas) return;
  const w = canvas.clientWidth, h = canvas.clientHeight;
  if (w <= 0 || h <= 0) return;
  const dpr = window.devicePixelRatio || 1;
  if (canvas.width !== Math.round(w * dpr) || canvas.height !== Math.round(h * dpr)) {
    canvas.width = Math.round(w * dpr); canvas.height = Math.round(h * dpr);
  }
  const ctx = canvas.getContext("2d");
  if (!ctx) return;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, w, h);
  const muted = chartColor("--muted", "#708090");
  const accent = chartColor("--accent", "#1a7f64");
  ctx.font = "10px system-ui, sans-serif";
  ctx.fillStyle = muted;
  const present = data.filter((p) => series.some((s) => p[s.key] != null && Number.isFinite(Number(p[s.key]))));
  if (!present.length) {
    ctx.textAlign = "center"; ctx.textBaseline = "middle";
    ctx.fillText(opts.empty || "暂无历史数据", w / 2, h / 2);
    return;
  }
  let min = opts.min, max = opts.max;
  if (min == null || max == null) {
    let lo = Infinity, hi = -Infinity;
    for (const p of present) for (const s of series) {
      const v = Number(p[s.key]); if (Number.isFinite(v)) { lo = Math.min(lo, v); hi = Math.max(hi, v); }
    }
    if (!Number.isFinite(lo)) { lo = 0; hi = 1; }
    if (min == null) min = lo === hi ? lo - 1 : lo - (hi - lo) * 0.12;
    if (max == null) max = lo === hi ? hi + 1 : hi + (hi - lo) * 0.12;
    if (opts.zeroFloor) min = Math.max(0, min);
    if (opts.autoMax && max <= min) max = min + 1;
  }
  if (max <= min) max = min + 1;
  const left = 42, right = 8, top = 8, bottom = 20;
  const plotW = Math.max(1, w - left - right), plotH = Math.max(1, h - top - bottom);
  ctx.lineWidth = 1;
  ctx.strokeStyle = "rgba(128,128,128,.22)";
  ctx.textAlign = "right"; ctx.textBaseline = "middle";
  for (let i = 0; i <= 3; i++) {
    const y = top + plotH * i / 3;
    ctx.beginPath(); ctx.moveTo(left, y); ctx.lineTo(w - right, y); ctx.stroke();
    const val = max - (max - min) * i / 3;
    ctx.fillStyle = muted;
    ctx.fillText(opts.yFormat ? opts.yFormat(val) : fmtNum(val, 0), left - 5, y);
  }
  const t0 = present[0].timestamp, t1 = present[present.length - 1].timestamp;
  const xOf = (t) => left + ((t - t0) / Math.max(1, t1 - t0)) * plotW;
  const yOf = (v) => top + (1 - (v - min) / (max - min)) * plotH;
  ctx.textBaseline = "top";
  ctx.textAlign = "left"; ctx.fillStyle = muted;
  ctx.fillText(fmtClock(t0), left, h - bottom + 5);
  ctx.textAlign = "right";
  ctx.fillText(fmtClock(t1), w - right, h - bottom + 5);
  series.forEach((s, si) => {
    ctx.strokeStyle = s.color || [accent, "#e67e22", "#4a90e2"][si % 3];
    ctx.lineWidth = 1.8; ctx.lineJoin = "round"; ctx.lineCap = "round";
    ctx.beginPath();
    let started = false;
    for (const p of present) {
      const raw = p[s.key];
      if (raw == null || !Number.isFinite(Number(raw))) { started = false; continue; }
      const x = xOf(p.timestamp), y = yOf(Number(raw));
      if (!started) { ctx.moveTo(x, y); started = true; } else ctx.lineTo(x, y);
    }
    ctx.stroke();
  });
  if (series.length > 1) {
    let lx = w - right;
    ctx.textAlign = "right"; ctx.textBaseline = "top";
    for (let i = series.length - 1; i >= 0; i--) {
      const s = series[i];
      ctx.fillStyle = s.color || [accent, "#e67e22", "#4a90e2"][i % 3];
      ctx.fillText(s.label || "", lx, top);
      lx -= 48;
    }
  }
}
function drawMetricCharts() {
  const hist = monitor.history || [];
  const temp = hist.map((p) => p.temperature_c).filter((v) => v != null && Number.isFinite(Number(v)));
  let tMin = 0, tMax = 100;
  if (temp.length) { tMin = Math.floor(Math.min(...temp) - 3); tMax = Math.ceil(Math.max(...temp) + 3); }
  drawLineChart($("metricChartCpu"), hist, [{ key: "cpu_percent", color: "#1a9c7a" }], { min: 0, max: 100, yFormat: (v) => fmtNum(v, 0) + "%", empty: "等待 CPU 采样…" });
  drawLineChart($("metricChartTemp"), hist, [{ key: "temperature_c", color: "#e67e22" }], { min: tMin, max: tMax, yFormat: (v) => fmtNum(v, 0) + "°C", empty: "温度传感器不可用或等待采样…" });
  drawLineChart($("metricChartMem"), hist, [{ key: "memory_percent", color: "#4a90e2" }], { min: 0, max: 100, yFormat: (v) => fmtNum(v, 0) + "%", empty: "等待内存采样…" });
  drawLineChart($("metricChartNet"), hist, [
    { key: "network_rx_bytes_per_sec", color: "#1a9c7a", label: "接收" },
    { key: "network_tx_bytes_per_sec", color: "#d35400", label: "发送" },
  ], { min: 0, zeroFloor: true, autoMax: true, yFormat: (v) => fmtBytes(v), empty: "等待网络采样…" });
}

function initMonitoringUI() {
  $("metricsOpenSSHBtn").addEventListener("click", () => {
    if (monitor.device) openSSH(monitor.device);
    else toast("请先选择一台设备并打开性能监控", true);
  });
  $("metricsToken").addEventListener("change", (e) => {
    const token = e.target.value.trim();
    if (token) sessionStorage.setItem("pihub-agent-token", token); else sessionStorage.removeItem("pihub-agent-token");
    if ($("wifiToken")) $("wifiToken").value = token;
    if (!monitor.device) return;
    monitor.authBlocked = false;
    if (monitor.unavailable) return;
    monitorNotice("");
    clearMonitoringTimers();
    pollMetrics(); pollHistory(); pollProcesses();
    monitor.timer = setInterval(() => { if (!document.hidden) { pollMetrics(); pollProcesses(); } }, 2000);
    monitor.historyTimer = setInterval(() => { if (!document.hidden) pollHistory(); }, 30000);
  });
  let procSearchTimer = null;
  $("metricProcSearch").addEventListener("input", (e) => {
    clearTimeout(procSearchTimer);
    procSearchTimer = setTimeout(() => {
      monitor.query = e.target.value.trim(); monitor.offset = 0; pollProcesses();
    }, 300);
  });
  $("metricProcSort").addEventListener("change", (e) => {
    monitor.sort = e.target.value === "mem" ? "mem" : "cpu"; monitor.offset = 0; pollProcesses();
  });
  $("metricProcRefreshBtn").addEventListener("click", () => { pollMetrics(); pollProcesses(); });
  $("metricProcPrevBtn").addEventListener("click", () => {
    monitor.offset = Math.max(0, monitor.offset - monitor.limit); pollProcesses();
  });
  $("metricProcNextBtn").addEventListener("click", () => {
    if (monitor.offset + monitor.limit < monitor.total) { monitor.offset += monitor.limit; pollProcesses(); }
  });
  let resizeTimer = null;
  window.addEventListener("resize", () => {
    if ($("metricsModal").classList.contains("hidden")) return;
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(drawMetricCharts, 120);
  });
  const closePreviewOnEscape = (e) => {
    if (e.key === "Escape" && !$("sshFilePreview").classList.contains("hidden")) {
      closeSSHEditor();
    }
  };
  document.addEventListener("keydown", closePreviewOnEscape);
}

/* ---------- floating windows: SSH and monitoring can stay open together ---------- */
const FLOAT_WINDOW_IDS = ["sshModal", "metricsModal"];
function isWindowVisible(id) { return !$(id).classList.contains("hidden"); }
function windowBox(id) { return id === "sshModal" ? $("sshWorkbench") : $("metricsWorkbench"); }
function getWindowGeometry(box) {
  const r = box.getBoundingClientRect();
  return { left: r.left, top: r.top, width: r.width, height: r.height };
}
function setWindowGeometry(id, g) {
  const box = windowBox(id); if (!box) return;
  box.style.left = Math.round(g.left) + "px";
  box.style.top = Math.round(g.top) + "px";
  box.style.width = Math.max(280, Math.round(g.width)) + "px";
  box.style.height = Math.max(220, Math.round(g.height)) + "px";
}
function centerSingleWindow(id) {
  const w = window.innerWidth, h = window.innerHeight, m = 12;
  const width = Math.max(280, Math.min(id === "sshModal" ? 1280 : 1120, w - 2 * m));
  const height = Math.max(220, Math.min(880, h - 2 * m));
  setWindowGeometry(id, { left: Math.max(m, (w - width) / 2), top: Math.max(m, (h - height) / 2), width, height });
}
function layoutFloatingWindows() {
  const sshOpen = isWindowVisible("sshModal"), metricsOpen = isWindowVisible("metricsModal");
  if (sshOpen && metricsOpen) {
    if (sshMaximized || $("sshModal").classList.contains("ssh-fullscreen")) exitSSHMaximizeWindow(false);
    const w = window.innerWidth, h = window.innerHeight, m = 12, gap = 12;
    const availW = w - 2 * m - gap;
    if (availW >= 940) {
      const sshW = Math.min(Math.max(Math.round(availW * 0.58), 560), availW - 400);
      setWindowGeometry("sshModal", { left: m, top: m, width: sshW, height: h - 2 * m });
      setWindowGeometry("metricsModal", { left: m + sshW + gap, top: m, width: availW - sshW, height: h - 2 * m });
    } else {
      const availH = Math.max(400, h - 2 * m - gap);
      const sshH = Math.max(240, Math.round(availH * 0.58));
      setWindowGeometry("sshModal", { left: m, top: m, width: Math.max(280, w - 2 * m), height: sshH });
      setWindowGeometry("metricsModal", { left: m, top: m + sshH + gap, width: Math.max(280, w - 2 * m), height: Math.max(220, availH - sshH) });
    }
  } else if (sshOpen) {
    if (!sshMaximized) centerSingleWindow("sshModal");
  } else if (metricsOpen) {
    centerSingleWindow("metricsModal");
  }
}
function bringFloatingWindowToFront(id) {
  for (const wid of FLOAT_WINDOW_IDS) $(wid).style.zIndex = wid === id ? "23" : "22";
}
function openFloatingWindow(id) {
  const el = $(id);
  const wasHidden = el.classList.contains("hidden");
  el.classList.remove("hidden");
  if (wasHidden) layoutFloatingWindows();
  bringFloatingWindowToFront(id);
  if (id === "sshModal") setTimeout(() => activeSSH()?.fit?.fit(), 50);
  else setTimeout(drawMetricCharts, 60);
}
function exitSSHMaximizeWindow(restore) {
  const modal = $("sshModal");
  if (!sshMaximized && !modal.classList.contains("ssh-fullscreen")) return;
  sshMaximized = false;
  modal.classList.remove("ssh-fullscreen");
  $("sshFullscreenBtn").textContent = "⛶ 全屏";
  if (restore && sshRestoreGeometry) setWindowGeometry("sshModal", sshRestoreGeometry);
  sshRestoreGeometry = null;
}
function toggleSSHMaximizeWindow() {
  if (!isWindowVisible("sshModal")) return;
  if (sshMaximized) {
    exitSSHMaximizeWindow(true);
  } else {
    sshRestoreGeometry = getWindowGeometry($("sshWorkbench"));
    sshMaximized = true;
    $("sshModal").classList.add("ssh-fullscreen");
    $("sshFullscreenBtn").textContent = "⛶ 退出全屏";
    setWindowGeometry("sshModal", { left: 0, top: 0, width: window.innerWidth, height: window.innerHeight });
    bringFloatingWindowToFront("sshModal");
  }
  fitActiveSSH();
}
function setupWindowDrag(id, box, handle) {
  let drag = null;
  handle.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    if (e.target.closest && e.target.closest("button,input,textarea,select,a,summary,label")) return;
    if (id === "sshModal" && $("sshModal").classList.contains("ssh-fullscreen")) return;
    bringFloatingWindowToFront(id);
    const r = box.getBoundingClientRect();
    drag = { pointerId: e.pointerId, startX: e.clientX, startY: e.clientY, left: r.left, top: r.top, width: r.width, height: r.height };
    try { handle.setPointerCapture(e.pointerId); } catch (_) {}
    document.body.classList.add("window-dragging");
    e.preventDefault();
  });
  handle.addEventListener("pointermove", (e) => {
    if (!drag || e.pointerId !== drag.pointerId) return;
    const maxLeft = Math.max(0, window.innerWidth - 120);
    const minLeft = Math.min(0, 120 - drag.width);
    const left = Math.max(minLeft, Math.min(maxLeft, drag.left + e.clientX - drag.startX));
    const top = Math.max(0, Math.min(Math.max(0, window.innerHeight - 48), drag.top + e.clientY - drag.startY));
    box.style.left = Math.round(left) + "px";
    box.style.top = Math.round(top) + "px";
  });
  const stopDrag = (e) => {
    if (!drag || (e && e.pointerId !== drag.pointerId)) return;
    drag = null;
    document.body.classList.remove("window-dragging");
    try { handle.releasePointerCapture(e?.pointerId); } catch (_) {}
    if (id === "sshModal") fitActiveSSH();
  };
  handle.addEventListener("pointerup", stopDrag);
  handle.addEventListener("pointercancel", stopDrag);
}
function initFloatingWindows() {
  for (const id of FLOAT_WINDOW_IDS) {
    const box = windowBox(id);
    box.addEventListener("pointerdown", () => bringFloatingWindowToFront(id));
    box.addEventListener("focusin", () => bringFloatingWindowToFront(id));
    const handle = id === "sshModal"
      ? $("sshWorkbench").querySelector(".ssh-titlebar")
      : $("metricsWorkbench").querySelector(".card-head");
    setupWindowDrag(id, box, handle);
  }
  if (window.ResizeObserver) {
    new ResizeObserver(() => { if (isWindowVisible("metricsModal")) drawMetricCharts(); }).observe($("metricsWorkbench"));
  }
  let resizeTimer = null;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => {
      if (isWindowVisible("sshModal") && isWindowVisible("metricsModal")) layoutFloatingWindows();
      else if (isWindowVisible("sshModal")) {
        if (sshMaximized) setWindowGeometry("sshModal", { left: 0, top: 0, width: window.innerWidth, height: window.innerHeight });
        else centerSingleWindow("sshModal");
      } else if (isWindowVisible("metricsModal")) {
        centerSingleWindow("metricsModal");
      }
      if (isWindowVisible("metricsModal")) drawMetricCharts();
      if (isWindowVisible("sshModal")) fitActiveSSH();
    }, 100);
  });
}

initFloatingWindows();
initSSHWorkbench();
initMonitoringUI();

/* ---------- boot + polling fallback ---------- */
(async function boot() {
  await loadStatus();
  await loadInterfaces();
  await loadDevices();
  connectEvents(); // realtime push; polling below is the fallback
  setInterval(async () => {
    if (!state.wsConnected) { await loadStatus(); await loadDevices(); }
  }, 3000);
  setInterval(loadInterfaces, 15000);
})();

/* ---------- manual IP connect (device not discovered yet) ---------- */
function manualDevice() {
  const ip = $("manualIP").value.trim();
  if (!ip) { toast("请先输入设备 IP"); return null; }
  return { device_id: "manual-" + ip, hostname: ip, eth_ip: ip, agent_port: 18080, has_agent: true };
}
async function registerManual(d) {
  try {
    await api("/api/devices/manual", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ip: d.eth_ip, port: d.agent_port }),
    });
    loadDevices();
  } catch (e) { /* card registration is best effort */ }
}
$("manualSSHBtn").addEventListener("click", () => {
  const d = manualDevice();
  if (d) { registerManual(d); openSSH(d); }
});
$("manualWifiBtn").addEventListener("click", () => {
  const d = manualDevice();
  if (d) { registerManual(d); openWifi(d); }
});
