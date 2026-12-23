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

function agentIP(d) { return d.source_ip || d.eth_ip || d.wlan_ip || ""; }

/* ---------- modals ---------- */
function openModal(id) { $(id).classList.remove("hidden"); }
function closeModal(id) { $(id).classList.add("hidden"); }
document.querySelectorAll("[data-close]").forEach((b) =>
  b.addEventListener("click", () => closeModal(b.dataset.close)));
document.querySelectorAll(".modal").forEach((m) =>
  m.addEventListener("click", (e) => { if (e.target === m) m.classList.add("hidden"); }));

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
    return `<article class="device ${d.online ? "" : "offline"}">
      <h3><span class="dot ${d.online ? "online" : ""}"></span>${esc(d.hostname)}
        <span class="badge">${d.online ? "在线" : "离线"}</span>
        <span class="badge">${d.has_agent ? "已装 Agent" : "未装 Agent"}</span></h3>
      ${d.model ? `<div class="kv">型号 <b>${esc(d.model)}</b></div>` : ""}
      <div class="kv">有线 IP <b>${esc(d.eth_ip || "—")}</b>${d.eth_mac ? " · MAC " + esc(d.eth_mac) : ""}</div>
      <div class="kv">无线 IP <b>${esc(d.wlan_ip || "—")}</b> · Wi-Fi <b>${esc(d.wlan_ssid || "未连接")}</b></div>
      <div class="kv">来源 ${esc(d.source)} · SSH ${d.ssh_reachable ? "✅ 可达" : "未探测/不可达"} · 最后心跳 ${fmtSeen(d.last_heartbeat || d.last_seen)}</div>
      ${d.token_required ? `<div class="kv">🔒 Agent 需要 Token</div>` : ""}
      <div class="row wrap">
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
  if (token) sessionStorage.setItem("pihub-agent-token", token);
  return token ? { Authorization: "Bearer " + token } : {};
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
    $("wifiSavedList").innerHTML = saved.length ? saved.map((s) => `
      <li><span><b>${esc(s.name)}</b> <span class="muted small">${s.autoconnect ? "自动连接" : ""}</span></span>
      <button class="btn small danger" data-uuid="${esc(s.uuid)}" data-name="${esc(s.name)}">删除</button></li>`).join("")
      : `<li class="muted">暂无已保存网络</li>`;
    $("wifiSavedList").querySelectorAll("button[data-uuid]").forEach((b) =>
      b.addEventListener("click", async () => {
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
  $("sshHost").value = device.eth_ip || device.wlan_ip || "";
  $("sshTitle").textContent = "SSH 终端 · " + device.hostname;
  openModal("sshModal");
  const existing = state.sshSessions.find((s) => s.host === $("sshHost").value);
  if (existing) activateSession(existing.id);
  else if (state.sshSessions.length) activateSession(state.activeSessionId);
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
      ${esc(s.label)}${s.ws ? "" : "（已断开）"}<span class="close" data-close-id="${s.id}">✕</span>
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
  state.activeSessionId = id;
  for (const s of state.sshSessions) {
    s.pane.style.display = s.id === id ? "block" : "none";
  }
  const active = state.sshSessions.find((s) => s.id === id);
  if (active) {
    $("sshHost").value = active.host;
    $("sshPort").value = active.port;
    $("sshUser").value = active.user;
    $("sshDisconnectBtn").disabled = !active.ws;
    setTimeout(() => { active.fit?.fit(); active.term.focus(); }, 50);
  }
  renderTabs();
}

function closeSession(id) {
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

  // Reuse a disconnected session pane for the same host (reconnect),
  // otherwise create a new tab — multiple devices stay switchable.
  let session = state.sshSessions.find((s) => s.host === host && s.port === port && !s.ws);
  if (!session) {
    const pane = document.createElement("div");
    pane.className = "term-pane";
    $("terminal").appendChild(pane);
    const term = new Terminal({
      cursorBlink: true, fontSize: 14,
      fontFamily: "ui-monospace, Consolas, 'Courier New', monospace",
      theme: { background: "#000000", foreground: "#e8eef2" },
    });
    const FitCtor = (window.FitAddon && window.FitAddon.FitAddon) || window.FitAddon;
    const fit = FitCtor ? new FitCtor() : null;
    if (fit) term.loadAddon(fit);
    term.open(pane);
    session = {
      id: ++state.sessionSeq, label: `${user}@${host}`, host, port, user,
      term, fit, ws: null, pane,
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
  activateSession(session.id);
  const term = session.term;
  term.reset();
  term.writeln(`Connecting to ${user}@${host}:${port} …`);
  $("sshStatus").textContent = "连接中…";
  $("sshFingerprint").textContent = "";

  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  const q = new URLSearchParams({ host, port: String(port), user });
  const ws = new WebSocket(`${proto}//${location.host}/ws/ssh?${q}`);
  ws.binaryType = "arraybuffer";
  session.ws = ws;
  $("sshDisconnectBtn").disabled = false;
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
  };
  ws.onmessage = (ev) => {
    if (typeof ev.data === "string") {
      let msg;
      try { msg = JSON.parse(ev.data); } catch (_) { term.write(ev.data); return; }
      if (msg.type === "connected") {
        if (session.id === state.activeSessionId) $("sshStatus").textContent = "已连接";
        if (msg.fingerprint) {
          const pinned = pinnedFingerprint(host, port);
          if (policy === "tofu" && !pinned) {
            localStorage.setItem(`pihub-fp-${host}:${port}`, msg.fingerprint);
            $("sshFingerprint").textContent = `Host key 指纹（首次连接，已固定）：${msg.fingerprint}`;
          } else {
            $("sshFingerprint").textContent = `Host key 指纹：${msg.fingerprint}`;
          }
        }
        session.fit?.fit();
        if (ws.readyState === WebSocket.OPEN) {
          ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
        }
        term.focus();
      } else if (msg.type === "error") {
        $("sshStatus").textContent = "连接失败";
        term.writeln("\r\n\x1b[31m" + msg.message + "\x1b[0m");
        if (/fingerprint mismatch/i.test(msg.message)) {
          term.writeln("如确认设备重装过系统，可在浏览器控制台执行 " +
            `localStorage.removeItem('pihub-fp-${host}:${port}') 后重连。`);
        }
        toast(msg.message, true);
      } else if (msg.type === "closed") {
        if (session.id === state.activeSessionId) $("sshStatus").textContent = "会话已结束";
      }
    } else {
      term.write(new Uint8Array(ev.data));
    }
  };
  ws.onclose = () => {
    if (session.ws === ws) session.ws = null;
    if (session.id === state.activeSessionId) {
      $("sshDisconnectBtn").disabled = true;
      if ($("sshStatus").textContent === "连接中…") $("sshStatus").textContent = "已断开";
    }
    renderTabs();
  };
  ws.onerror = () => toast("WebSocket 连接出错", true);
});

$("sshDisconnectBtn").addEventListener("click", () => {
  const s = state.sshSessions.find((x) => x.id === state.activeSessionId);
  if (s?.ws) { try { s.ws.close(); } catch (_) {} s.ws = null; }
  $("sshDisconnectBtn").disabled = true;
  $("sshStatus").textContent = "已断开（可点「连接」重连，或切换到其它设备标签）";
  renderTabs();
});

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
