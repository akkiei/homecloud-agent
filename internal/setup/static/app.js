"use strict";

// The tray opens this page with a one-time token in the URL fragment. Keep it
// for this tab only and remove it from the address bar. A tab left open
// across an agent restart picks up the new token when the tray reopens it.
let token = "";
function readToken() {
  const m = location.hash.match(/t=([0-9a-f]+)/);
  if (m) {
    sessionStorage.setItem("hc-setup-token", m[1]);
    history.replaceState(null, "", location.pathname);
  }
  token = sessionStorage.getItem("hc-setup-token") || "";
}
readToken();
window.addEventListener("hashchange", () => {
  readToken();
  $("token-error").hidden = Boolean(token);
  refresh();
});

const $ = (id) => document.getElementById(id);
let state = null;
let showPairForm = false;
let lastSiteUrl = "";

async function api(method, path, body) {
  const res = await fetch("/setup/api/" + path, {
    method,
    headers: { "X-Setup-Token": token, ...(body !== undefined ? { "Content-Type": "application/json" } : {}) },
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (res.status === 401) {
    $("token-error").hidden = false;
    throw new Error("token");
  }
  if (!res.ok) throw new Error(data.error || "Something went wrong.");
  return data;
}

function el(tag, props = {}, ...children) {
  const e = document.createElement(tag);
  Object.assign(e, props);
  for (const c of children) e.append(c);
  return e;
}

function setCheck(id, ok, waiting) {
  const li = $(id);
  li.className = ok ? "ok" : waiting ? "wait" : "bad";
}

function render() {
  if (!state) return;
  const s = state;
  $("version").textContent = "Agent " + s.version;

  const online = s.paired && s.tunnelUrl && s.heartbeatOk;
  $("status").textContent = !s.paired
    ? "Not connected to a site yet."
    : s.paused
      ? "Sharing is paused."
      : online
        ? "Online at " + s.siteUrl
        : "Connecting…";
  $("status").className = "status" + (online ? " ok" : "");

  $("pair-section").hidden = s.paired && !showPairForm;
  $("check-section").hidden = !s.paired;
  if (!$("site-url").value) $("site-url").value = s.siteUrl || lastSiteUrl;
  $("shares-step").hidden = s.paired;

  if (s.paired) {
    setCheck("check-paired", true);
    setCheck("check-tunnel", !!s.tunnelUrl, !s.tunnelUrl);
    setCheck("check-heartbeat", s.heartbeatOk, !s.heartbeatOk);
    setCheck("check-public", s.publicHealthy === true, s.publicHealthy === null);
    $("open-site").hidden = !online;
    $("site-link").href = s.siteUrl;
    $("site-link").textContent = s.siteUrl;
  }

  const list = $("share-list");
  list.replaceChildren();
  if (s.shares.length === 0) list.append(el("li", { className: "empty" }, "No folders shared yet."));
  for (const sh of s.shares) list.append(shareRow(sh));
  if (!$("add-path").value && s.shares.length === 0 && s.defaultFolder) $("add-path").placeholder = s.defaultFolder;

  $("autostart-row").hidden = !s.isWindows;
  $("opt-autostart").checked = s.options.startWithWindows;
  $("opt-keepawake").value = s.options.keepAwake;
  $("power-button").hidden = !s.isWindows;
}

function shareRow(sh) {
  const info = el("div", { className: "info" },
    el("div", { className: "name" }, sh.name + (sh.readOnly ? " (read-only)" : "")),
    el("div", { className: "path" }, sh.path));
  if (sh.rejected) info.append(el("div", { className: "warn" }, "Not shared: " + sh.rejected));
  else if (!sh.available) info.append(el("div", { className: "warn" }, "Unavailable: the folder or its drive is missing."));

  const rename = el("button", { className: "secondary", type: "button" }, "Rename");
  rename.onclick = async () => {
    const name = prompt("New name for this shared folder", sh.name);
    if (!name || name === sh.name) return;
    await guarded(() => api("PATCH", "shares/" + encodeURIComponent(sh.id), { name, readOnly: sh.readOnly }));
  };
  const ro = el("button", { className: "secondary", type: "button" }, sh.readOnly ? "Allow changes" : "Make read-only");
  ro.onclick = () => guarded(() => api("PATCH", "shares/" + encodeURIComponent(sh.id), { name: sh.name, readOnly: !sh.readOnly }));
  const remove = el("button", { className: "danger", type: "button" }, "Stop sharing");
  remove.onclick = async () => {
    if (!confirm(`Stop sharing "${sh.name}"? Its files stay on this laptop.`)) return;
    await guarded(() => api("DELETE", "shares/" + encodeURIComponent(sh.id)));
  };
  const actions = el("div", { className: "actions" }, rename, ro, remove);
  if (sh.rejected) actions.replaceChildren(remove);
  return el("li", {}, info, actions);
}

async function guarded(fn, errorEl) {
  try {
    if (errorEl) errorEl.textContent = "";
    await fn();
    await refresh();
  } catch (e) {
    if (e.message !== "token") (errorEl || $("add-error")).textContent = e.message;
  }
}

async function refresh() {
  try {
    state = await api("GET", "state");
    render();
  } catch (e) {
    if (e.message !== "token") $("status").textContent = "Can't reach the agent. Is HomeCloud running?";
  }
}

$("pair-form").onsubmit = async (e) => {
  e.preventDefault();
  const button = $("pair-button");
  button.disabled = true;
  button.textContent = "Connecting…";
  lastSiteUrl = $("site-url").value.trim();
  try {
    $("pair-error").textContent = "";
    await api("POST", "pair", { siteUrl: lastSiteUrl, code: $("pair-code").value });
    showPairForm = false;
    $("pair-code").value = "";
    // The agent restarts with the new keys; give it a moment.
    setTimeout(refresh, 1500);
  } catch (err) {
    if (err.message !== "token") $("pair-error").textContent = err.message;
  } finally {
    button.disabled = false;
    button.textContent = "Connect";
  }
};

$("repair-button").onclick = () => {
  showPairForm = true;
  render();
  $("pair-code").focus();
};

$("add-path").oninput = () => {
  const name = $("add-name");
  if (name.dataset.touched) return;
  const parts = $("add-path").value.split(/[\\/]/).filter(Boolean);
  name.value = parts[parts.length - 1] || "";
};
$("add-name").oninput = () => { $("add-name").dataset.touched = "1"; };

$("browse-button").onclick = async () => {
  try {
    const { path } = await api("POST", "browse", {});
    if (path) {
      $("add-path").value = path;
      $("add-path").oninput();
    }
  } catch (e) {
    if (e.message !== "token") $("add-error").textContent = e.message;
  }
};

$("add-form").onsubmit = (e) => {
  e.preventDefault();
  guarded(async () => {
    await api("POST", "shares", { path: $("add-path").value.trim(), name: $("add-name").value.trim(), readOnly: $("add-readonly").checked });
    $("add-path").value = "";
    $("add-name").value = "";
    delete $("add-name").dataset.touched;
    $("add-readonly").checked = false;
  }, $("add-error"));
};

function saveOptions() {
  guarded(() => api("POST", "options", { startWithWindows: $("opt-autostart").checked, keepAwake: $("opt-keepawake").value }), $("options-error"));
}
$("opt-autostart").onchange = saveOptions;
$("opt-keepawake").onchange = saveOptions;
$("power-button").onclick = () => guarded(() => api("POST", "power-settings", {}), $("options-error"));

if (!token) $("token-error").hidden = false;
refresh();
setInterval(() => { if (document.visibilityState === "visible") refresh(); }, 3000);
